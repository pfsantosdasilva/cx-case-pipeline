package contracts

import (
	"encoding/json"
	"strings"
	"testing"
	"testing/fstest"
)

func sample(t *testing.T, name string) string {
	t.Helper()
	b, err := FS.ReadFile("events/samples/" + name + ".json")
	if err != nil {
		t.Fatalf("sample %s: %v", name, err)
	}
	return string(b)
}

func TestEveryEventHasSample(t *testing.T) {
	names := Events()
	if len(names) != 4 {
		t.Fatalf("events = %v, want 4", names)
	}
	for _, n := range names {
		if err := Validate(n, []byte(sample(t, n))); err != nil {
			t.Errorf("sample %s: %v", n, err)
		}
	}
}

func TestEverySampleHasSchema(t *testing.T) {
	known := map[string]bool{}
	for _, n := range Events() {
		known[n] = true
	}
	entries, err := FS.ReadDir("events/samples")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !known[strings.TrimSuffix(e.Name(), ".json")] {
			t.Errorf("sample %s has no schema", e.Name())
		}
	}
}

func TestValidateFailures(t *testing.T) {
	long := strings.Repeat("x", 2000)
	tests := []struct {
		name, event, detail, want string
	}{
		{"unknown event", "nope", `{}`, "unknown event"},
		{"invalid json", "case.resolved", `{`, "invalid JSON"},
		{"trailing data", "case.resolved", sample(t, "case.resolved") + `{}`, "invalid JSON"},
		{"not object", "case.resolved", `[]`, "detail: want object"},
		{"missing required", "case.resolved", `{"case_id":"c"}`, "required"},
		{"missing event_id", "case.classified", strings.Replace(sample(t, "case.classified"), `"event_id": "evt-0003",`, "", 1), "detail.event_id: required"},
		{"extra field", "case.resolved", strings.Replace(sample(t, "case.resolved"), `"case_id"`, `"extra": 1, "case_id"`, 1), "detail.extra: additional property not allowed"},
		{"wrong type", "case.classified", strings.Replace(sample(t, "case.classified"), `0.92`, `"high"`, 1), "detail.confidence: want number"},
		{"enum", "incident.detected", strings.Replace(sample(t, "incident.detected"), `"high"`, `"huge"`, 1), "detail.severity: not in enum"},
		{"too long", "case.resolved", strings.Replace(sample(t, "case.resolved"), `Duplicate charge refunded.`, long, 1), "detail.resolution: longer than 1000"},
		{"empty string", "case.resolved", strings.Replace(sample(t, "case.resolved"), `"agent"`, `""`, 1), "detail.resolved_by: shorter than 1"},
		{"bad timestamp", "case.resolved", strings.Replace(sample(t, "case.resolved"), `2026-12-08T11:00:00Z`, `yesterday`, 1), "detail.resolved_at: not an RFC 3339"},
		{"above maximum", "case.classified", strings.Replace(sample(t, "case.classified"), `0.92`, `1.5`, 1), "above maximum"},
		{"below minimum", "case.classified", strings.Replace(sample(t, "case.classified"), `0.92`, `-0.1`, 1), "below minimum"},
		{"array item type", "incident.detected", strings.Replace(sample(t, "incident.detected"), `"ACC-2"`, `7`, 1), "detail.account_ids[1]: want string"},
		{"array too long", "incident.detected", strings.Replace(sample(t, "incident.detected"), `["ACC-1", "ACC-2"]`, "["+strings.Repeat(`"a",`, 100)+`"a"]`, 1), "more than 100 items"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := Validate(tt.event, []byte(tt.detail))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want containing %q", err, tt.want)
			}
		})
	}
}

func TestOptionalFieldsMayBeOmitted(t *testing.T) {
	d := strings.Replace(sample(t, "handoff.requested"), `,
  "reason": "customer asked for a human"`, "", 1)
	if err := Validate("handoff.requested", []byte(d)); err != nil {
		t.Fatal(err)
	}
}

func TestSchemaSubsetOtherTypes(t *testing.T) {
	fsys := fstest.MapFS{"e/x.json": {Data: []byte(`{"type":"object","properties":{"n":{"type":"integer"},"b":{"type":"boolean"}}}`)}}
	m, err := loadFS(fsys, "e")
	if err != nil {
		t.Fatal(err)
	}
	s := m["x"]
	for _, v := range []map[string]any{{"n": jsonNum("3"), "b": true}} {
		if err := s.validate("d", v); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.validate("d", map[string]any{"n": jsonNum("3.5")}); err == nil {
		t.Error("want integer error")
	}
	if err := s.validate("d", map[string]any{"b": "x"}); err == nil {
		t.Error("want boolean error")
	}
}

func TestLoadRejectsUnsupportedSchemas(t *testing.T) {
	tests := map[string]string{
		"unknown keyword": `{"type":"object","pattern":"x"}`,
		"unknown nested":  `{"type":"object","properties":{"a":{"type":"string","oneOf":[]}}}`,
		"unknown type":    `{"type":"null"}`,
		"unknown format":  `{"type":"string","format":"email"}`,
		"missing type":    `{"properties":{}}`,
		"bad json":        `{`,
		"nested $id":      `{"type":"object","properties":{"a":{"type":"string","$id":"x"}}}`,
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := loadFS(fstest.MapFS{"e/x.json": {Data: []byte(body)}}, "e")
			if err == nil {
				t.Fatal("want error")
			}
		})
	}
}

func jsonNum(s string) json.Number { return json.Number(s) }
