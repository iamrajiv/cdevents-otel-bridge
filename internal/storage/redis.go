/*
Package storage provides the Redis implementation of the Storage interface.

RedisStorage serializes records as JSON strings and applies a configurable
TTL to everything it writes, so old records expire on their own. All keys are
prefixed with the tenant ("t:{tenant}:"). Key layout within a tenant:

  - deployment:{service}:{environment}          JSON current deployment
  - deployment-ts:{service}:{environment}       unix nanoseconds of the current
    deployment, used by the compare-and-set Lua script so an older event
    never replaces a newer one
  - deployment-history:{service}:{environment}  ZSET score=deployedAt, member=JSON
  - event:{eventId}                             JSON stored event
  - events:by-time                              ZSET score=timestamp, member=eventId
  - chain:{chainId}                             SET of event ids in that chain
  - incident:{id}, incidents:by-time            JSON + ZSET index
  - change:{id}, changes:by-time                JSON + ZSET index
  - deps:{service}                              HASH dependsOn -> JSON dependency
  - validation:{id}                             JSON
  - impact-jobs                                 ZSET score=dueAt, member=JSON job

Listing deployments uses SCAN with a MATCH pattern rather than a separate
index; the number of tracked deployments is expected to be small (one per
service and environment), so this stays cheap and avoids stale index entries
when keys expire.
*/
package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/iamrajiv/cdevents-otel-bridge/internal/cdevents"
	"github.com/iamrajiv/cdevents-otel-bridge/pkg/models"
)

const (
	scanBatchSize  = 100
	connectTimeout = 5 * time.Second
	scoreMin       = "-inf"
	scoreMax       = "+inf"
)

var saveDeploymentScript = redis.NewScript(`
local ts = redis.call('GET', KEYS[2])
if ts and tonumber(ts) > tonumber(ARGV[1]) then
  return 0
end
if tonumber(ARGV[3]) > 0 then
  redis.call('SET', KEYS[1], ARGV[2], 'PX', ARGV[3])
  redis.call('SET', KEYS[2], ARGV[1], 'PX', ARGV[3])
else
  redis.call('SET', KEYS[1], ARGV[2])
  redis.call('SET', KEYS[2], ARGV[1])
end
return 1
`)

type RedisStorage struct {
	client *redis.Client
	ttl    time.Duration
}

func NewRedisStorage(url string, ttl time.Duration) (*RedisStorage, error) {
	opts, err := redis.ParseURL(url)
	if err != nil {
		return nil, fmt.Errorf("failed to parse redis URL: %w", err)
	}

	client := redis.NewClient(opts)

	ctx, cancel := context.WithTimeout(context.Background(), connectTimeout)
	defer cancel()

	if err := client.Ping(ctx).Err(); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("failed to ping redis: %w", err)
	}

	return &RedisStorage{client: client, ttl: ttl}, nil
}

func prefix(ctx context.Context) string {
	return "t:" + escapeKeyPart(TenantFrom(ctx)) + ":"
}

func escapeKeyPart(s string) string {
	return strings.NewReplacer("*", "%2A", "?", "%3F", "[", "%5B", "]", "%5D", "\\", "%5C", ":", "%3A").Replace(s)
}

func (r *RedisStorage) deploymentKey(ctx context.Context, service, environment string) string {
	return prefix(ctx) + "deployment:" + escapeKeyPart(service) + ":" + escapeKeyPart(environment)
}

func (r *RedisStorage) deploymentTSKey(ctx context.Context, service, environment string) string {
	return prefix(ctx) + "deployment-ts:" + escapeKeyPart(service) + ":" + escapeKeyPart(environment)
}

func (r *RedisStorage) historyKey(ctx context.Context, service, environment string) string {
	return prefix(ctx) + "deployment-history:" + escapeKeyPart(service) + ":" + escapeKeyPart(environment)
}

func (r *RedisStorage) ttlMillis() int64 {
	if r.ttl <= 0 {
		return 0
	}
	return r.ttl.Milliseconds()
}

func (r *RedisStorage) expire(ctx context.Context, pipe redis.Pipeliner, key string) {
	if r.ttl > 0 {
		pipe.Expire(ctx, key, r.ttl)
	}
}

func (r *RedisStorage) SaveDeployment(ctx context.Context, d *models.Deployment) (SaveResult, error) {
	if d == nil {
		return SaveResult{}, errors.New("deployment is nil")
	}

	data, err := json.Marshal(d)
	if err != nil {
		return SaveResult{}, fmt.Errorf("failed to marshal deployment: %w", err)
	}

	result := SaveResult{}
	previous, err := r.GetDeployment(ctx, d.Service, d.Environment)
	if err == nil {
		result.Previous = previous
	} else if !errors.Is(err, ErrNotFound) {
		return SaveResult{}, err
	}

	pipe := r.client.TxPipeline()
	historyKey := r.historyKey(ctx, d.Service, d.Environment)
	pipe.ZAdd(ctx, historyKey, redis.Z{Score: float64(d.DeployedAt.UnixNano()), Member: string(data)})
	r.expire(ctx, pipe, historyKey)
	if _, err := pipe.Exec(ctx); err != nil {
		return SaveResult{}, fmt.Errorf("failed to record deployment history: %w", err)
	}

	became, err := saveDeploymentScript.Run(ctx, r.client,
		[]string{r.deploymentKey(ctx, d.Service, d.Environment), r.deploymentTSKey(ctx, d.Service, d.Environment)},
		d.DeployedAt.UnixNano(), string(data), r.ttlMillis(),
	).Int()
	if err != nil {
		return SaveResult{}, fmt.Errorf("failed to save deployment: %w", err)
	}
	result.Current = became == 1
	return result, nil
}

func (r *RedisStorage) GetDeployment(ctx context.Context, service, environment string) (*models.Deployment, error) {
	return r.readDeployment(ctx, r.deploymentKey(ctx, service, environment))
}

func (r *RedisStorage) readDeployment(ctx context.Context, key string) (*models.Deployment, error) {
	data, err := r.client.Get(ctx, key).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get deployment: %w", err)
	}

	var d models.Deployment
	if err := json.Unmarshal(data, &d); err != nil {
		return nil, fmt.Errorf("failed to unmarshal deployment: %w", err)
	}
	return &d, nil
}

func (r *RedisStorage) GetLatestDeployment(ctx context.Context, service string) (*models.Deployment, error) {
	deployments, err := r.scanDeployments(ctx, prefix(ctx)+"deployment:"+escapeKeyPart(service)+":*")
	if err != nil {
		return nil, err
	}

	candidates := deployments[:0]
	for _, d := range deployments {
		if d.Service == service {
			candidates = append(candidates, d)
		}
	}
	return latestDeployment(candidates)
}

func (r *RedisStorage) ListDeployments(ctx context.Context, filter ListFilter) ([]*models.Deployment, error) {
	deployments, err := r.scanDeployments(ctx, prefix(ctx)+"deployment:*")
	if err != nil {
		return nil, err
	}
	return applyFilter(deployments, filter), nil
}

func (r *RedisStorage) scanDeployments(ctx context.Context, pattern string) ([]*models.Deployment, error) {
	var (
		cursor      uint64
		deployments []*models.Deployment
	)

	for {
		keys, next, err := r.client.Scan(ctx, cursor, pattern, scanBatchSize).Result()
		if err != nil {
			return nil, fmt.Errorf("failed to scan deployments: %w", err)
		}

		for _, key := range keys {
			d, err := r.readDeployment(ctx, key)
			if errors.Is(err, ErrNotFound) {
				continue
			}
			if err != nil {
				return nil, err
			}
			deployments = append(deployments, d)
		}

		if next == 0 {
			break
		}
		cursor = next
	}

	return deployments, nil
}

func (r *RedisStorage) ListDeploymentHistory(ctx context.Context, service, environment string, limit int) ([]*models.Deployment, error) {
	stop := int64(-1)
	if limit > 0 {
		stop = int64(limit - 1)
	}
	members, err := r.client.ZRevRange(ctx, r.historyKey(ctx, service, environment), 0, stop).Result()
	if err != nil {
		return nil, fmt.Errorf("failed to read deployment history: %w", err)
	}

	history := make([]*models.Deployment, 0, len(members))
	for _, member := range members {
		var d models.Deployment
		if err := json.Unmarshal([]byte(member), &d); err != nil {
			return nil, fmt.Errorf("failed to unmarshal deployment history entry: %w", err)
		}
		history = append(history, &d)
	}
	sortDeploymentsNewestFirst(history)
	return history, nil
}

func (r *RedisStorage) DeleteDeployment(ctx context.Context, service, environment string) error {
	removed, err := r.client.Del(ctx, r.deploymentKey(ctx, service, environment), r.deploymentTSKey(ctx, service, environment)).Result()
	if err != nil {
		return fmt.Errorf("failed to delete deployment: %w", err)
	}
	if removed == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *RedisStorage) UpdateDeploymentImpact(ctx context.Context, service, environment, eventID string, impact *models.Impact) error {
	updated := false

	current, err := r.GetDeployment(ctx, service, environment)
	if err == nil && current.EventID == eventID {
		current.Impact = impact
		data, err := json.Marshal(current)
		if err != nil {
			return fmt.Errorf("failed to marshal deployment: %w", err)
		}
		if err := r.client.Set(ctx, r.deploymentKey(ctx, service, environment), data, r.ttl).Err(); err != nil {
			return fmt.Errorf("failed to update deployment: %w", err)
		}
		updated = true
	} else if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}

	historyKey := r.historyKey(ctx, service, environment)
	members, err := r.client.ZRangeWithScores(ctx, historyKey, 0, -1).Result()
	if err != nil {
		return fmt.Errorf("failed to read deployment history: %w", err)
	}
	for _, member := range members {
		raw, _ := member.Member.(string)
		var d models.Deployment
		if err := json.Unmarshal([]byte(raw), &d); err != nil || d.EventID != eventID {
			continue
		}
		d.Impact = impact
		data, err := json.Marshal(&d)
		if err != nil {
			return fmt.Errorf("failed to marshal deployment: %w", err)
		}
		pipe := r.client.TxPipeline()
		pipe.ZRem(ctx, historyKey, raw)
		pipe.ZAdd(ctx, historyKey, redis.Z{Score: member.Score, Member: string(data)})
		r.expire(ctx, pipe, historyKey)
		if _, err := pipe.Exec(ctx); err != nil {
			return fmt.Errorf("failed to update deployment history: %w", err)
		}
		updated = true
	}

	if !updated {
		return ErrNotFound
	}
	return nil
}

func (r *RedisStorage) SaveEvent(ctx context.Context, event *cdevents.StoredEvent) (bool, error) {
	if event == nil {
		return false, errors.New("event is nil")
	}

	data, err := json.Marshal(event)
	if err != nil {
		return false, fmt.Errorf("failed to marshal event: %w", err)
	}

	key := prefix(ctx) + "event:" + event.ID
	created, err := r.client.SetNX(ctx, key, data, r.ttl).Result()
	if err != nil {
		return false, fmt.Errorf("failed to save event: %w", err)
	}
	if !created {
		return false, nil
	}

	pipe := r.client.TxPipeline()
	indexKey := prefix(ctx) + "events:by-time"
	pipe.ZAdd(ctx, indexKey, redis.Z{Score: float64(event.Timestamp.UnixNano()), Member: event.ID})
	r.expire(ctx, pipe, indexKey)
	if event.ChainID != "" {
		chainKey := prefix(ctx) + "chain:" + event.ChainID
		pipe.SAdd(ctx, chainKey, event.ID)
		r.expire(ctx, pipe, chainKey)
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return true, fmt.Errorf("failed to index event: %w", err)
	}
	return true, nil
}

func (r *RedisStorage) GetEvent(ctx context.Context, eventID string) (*cdevents.StoredEvent, error) {
	data, err := r.client.Get(ctx, prefix(ctx)+"event:"+eventID).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get event: %w", err)
	}

	var event cdevents.StoredEvent
	if err := json.Unmarshal(data, &event); err != nil {
		return nil, fmt.Errorf("failed to unmarshal event: %w", err)
	}
	return &event, nil
}

func (r *RedisStorage) GetEventsByChain(ctx context.Context, chainID string) ([]*cdevents.StoredEvent, error) {
	if chainID == "" {
		return []*cdevents.StoredEvent{}, nil
	}

	eventIDs, err := r.client.SMembers(ctx, prefix(ctx)+"chain:"+chainID).Result()
	if err != nil {
		return nil, fmt.Errorf("failed to get chain members: %w", err)
	}

	events, err := r.loadEvents(ctx, eventIDs)
	if err != nil {
		return nil, err
	}
	sortEventsNewestFirst(events)
	return events, nil
}

func (r *RedisStorage) loadEvents(ctx context.Context, ids []string) ([]*cdevents.StoredEvent, error) {
	events := make([]*cdevents.StoredEvent, 0, len(ids))
	for _, id := range ids {
		event, err := r.GetEvent(ctx, id)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	return events, nil
}

func scoreRange(since, until time.Time) (string, string) {
	minScore := scoreMin
	if !since.IsZero() {
		minScore = strconv.FormatInt(since.UnixNano(), 10)
	}
	maxScore := scoreMax
	if !until.IsZero() {
		maxScore = strconv.FormatInt(until.UnixNano(), 10)
	}
	return minScore, maxScore
}

func (r *RedisStorage) ListEvents(ctx context.Context, filter EventFilter) ([]*cdevents.StoredEvent, error) {
	minScore, maxScore := scoreRange(filter.Since, filter.Until)
	ids, err := r.client.ZRevRangeByScore(ctx, prefix(ctx)+"events:by-time", &redis.ZRangeBy{Min: minScore, Max: maxScore}).Result()
	if err != nil {
		return nil, fmt.Errorf("failed to list events: %w", err)
	}

	events, err := r.loadEvents(ctx, ids)
	if err != nil {
		return nil, err
	}
	return filterEvents(events, filter), nil
}

func (r *RedisStorage) SaveIncident(ctx context.Context, incident *models.Incident) error {
	if incident == nil {
		return errors.New("incident is nil")
	}

	data, err := json.Marshal(incident)
	if err != nil {
		return fmt.Errorf("failed to marshal incident: %w", err)
	}

	pipe := r.client.TxPipeline()
	pipe.Set(ctx, prefix(ctx)+"incident:"+incident.ID, data, r.ttl)
	indexKey := prefix(ctx) + "incidents:by-time"
	pipe.ZAdd(ctx, indexKey, redis.Z{Score: float64(incident.DetectedAt.UnixNano()), Member: incident.ID})
	r.expire(ctx, pipe, indexKey)
	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("failed to save incident: %w", err)
	}
	return nil
}

func (r *RedisStorage) GetIncident(ctx context.Context, id string) (*models.Incident, error) {
	data, err := r.client.Get(ctx, prefix(ctx)+"incident:"+id).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get incident: %w", err)
	}

	var incident models.Incident
	if err := json.Unmarshal(data, &incident); err != nil {
		return nil, fmt.Errorf("failed to unmarshal incident: %w", err)
	}
	return &incident, nil
}

func (r *RedisStorage) ListIncidents(ctx context.Context, filter IncidentFilter) ([]*models.Incident, error) {
	minScore, maxScore := scoreRange(filter.Since, filter.Until)
	ids, err := r.client.ZRevRangeByScore(ctx, prefix(ctx)+"incidents:by-time", &redis.ZRangeBy{Min: minScore, Max: maxScore}).Result()
	if err != nil {
		return nil, fmt.Errorf("failed to list incidents: %w", err)
	}

	incidents := make([]*models.Incident, 0, len(ids))
	for _, id := range ids {
		incident, err := r.GetIncident(ctx, id)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		incidents = append(incidents, incident)
	}
	return filterIncidents(incidents, filter), nil
}

func (r *RedisStorage) SaveChange(ctx context.Context, change *models.Change) error {
	if change == nil {
		return errors.New("change is nil")
	}

	data, err := json.Marshal(change)
	if err != nil {
		return fmt.Errorf("failed to marshal change: %w", err)
	}

	pipe := r.client.TxPipeline()
	pipe.Set(ctx, prefix(ctx)+"change:"+change.ID, data, r.ttl)
	indexKey := prefix(ctx) + "changes:by-time"
	pipe.ZAdd(ctx, indexKey, redis.Z{Score: float64(change.Timestamp.UnixNano()), Member: change.ID})
	r.expire(ctx, pipe, indexKey)
	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("failed to save change: %w", err)
	}
	return nil
}

func (r *RedisStorage) ListChanges(ctx context.Context, filter ChangeFilter) ([]*models.Change, error) {
	minScore, maxScore := scoreRange(filter.Since, filter.Until)
	ids, err := r.client.ZRevRangeByScore(ctx, prefix(ctx)+"changes:by-time", &redis.ZRangeBy{Min: minScore, Max: maxScore}).Result()
	if err != nil {
		return nil, fmt.Errorf("failed to list changes: %w", err)
	}

	changes := make([]*models.Change, 0, len(ids))
	for _, id := range ids {
		data, err := r.client.Get(ctx, prefix(ctx)+"change:"+id).Bytes()
		if errors.Is(err, redis.Nil) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("failed to get change: %w", err)
		}
		var change models.Change
		if err := json.Unmarshal(data, &change); err != nil {
			return nil, fmt.Errorf("failed to unmarshal change: %w", err)
		}
		changes = append(changes, &change)
	}
	return filterChanges(changes, filter), nil
}

func (r *RedisStorage) SaveDependencies(ctx context.Context, deps []models.Dependency) error {
	for _, dep := range deps {
		if dep.Service == "" || dep.DependsOn == "" || dep.Service == dep.DependsOn {
			continue
		}
		key := prefix(ctx) + "deps:" + escapeKeyPart(dep.Service)

		var existing *models.Dependency
		raw, err := r.client.HGet(ctx, key, dep.DependsOn).Bytes()
		if err == nil {
			var current models.Dependency
			if json.Unmarshal(raw, &current) == nil {
				existing = &current
			}
		} else if !errors.Is(err, redis.Nil) {
			return fmt.Errorf("failed to read dependency: %w", err)
		}

		merged := mergeDependency(existing, dep)
		data, err := json.Marshal(merged)
		if err != nil {
			return fmt.Errorf("failed to marshal dependency: %w", err)
		}

		pipe := r.client.TxPipeline()
		pipe.HSet(ctx, key, dep.DependsOn, data)
		r.expire(ctx, pipe, key)
		indexKey := prefix(ctx) + "deps:services"
		pipe.SAdd(ctx, indexKey, dep.Service)
		r.expire(ctx, pipe, indexKey)
		if _, err := pipe.Exec(ctx); err != nil {
			return fmt.Errorf("failed to save dependency: %w", err)
		}
	}
	return nil
}

func (r *RedisStorage) ListDependencies(ctx context.Context, service string) ([]models.Dependency, error) {
	services := []string{service}
	if service == "" {
		members, err := r.client.SMembers(ctx, prefix(ctx)+"deps:services").Result()
		if err != nil {
			return nil, fmt.Errorf("failed to list dependency services: %w", err)
		}
		services = members
	}

	result := make([]models.Dependency, 0)
	for _, svc := range services {
		entries, err := r.client.HGetAll(ctx, prefix(ctx)+"deps:"+escapeKeyPart(svc)).Result()
		if err != nil {
			return nil, fmt.Errorf("failed to read dependencies: %w", err)
		}
		for _, raw := range entries {
			var dep models.Dependency
			if err := json.Unmarshal([]byte(raw), &dep); err != nil {
				continue
			}
			result = append(result, dep)
		}
	}
	sortDependencies(result)
	return result, nil
}

func (r *RedisStorage) SaveValidation(ctx context.Context, v *models.Validation) error {
	if v == nil {
		return errors.New("validation is nil")
	}
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("failed to marshal validation: %w", err)
	}
	if err := r.client.Set(ctx, prefix(ctx)+"validation:"+v.ID, data, r.ttl).Err(); err != nil {
		return fmt.Errorf("failed to save validation: %w", err)
	}
	return nil
}

func (r *RedisStorage) GetValidation(ctx context.Context, id string) (*models.Validation, error) {
	data, err := r.client.Get(ctx, prefix(ctx)+"validation:"+id).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get validation: %w", err)
	}
	var v models.Validation
	if err := json.Unmarshal(data, &v); err != nil {
		return nil, fmt.Errorf("failed to unmarshal validation: %w", err)
	}
	return &v, nil
}

func (r *RedisStorage) jobsKey(ctx context.Context) string {
	return prefix(ctx) + "impact-jobs"
}

func (r *RedisStorage) ScheduleImpactJob(ctx context.Context, job *models.ImpactJob) error {
	if job == nil {
		return errors.New("job is nil")
	}
	if err := r.RemoveImpactJob(ctx, job.ID); err != nil {
		return err
	}
	data, err := json.Marshal(job)
	if err != nil {
		return fmt.Errorf("failed to marshal job: %w", err)
	}
	if err := r.client.ZAdd(ctx, r.jobsKey(ctx), redis.Z{Score: float64(job.DueAt.UnixNano()), Member: string(data)}).Err(); err != nil {
		return fmt.Errorf("failed to schedule job: %w", err)
	}
	return nil
}

func (r *RedisStorage) DueImpactJobs(ctx context.Context, before time.Time, limit int) ([]*models.ImpactJob, error) {
	rangeBy := &redis.ZRangeBy{Min: scoreMin, Max: strconv.FormatInt(before.UnixNano(), 10)}
	if limit > 0 {
		rangeBy.Count = int64(limit)
	}
	members, err := r.client.ZRangeByScore(ctx, r.jobsKey(ctx), rangeBy).Result()
	if err != nil {
		return nil, fmt.Errorf("failed to list due jobs: %w", err)
	}
	jobs := make([]*models.ImpactJob, 0, len(members))
	for _, member := range members {
		var job models.ImpactJob
		if err := json.Unmarshal([]byte(member), &job); err != nil {
			continue
		}
		jobs = append(jobs, &job)
	}
	sortJobsByDue(jobs)
	return jobs, nil
}

func (r *RedisStorage) RemoveImpactJob(ctx context.Context, id string) error {
	members, err := r.client.ZRange(ctx, r.jobsKey(ctx), 0, -1).Result()
	if err != nil {
		return fmt.Errorf("failed to read jobs: %w", err)
	}
	for _, member := range members {
		var job models.ImpactJob
		if err := json.Unmarshal([]byte(member), &job); err != nil || job.ID != id {
			continue
		}
		if err := r.client.ZRem(ctx, r.jobsKey(ctx), member).Err(); err != nil {
			return fmt.Errorf("failed to remove job: %w", err)
		}
	}
	return nil
}

func (r *RedisStorage) Purge(ctx context.Context, before time.Time) (int, error) {
	cutoff := strconv.FormatInt(before.UnixNano()-1, 10)
	removed := 0

	for _, index := range []struct{ index, keyPrefix string }{
		{"events:by-time", "event:"},
		{"incidents:by-time", "incident:"},
		{"changes:by-time", "change:"},
	} {
		indexKey := prefix(ctx) + index.index
		ids, err := r.client.ZRangeByScore(ctx, indexKey, &redis.ZRangeBy{Min: scoreMin, Max: cutoff}).Result()
		if err != nil {
			return removed, fmt.Errorf("failed to read %s: %w", index.index, err)
		}
		for _, id := range ids {
			pipe := r.client.TxPipeline()
			pipe.Del(ctx, prefix(ctx)+index.keyPrefix+id)
			pipe.ZRem(ctx, indexKey, id)
			if _, err := pipe.Exec(ctx); err != nil {
				return removed, fmt.Errorf("failed to purge %s%s: %w", index.keyPrefix, id, err)
			}
			removed++
		}
	}

	var cursor uint64
	pattern := prefix(ctx) + "deployment-history:*"
	for {
		keys, next, err := r.client.Scan(ctx, cursor, pattern, scanBatchSize).Result()
		if err != nil {
			return removed, fmt.Errorf("failed to scan histories: %w", err)
		}
		for _, key := range keys {
			n, err := r.client.ZRemRangeByScore(ctx, key, scoreMin, cutoff).Result()
			if err != nil {
				return removed, fmt.Errorf("failed to purge history: %w", err)
			}
			removed += int(n)
		}
		if next == 0 {
			break
		}
		cursor = next
	}

	return removed, nil
}

func (r *RedisStorage) Ping(ctx context.Context) error {
	if err := r.client.Ping(ctx).Err(); err != nil {
		return fmt.Errorf("redis ping failed: %w", err)
	}
	return nil
}

func (r *RedisStorage) Close() error {
	return r.client.Close()
}
