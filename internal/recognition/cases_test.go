// SPDX-License-Identifier: GPL-3.0-or-later

package recognition

import (
	"bytes"
	"os"
	"testing"

	"gopkg.in/yaml.v3"
)

// caseLevels maps the level names used in testdata/recognition/*.yaml.
var caseLevels = map[string]Level{
	"minimal":  LevelMinimal,
	"trigrams": LevelTrigrams,
	"lookup":   LevelLookup,
	"full":     LevelFull,
	"unknown":  Level(99),
}

type normalizeCase struct {
	Name  string `yaml:"name"`
	In    string `yaml:"in"`
	Level string `yaml:"level"`
	Want  string `yaml:"want"`
}

// TestRecognitionCases runs the data-driven cases in testdata/recognition. Add a case by
// adding YAML (schema.json), not Go.
func TestRecognitionCases(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/recognition/normalize.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Cases []normalizeCase `yaml:"cases"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&file); err != nil {
		t.Fatal(err)
	}
	if len(file.Cases) == 0 {
		t.Fatal("no cases")
	}
	seen := map[string]bool{}
	for _, c := range file.Cases {
		level, ok := caseLevels[c.Level]
		if !ok {
			t.Fatalf("case %q: unknown level %q", c.Name, c.Level)
		}
		if c.Name == "" || seen[c.Name] {
			t.Fatalf("case name %q is empty or duplicated", c.Name)
		}
		seen[c.Name] = true
		t.Run(c.Name, func(t *testing.T) {
			if got := Normalize(c.In, level); got != c.Want {
				t.Errorf("Normalize(%q, %v) = %q, want %q", c.In, level, got, c.Want)
			}
		})
	}
}
