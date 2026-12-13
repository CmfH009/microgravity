package router

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestDiscoverLocalModels_PrefersUserInstalledOllamaAndClassifiesTiers(t *testing.T) {
	ollamaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/tags" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"models": [
					{"name": "nomic-embed-text:latest", "size": 274000000},
					{"name": "gemma4:e2b", "size": 2400000000},
					{"name": "orbit-sec-coder:32k", "size": 4500000000},
					{"name": "gemma4:12b", "size": 7600000000}
				]
			}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer ollamaSrv.Close()

	disc := DiscoverLocalModels(context.Background(), DiscoveryEndpoints{
		OllamaURL: ollamaSrv.URL,
		Timeout:   time.Second,
	})

	if disc.PreferredClient != ProviderOllama {
		t.Fatalf("PreferredClient = %q, want ollama", disc.PreferredClient)
	}
	if len(disc.Models) != 3 {
		t.Fatalf("expected 3 non-embedding models, got %d: %+v", len(disc.Models), disc.Models)
	}
	if disc.FastModel != "gemma4:e2b" {
		t.Fatalf("FastModel = %q, want gemma4:e2b", disc.FastModel)
	}
	if disc.HeavyModel != "gemma4:12b" {
		t.Fatalf("HeavyModel = %q, want gemma4:12b", disc.HeavyModel)
	}
}

func TestDiscoverLocalModels_FallsBackToMagnitudeWhenOllamaOffline(t *testing.T) {
	magSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/inference/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"data": [
					{"id": "hf:LiquidAI/LFM3-1.7B-GGUF/LFM3-1.7B-QAD-Q4_0.gguf", "name": "Liquid LFM3 1.7B"},
					{"id": "hf:ISTA-DASLab/Qwen4-35B-A3B-GSQ-RCO-GGUF/Qwen4-35B-A3B-GSQ-RCO-IQ2_S-00001-of-00002.gguf", "name": "Qwen4 35B-A3B"}
				]
			}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer magSrv.Close()

	disc := DiscoverLocalModels(context.Background(), DiscoveryEndpoints{
		MagnitudeURL: magSrv.URL + "/inference/v1",
		Timeout:      time.Second,
	})

	if disc.PreferredClient != ProviderOpenAI {
		t.Fatalf("PreferredClient = %q, want openai", disc.PreferredClient)
	}
	if disc.OpenAIBaseURL != magSrv.URL+"/inference/v1" {
		t.Fatalf("OpenAIBaseURL = %q, want %q", disc.OpenAIBaseURL, magSrv.URL+"/inference/v1")
	}
	if disc.FastModel != "hf:LiquidAI/LFM3-1.7B-GGUF/LFM3-1.7B-QAD-Q4_0.gguf" {
		t.Fatalf("FastModel = %q", disc.FastModel)
	}
	if disc.HeavyModel != "hf:ISTA-DASLab/Qwen4-35B-A3B-GSQ-RCO-GGUF/Qwen4-35B-A3B-GSQ-RCO-IQ2_S-00001-of-00002.gguf" {
		t.Fatalf("HeavyModel = %q", disc.HeavyModel)
	}

	resolved := ResolveConfig(ConfigInput{})
	applied := ApplyLocalDiscovery(resolved, disc, false)
	if applied.OpenAIBaseURL != magSrv.URL+"/inference/v1" || applied.OpenAIModel != disc.FastModel {
		t.Fatalf("ApplyLocalDiscovery failed to bind Magnitude: %+v", applied)
	}
}

func TestApplyLocalDiscovery_RebindsPersistedMagnitudeModelAcrossRestarts(t *testing.T) {
	magURL := "http://127.0.0.1:10100/inference/v1"
	magID := "hf:HauhauCS/Gemma-4-E4B-Uncensored-HauhauCS-Aggressive/Gemma-4-E4B-Uncensored-HauhauCS-Aggressive-Q4_K_P.gguf"
	disc := LocalDiscovery{
		PreferredClient: ProviderOllama,
		FastModel:       "gemma4:e2b",
		HeavyModel:      "gemma4:12b",
		Models: []DiscoveredModel{
			{ID: "gemma4:e2b", Name: "gemma4:e2b", Provider: ProviderOllama, Backend: "ollama", BaseURL: "http://127.0.0.1:11434"},
			{ID: magID, Name: "Gemma 4 E4B Uncensored", Provider: ProviderOpenAI, Backend: "magnitude", BaseURL: magURL},
		},
	}

	// Simulate restart where config.json saved ActiveModel = hf:... without OpenAIBaseURL.
	resolved := ResolveConfig(ConfigInput{
		RoutePolicy: RoutePolicy{ActiveModel: magID},
	})
	applied := ApplyLocalDiscovery(resolved, disc, false)
	if applied.ExplicitProvider != ProviderOpenAI {
		t.Fatalf("ExplicitProvider = %q, want %q", applied.ExplicitProvider, ProviderOpenAI)
	}
	if applied.OpenAIBaseURL != magURL {
		t.Fatalf("OpenAIBaseURL = %q, want %q", applied.OpenAIBaseURL, magURL)
	}
	if applied.OpenAIModel != magID || applied.ActiveModel != magID {
		t.Fatalf("expected persisted Magnitude model preserved, got active=%q openai=%q", applied.ActiveModel, applied.OpenAIModel)
	}
}

func TestApplyLocalDiscovery_ClearsStaleOpenAIURLWhenSavedModelIsOllama(t *testing.T) {
	disc := LocalDiscovery{
		PreferredClient: ProviderOllama,
		FastModel:       "gemma4:e2b",
		HeavyModel:      "gemma4:12b",
		Models: []DiscoveredModel{
			{ID: "gemma4:e2b", Name: "gemma4:e2b", Provider: ProviderOllama, Backend: "ollama", BaseURL: "http://127.0.0.1:11434"},
		},
	}

	// Config had stale OpenAIBaseURL from a previous Magnitude session, but active model is on Ollama.
	resolved := ResolveConfig(ConfigInput{
		RoutePolicy: RoutePolicy{
			ActiveModel:   "gemma4:e2b",
			OpenAIBaseURL: "http://127.0.0.1:10100/inference/v1",
		},
	})
	applied := ApplyLocalDiscovery(resolved, disc, false)
	if applied.ExplicitProvider != ProviderOllama {
		t.Fatalf("ExplicitProvider = %q, want %q", applied.ExplicitProvider, ProviderOllama)
	}
	if applied.OpenAIBaseURL != "" || applied.OpenAIModel != "" {
		t.Fatalf("expected stale OpenAIBaseURL/OpenAIModel cleared, got url=%q model=%q", applied.OpenAIBaseURL, applied.OpenAIModel)
	}
}

func TestApplyLocalDiscovery_HealsMissingSavedModelOnFreshInstallOrStoppedBackend(t *testing.T) {
	magURL := "http://127.0.0.1:10100/inference/v1"
	fastID := "hf:LiquidAI/LFM3-1.7B-GGUF/LFM3-1.7B-QAD-Q4_0.gguf"
	disc := LocalDiscovery{
		PreferredClient: ProviderOpenAI,
		OpenAIBaseURL:   magURL,
		FastModel:       fastID,
		HeavyModel:      fastID,
		Models: []DiscoveredModel{
			{ID: fastID, Name: "Liquid LFM3 1.7B", Provider: ProviderOpenAI, Backend: "magnitude", BaseURL: magURL},
		},
	}

	// Saved model was uninstalled / from another machine, and --model flag was NOT passed.
	resolved := ResolveConfig(ConfigInput{
		RoutePolicy: RoutePolicy{
			ActiveModel:   "deleted-model:latest",
			OpenAIBaseURL: "http://127.0.0.1:1234/v1",
		},
	})
	applied := ApplyLocalDiscovery(resolved, disc, false)
	if applied.ActiveModel != fastID || applied.OpenAIBaseURL != magURL || applied.ExplicitProvider != ProviderOpenAI {
		t.Fatalf("expected fallback to live discovered fast model, got %+v", applied)
	}

	// When explicitModelFlag=true (user passed --model on CLI), respect their explicit choice.
	explicitApplied := ApplyLocalDiscovery(ResolveConfig(ConfigInput{ModelFlag: "custom-model:latest"}), disc, true)
	if explicitApplied.ActiveModel != "custom-model:latest" {
		t.Fatalf("explicitModelFlag=true was overwritten: got %+v", explicitApplied)
	}
}

func TestResolveDiscoveredModel(t *testing.T) {
	eps := DiscoveryEndpoints{
		OllamaURL:    "http://127.0.0.1:11434",
		MagnitudeURL: "http://127.0.0.1:10100/inference/v1",
		LlamaNVMeURL: "http://127.0.0.1:11435/v1",
		LMStudioURL:  "http://127.0.0.1:1234/v1",
	}

	cases := []struct {
		name         string
		modelID      string
		provider     string
		wantOK       bool
		wantProvider string
		wantBackend  string
		wantBaseURL  string
	}{
		{"magnitude", "hf:foo/bar.gguf", "magnitude", true, ProviderOpenAI, "magnitude", eps.MagnitudeURL},
		{"llamacpp-nvme", "qwen3-4b", "llamacpp-nvme", true, ProviderOpenAI, "llamacpp-nvme", eps.LlamaNVMeURL},
		{"lm-studio", "llama-3.2", "LM-Studio", true, ProviderOpenAI, "lm-studio", eps.LMStudioURL},
		{"ollama", "gemma4:e2b", "ollama", true, ProviderOllama, "ollama", eps.OllamaURL},
		{"unknown provider", "gpt-4o", "cloud", false, "", "", ""},
		{"empty model", "", "ollama", false, "", "", ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ResolveDiscoveredModel(tc.modelID, tc.provider, eps)
			if ok != tc.wantOK {
				t.Fatalf("ResolveDiscoveredModel(%q, %q) ok = %v, want %v", tc.modelID, tc.provider, ok, tc.wantOK)
			}
			if !tc.wantOK {
				return
			}
			if got.ID != tc.modelID || got.Provider != tc.wantProvider || got.Backend != tc.wantBackend || got.BaseURL != tc.wantBaseURL {
				t.Fatalf("got %+v, want provider=%q backend=%q baseURL=%q", got, tc.wantProvider, tc.wantBackend, tc.wantBaseURL)
			}
		})
	}
}

func TestDiscoverLocalModels_AutoStartFieldSupported(t *testing.T) {
	ollamaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/tags" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"models": [{"name": "gemma4:e2b", "size": 2400000000}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer ollamaSrv.Close()

	disc := DiscoverLocalModels(context.Background(), DiscoveryEndpoints{
		OllamaURL: ollamaSrv.URL,
		AutoStart: true,
		Timeout:   time.Second,
	})
	if len(disc.Models) != 1 || disc.Models[0].ID != "gemma4:e2b" {
		t.Fatalf("expected 1 model with AutoStart=true, got %+v", disc.Models)
	}
}


