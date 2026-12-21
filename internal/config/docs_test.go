/*
Tests that keep the configuration documentation honest. Every YAML example
in README.md, docs/configuration.md and docs/sinks.md must decode with
unknown keys rejected, so a misspelled or removed key fails here, and must
pass Load, so the examples are valid configurations and not just valid
YAML. Environment variables named by keyEnv, urlEnv, tokenEnv and
secretEnv are set to placeholders first. docs/sinks.md must also show
every sink type, list every sink event kind and describe every sink target
field.
*/
package config

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

var (
	yamlBlockPattern = regexp.MustCompile("(?s)```yaml\n(.*?)```")
	envRefPattern    = regexp.MustCompile(`\b(?:key|url|token|secret)Env:\s*([A-Z][A-Z0-9_]*)`)
	sinkTypePattern  = regexp.MustCompile(`(?m)^\s*(?:-\s+)?type:\s*(\S+)`)
)

func readDoc(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(name)))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(data)
}

func yamlBlocks(doc string) []string {
	matches := yamlBlockPattern.FindAllStringSubmatch(doc, -1)
	blocks := make([]string, 0, len(matches))
	for _, m := range matches {
		blocks = append(blocks, m[1])
	}
	return blocks
}

func TestDocumentedExamplesLoad(t *testing.T) {
	for _, name := range []string{"README.md", "docs/configuration.md", "docs/sinks.md"} {
		doc := readDoc(t, name)
		blocks := yamlBlocks(doc)
		if len(blocks) == 0 {
			t.Fatalf("%s: no yaml examples found", name)
		}
		for _, m := range envRefPattern.FindAllStringSubmatch(doc, -1) {
			t.Setenv(m[1], "https://placeholder.example.com/"+strings.ToLower(m[1]))
		}
		for i, block := range blocks {
			decoder := yaml.NewDecoder(bytes.NewReader([]byte(block)))
			decoder.KnownFields(true)
			if err := decoder.Decode(Default()); err != nil {
				t.Errorf("%s example %d: %v\n%s", name, i+1, err, block)
				continue
			}
			if _, err := Load(writeConfig(t, block)); err != nil {
				t.Errorf("%s example %d does not load: %v\n%s", name, i+1, err, block)
			}
		}
	}
}

func TestSinkDocsCoverEveryTypeKindAndField(t *testing.T) {
	doc := readDoc(t, "docs/sinks.md")

	shown := map[string]bool{}
	for _, block := range yamlBlocks(doc) {
		for _, m := range sinkTypePattern.FindAllStringSubmatch(block, -1) {
			shown[m[1]] = true
		}
	}
	for _, sinkType := range SinkTypes {
		if !shown[sinkType] {
			t.Errorf("docs/sinks.md has no example for sink type %q", sinkType)
		}
	}

	for _, kind := range SinkEvents {
		if !strings.Contains(doc, "| `"+kind+"` |") {
			t.Errorf("docs/sinks.md does not describe event kind %q", kind)
		}
	}

	fields := reflect.TypeFor[SinkConfig]()
	for i := 0; i < fields.NumField(); i++ {
		tag := strings.Split(fields.Field(i).Tag.Get("yaml"), ",")[0]
		if !strings.Contains(doc, "`"+tag+"`") {
			t.Errorf("docs/sinks.md does not describe target field %q", tag)
		}
	}
}
