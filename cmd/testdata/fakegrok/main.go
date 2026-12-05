package main

import (
	"encoding/json"
	"os"
)

type fakeGrokTrace struct {
	Args         []string
	GrokBase     string
	XAIKey       string
	GrokCfg      string
	GrokAuth     string
	AuthContents string
	ListURL      string
	AuthProvider string
}

func main() {
	trace := fakeGrokTrace{
		Args:         os.Args[1:],
		GrokBase:     os.Getenv("GROK_MODELS_BASE_URL"),
		XAIKey:       os.Getenv("XAI_API_KEY"),
		GrokCfg:      os.Getenv("GROK_CONFIG"),
		GrokAuth:     os.Getenv("GROK_AUTH_PATH"),
		ListURL:      os.Getenv("GROK_MODELS_LIST_URL"),
		AuthProvider: os.Getenv("GROK_AUTH_PROVIDER_COMMAND"),
	}
	if trace.GrokAuth != "" {
		raw, err := os.ReadFile(trace.GrokAuth)
		if err != nil {
			os.Exit(1)
		}
		trace.AuthContents = string(raw)
	}
	raw, err := json.Marshal(trace)
	if err != nil {
		os.Exit(1)
	}
	if err := os.WriteFile(os.Getenv("GBX_FAKE_TRACE"), raw, 0o600); err != nil {
		os.Exit(1)
	}
}
