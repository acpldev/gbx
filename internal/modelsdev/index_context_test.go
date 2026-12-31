package modelsdev

import "testing"

func TestIndexContextWindowResolutionAndAmbiguity(t *testing.T) {
	raw := []byte(`{
		"openai": {
			"id": "openai",
			"models": {
				"gpt-5": {
					"id": "gpt-5",
					"name": "GPT-5",
					"canonical_model_id": "openai/gpt-5",
					"modalities": {"input": ["text", "image"]},
					"limit": {"context": 400000, "output": 128000}
				}
			}
		},
		"mirror-a": {
			"id": "mirror-a",
			"models": {
				"shared-model": {
					"id": "shared-model",
					"name": "Shared Model",
					"limit": {"context": 128000, "output": 16384}
				}
			}
		},
		"mirror-b": {
			"id": "mirror-b",
			"models": {
				"shared-model": {
					"id": "shared-model",
					"name": "Shared Model",
					"limit": {"context": 256000, "output": 16384}
				}
			}
		}
	}`)
	idx, err := newIndex(raw)
	if err != nil {
		t.Fatalf("newIndex: %v", err)
	}

	if got, ok := idx.ContextWindow("openai", "gpt-5", "GPT-5"); !ok || got != 400000 {
		t.Fatalf("ContextWindow(openai, gpt-5) = (%d, %v), want (400000, true)", got, ok)
	}
	if got, ok := idx.ContextWindow("", "gpt-5", ""); !ok || got != 400000 {
		t.Fatalf("ContextWindow('', gpt-5) = (%d, %v), want (400000, true)", got, ok)
	}
	// Equal-priority conflicting context windows must not guess when provider is omitted.
	if got, ok := idx.ContextWindow("", "shared-model", ""); ok {
		t.Fatalf("expected ambiguous ContextWindow to return false, got (%d, true)", got)
	}
	// Exact provider resolves cleanly.
	if got, ok := idx.ContextWindow("mirror-b", "shared-model", ""); !ok || got != 256000 {
		t.Fatalf("ContextWindow(mirror-b, shared-model) = (%d, %v), want (256000, true)", got, ok)
	}
}
