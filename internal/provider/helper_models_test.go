package provider

import (
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestHelperModelsNormalizeCloneAndYAML(t *testing.T) {
	rawYAML := `
name: qoder
type: openai
endpoint: https://example.invalid/v1
apikey: sk-test
model: main-model,fast-model
helperModel: " fast-model "
helperModels:
  SUMMARY: " fast-model "
  compact: "compact-model"
  classifier: ""
  subagent: "sub-model"
  unknown_role: "ignored"
`
	var p Provider
	if err := yaml.Unmarshal([]byte(rawYAML), &p); err != nil {
		t.Fatalf("yaml.Unmarshal: %v", err)
	}
	if !NormalizeProvider(&p) {
		t.Fatal("expected NormalizeProvider to report changes for HelperModels normalization")
	}
	want := map[string]string{
		"summary":  "fast-model",
		"compact":  "compact-model",
		"subagent": "sub-model",
	}
	if !reflect.DeepEqual(p.HelperModels, want) {
		t.Fatalf("HelperModels = %+v, want %+v", p.HelperModels, want)
	}
	if p.HelperModel != "fast-model" {
		t.Fatalf("HelperModel = %q, want fast-model", p.HelperModel)
	}

	// Second normalization is idempotent.
	if NormalizeProvider(&p) {
		t.Fatal("expected second NormalizeProvider to be idempotent")
	}

	// Clone deep-copies HelperModels.
	cloned := p.Clone()
	cloned.HelperModels["summary"] = "mutated"
	if p.HelperModels["summary"] != "fast-model" {
		t.Fatalf("Clone did not deep-copy HelperModels: original became %q", p.HelperModels["summary"])
	}

	// Empty or all-invalid HelperModels normalize to nil.
	empty := Provider{
		HelperModels: map[string]string{
			"invalid": "foo",
			"summary": "   ",
		},
	}
	if !NormalizeProvider(&empty) {
		t.Fatal("expected NormalizeProvider to drop invalid/empty HelperModels")
	}
	if empty.HelperModels != nil {
		t.Fatalf("expected nil HelperModels, got %+v", empty.HelperModels)
	}
}
