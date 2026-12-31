package cmd

import (
	"testing"

	"github.com/acpldev/gbx/internal/provider"
)

func TestOneMModelsFromProviderDetectsOnlySuffixMarkers(t *testing.T) {
	p := provider.Provider{
		Model: "gpt[1m],model-with-[1m]-inside,haiku [1m] ,subagent[1m]",
	}
	models := oneMModelsFromProvider(p)
	if len(models) != 3 || models[0] != "gpt" || models[1] != "haiku" || models[2] != "subagent" {
		t.Fatalf("detected models = %+v", models)
	}
}
