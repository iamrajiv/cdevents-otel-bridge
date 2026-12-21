/*
Dispatcher fans ingested events out to sinks without ever blocking the
ingest path.

Dispatch builds one Notification per ingest result, matches it against each
target's filter and enqueues one job per matching target. A fixed pool of
workers delivers jobs with a per-target timeout. A failed delivery is
retried with exponential backoff and jitter (scheduled with a timer, so a
waiting retry never occupies a worker) until maxAttempts is reached or the
error is permanent. When the queue is full the job is dropped and counted
rather than making the producer wait.

Close stops accepting work, waits for queued jobs and pending retries to
finish, stops the workers and closes every sink that holds resources. The
context bounds the whole wait: when it expires, deliveries in progress are
canceled and counted as dropped, and Close returns an error with the number
of undelivered notifications instead of waiting for a stuck sink. The
outcome of every delivery attempt is recorded in
bridge_sink_deliveries_total{sink,result} with result delivered, retried,
failed or dropped.
*/
package sinks

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/iamrajiv/cdevents-otel-bridge/internal/ingest"
	"github.com/iamrajiv/cdevents-otel-bridge/internal/metrics"
	"github.com/iamrajiv/cdevents-otel-bridge/internal/storage"
)

const (
	ResultDelivered = "delivered"
	ResultRetried   = "retried"
	ResultFailed    = "failed"
	ResultDropped   = "dropped"

	defaultQueueSize      = 1024
	defaultWorkers        = 4
	defaultMaxAttempts    = 5
	defaultInitialBackoff = 500 * time.Millisecond
	defaultMaxBackoff     = 30 * time.Second
	closePollInterval     = 10 * time.Millisecond
)

type Config struct {
	QueueSize      int
	Workers        int
	MaxAttempts    int
	InitialBackoff time.Duration
	MaxBackoff     time.Duration
}

func (c Config) withDefaults() Config {
	if c.QueueSize <= 0 {
		c.QueueSize = defaultQueueSize
	}
	if c.Workers <= 0 {
		c.Workers = defaultWorkers
	}
	if c.MaxAttempts <= 0 {
		c.MaxAttempts = defaultMaxAttempts
	}
	if c.InitialBackoff <= 0 {
		c.InitialBackoff = defaultInitialBackoff
	}
	if c.MaxBackoff <= 0 {
		c.MaxBackoff = defaultMaxBackoff
	}
	return c
}

type job struct {
	target  Target
	n       *Notification
	attempt int
}

type Dispatcher struct {
	cfg       Config
	targets   []Target
	queue     chan job
	done      chan struct{}
	baseCtx   context.Context
	cancel    context.CancelFunc
	workers   sync.WaitGroup
	metrics   *metrics.Metrics
	logger    *slog.Logger
	afterFunc func(time.Duration, func())

	mu      sync.Mutex
	pending int
	closed  bool
}

type Option func(*Dispatcher)

func WithLogger(logger *slog.Logger) Option {
	return func(d *Dispatcher) {
		if logger != nil {
			d.logger = logger
		}
	}
}

func WithMetrics(m *metrics.Metrics) Option {
	return func(d *Dispatcher) {
		if m != nil {
			d.metrics = m
		}
	}
}

func WithAfterFunc(afterFunc func(time.Duration, func())) Option {
	return func(d *Dispatcher) {
		if afterFunc != nil {
			d.afterFunc = afterFunc
		}
	}
}

func New(cfg Config, targets []Target, opts ...Option) *Dispatcher {
	cfg = cfg.withDefaults()
	baseCtx, cancel := context.WithCancel(context.Background())
	d := &Dispatcher{
		cfg:     cfg,
		targets: targets,
		queue:   make(chan job, cfg.QueueSize),
		done:    make(chan struct{}),
		baseCtx: baseCtx,
		cancel:  cancel,
		metrics: metrics.New(),
		logger:  slog.Default(),
		afterFunc: func(delay time.Duration, fn func()) {
			time.AfterFunc(delay, fn)
		},
	}
	for _, opt := range opts {
		opt(d)
	}
	for i := 0; i < cfg.Workers; i++ {
		d.workers.Add(1)
		go d.work()
	}
	return d
}

func (d *Dispatcher) Targets() []Target {
	return d.targets
}

func (d *Dispatcher) Dispatch(ctx context.Context, result *ingest.Result) {
	if result == nil || result.Duplicate {
		return
	}
	n := FromResult(storage.TenantFrom(ctx), result)
	for _, target := range d.targets {
		if !target.Filter.Matches(n) {
			continue
		}
		d.submit(job{target: target, n: n, attempt: 1})
	}
}

func (d *Dispatcher) submit(j job) {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		d.metrics.SinkDelivery(j.target.Sink.Name(), ResultDropped)
		return
	}
	d.pending++
	d.mu.Unlock()

	if !d.enqueue(j) {
		d.finish()
	}
}

func (d *Dispatcher) enqueue(j job) bool {
	select {
	case d.queue <- j:
		d.metrics.SetSinkQueueDepth(len(d.queue))
		return true
	default:
		d.metrics.SinkDelivery(j.target.Sink.Name(), ResultDropped)
		d.logger.Warn("sink queue full, notification dropped",
			"sink", j.target.Sink.Name(), "kind", j.n.Kind, "event_id", j.n.EventID())
		return false
	}
}

func (d *Dispatcher) finish() {
	d.mu.Lock()
	d.pending--
	d.mu.Unlock()
}

func (d *Dispatcher) work() {
	defer d.workers.Done()
	for {
		select {
		case j := <-d.queue:
			d.metrics.SetSinkQueueDepth(len(d.queue))
			d.process(j)
		case <-d.done:
			return
		}
	}
}

func (d *Dispatcher) process(j job) {
	timeout := j.target.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	ctx, cancel := context.WithTimeout(d.baseCtx, timeout)
	err := j.target.Sink.Deliver(ctx, j.n)
	cancel()

	name := j.target.Sink.Name()
	if err == nil {
		d.metrics.SinkDelivery(name, ResultDelivered)
		d.logger.Debug("notification delivered", "sink", name, "kind", j.n.Kind, "event_id", j.n.EventID(), "attempt", j.attempt)
		d.finish()
		return
	}

	if d.baseCtx.Err() != nil {
		d.metrics.SinkDelivery(name, ResultDropped)
		d.logger.Warn("notification dropped at shutdown",
			"sink", name, "kind", j.n.Kind, "event_id", j.n.EventID(), "attempt", j.attempt, "error", err)
		d.finish()
		return
	}

	if Permanent(err) || j.attempt >= d.cfg.MaxAttempts {
		d.metrics.SinkDelivery(name, ResultFailed)
		d.logger.Error("notification delivery failed",
			"sink", name, "kind", j.n.Kind, "event_id", j.n.EventID(), "attempt", j.attempt, "error", err)
		d.finish()
		return
	}

	delay := d.backoff(j.attempt)
	d.metrics.SinkDelivery(name, ResultRetried)
	d.logger.Warn("notification delivery failed, retrying",
		"sink", name, "kind", j.n.Kind, "event_id", j.n.EventID(), "attempt", j.attempt, "retry_in", delay, "error", err)

	next := job{target: j.target, n: j.n, attempt: j.attempt + 1}
	d.afterFunc(delay, func() {
		if !d.enqueue(next) {
			d.finish()
		}
	})
}

func (d *Dispatcher) backoff(attempt int) time.Duration {
	base := float64(d.cfg.InitialBackoff) * math.Pow(2, float64(attempt-1))
	if base > float64(d.cfg.MaxBackoff) {
		base = float64(d.cfg.MaxBackoff)
	}
	jitter := 1 + (rand.Float64()*0.4 - 0.2)
	return time.Duration(base * jitter)
}

func (d *Dispatcher) Close(ctx context.Context) error {
	d.mu.Lock()
	d.closed = true
	d.mu.Unlock()

	var errs []error
	drainErr := d.drain(ctx)
	d.cancel()
	close(d.done)
	if drainErr != nil {
		errs = append(errs, drainErr)
	} else {
		d.workers.Wait()
	}
	for _, target := range d.targets {
		if closer, ok := target.Sink.(Closer); ok {
			if err := closer.Close(ctx); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func (d *Dispatcher) drain(ctx context.Context) error {
	ticker := time.NewTicker(closePollInterval)
	defer ticker.Stop()
	for {
		d.mu.Lock()
		pending := d.pending
		d.mu.Unlock()
		if pending == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%d notifications undelivered: %w", pending, ctx.Err())
		case <-ticker.C:
		}
	}
}
