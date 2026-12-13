package router

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/CmfH009/microgravity/internal/config"
)

func TestGauntlet_DiscoverySurvivesHostileAndHungBackends(t *testing.T) {
	// 1. Hung server that sleeps 4 seconds (must abort within timeout)
	hungSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(4 * time.Second):
		case <-r.Context().Done():
		}
	}))
	defer hungSrv.Close()

	// 2. HTML SPA server (simulates hitting Magnitude root /v1/models instead of /inference/v1/models)
	htmlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><html><body>Magnitude UI</body></html>`))
	}))
	defer htmlSrv.Close()

	// 3. HTTP 500 + garbage JSON server
	brokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{not-valid-json`))
	}))
	defer brokenSrv.Close()

	// 4. Healthy LM Studio fallback server
	goodSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"data": [
					{"id": "text-embedding-nomic-embed-text-v1.5"},
					{"id": "bge-reranker-large"},
					{"id": "qwen3.5-0.8b-artemis"},
					{"id": "lfm2.5-24b-a2b-uncensored"}
				]
			}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer goodSrv.Close()

	t0 := time.Now()
	disc := DiscoverLocalModels(context.Background(), DiscoveryEndpoints{
		OllamaURL:    hungSrv.URL,
		MagnitudeURL: htmlSrv.URL,
		LlamaNVMeURL: brokenSrv.URL,
		LMStudioURL:  goodSrv.URL + "/v1",
		Timeout:      250 * time.Millisecond,
	})
	elapsed := time.Since(t0)

	if elapsed > 1200*time.Millisecond {
		t.Fatalf("discovery took too long (%v) on hung backend; timeout enforcement failed", elapsed)
	}
	if disc.PreferredClient != ProviderOpenAI {
		t.Fatalf("PreferredClient = %q, want openai fallback", disc.PreferredClient)
	}
	if disc.OpenAIBaseURL != goodSrv.URL+"/v1" {
		t.Fatalf("OpenAIBaseURL = %q, want %q", disc.OpenAIBaseURL, goodSrv.URL+"/v1")
	}
	if len(disc.Models) != 2 {
		t.Fatalf("expected embedding/rerank models filtered leaving 2 chat models, got %d: %+v", len(disc.Models), disc.Models)
	}
	if disc.FastModel != "qwen3.5-0.8b-artemis" {
		t.Fatalf("FastModel = %q, want qwen3.5-0.8b-artemis", disc.FastModel)
	}
	if disc.HeavyModel != "lfm2.5-24b-a2b-uncensored" {
		t.Fatalf("HeavyModel = %q, want lfm2.5-24b-a2b-uncensored", disc.HeavyModel)
	}
}

func TestGauntlet_DiscoveryRespectsContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	hungSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
	}))
	defer hungSrv.Close()

	t0 := time.Now()
	disc := DiscoverLocalModels(ctx, DiscoveryEndpoints{
		OllamaURL: hungSrv.URL,
		Timeout:   2 * time.Second,
	})
	if time.Since(t0) > 500*time.Millisecond {
		t.Fatalf("cancelled ctx took %v", time.Since(t0))
	}
	if len(disc.Models) != 0 {
		t.Fatalf("expected 0 models on cancelled context, got %d", len(disc.Models))
	}
}

func TestGauntlet_ApplyLocalDiscoveryNeverOverridesExplicitFlags(t *testing.T) {
	disc := LocalDiscovery{
		PreferredClient: ProviderOpenAI,
		OpenAIBaseURL:   "http://127.0.0.1:10100/inference/v1",
		FastModel:       "lfm2.5-350m",
		HeavyModel:      "qwen4-35b-a3b",
		Models: []DiscoveredModel{
			{ID: "lfm2.5-350m", Provider: ProviderOpenAI, Backend: "magnitude", BaseURL: "http://127.0.0.1:10100/inference/v1"},
			{ID: "qwen4-35b-a3b", Provider: ProviderOpenAI, Backend: "magnitude", BaseURL: "http://127.0.0.1:10100/inference/v1"},
		},
	}

	// Case 1: Explicit --model flag must be preserved untouched
	explicitModelCfg := ResolveConfig(ConfigInput{
		Config:    &config.Config{},
		ModelFlag: "my-custom-model:latest",
	})
	afterModel := ApplyLocalDiscovery(explicitModelCfg, disc, true)
	if afterModel.ActiveModel != "my-custom-model:latest" || afterModel.OpenAIBaseURL != "" {
		t.Fatalf("ApplyLocalDiscovery clobbered explicit --model: %+v", afterModel)
	}

	// Case 2: Explicit --base-url must be preserved untouched
	explicitURLCfg := ResolveConfig(ConfigInput{
		Config:      &config.Config{},
		RoutePolicy: RoutePolicy{OpenAIBaseURL: "http://127.0.0.1:9999/v1"},
	})
	afterURL := ApplyLocalDiscovery(explicitURLCfg, disc, false)
	if afterURL.OpenAIBaseURL != "http://127.0.0.1:9999/v1" {
		t.Fatalf("ApplyLocalDiscovery clobbered explicit --base-url: %+v", afterURL)
	}

	// Case 3: Stale deleted legacy model ("gemma:2b") in config seamlessly upgrades to user's actual model
	staleCfg := ResolveConfig(ConfigInput{
		Config: &config.Config{ActiveModel: "gemma:2b"},
	})
	upgraded := ApplyLocalDiscovery(staleCfg, disc, false)
	if upgraded.ActiveModel != "lfm2.5-350m" || upgraded.LocalHeavyModel != "qwen4-35b-a3b" {
		t.Fatalf("expected stale deleted gemma:2b to upgrade to discovered user models, got %+v", upgraded)
	}
	if !upgraded.SkipCloudAuth() {
		t.Fatal("local-only discovered config must skip cloud auth")
	}
}

func TestGauntlet_PlanLocalOnlyNeverDispatchesToCloud(t *testing.T) {
	r := newTestRouter(95) // even at 95% RAM!
	plan := r.Plan("design and refactor a massive distributed architecture and search web today", RoutePolicy{
		RoutingMode:     ModeLocalOnly,
		LocalFastModel:  "lfm2.5-350m",
		LocalHeavyModel: "qwen4-35b-a3b",
		CloudModel:      "gemini-3.6-flash",
	})
	for _, step := range plan.Steps {
		if step.Provider == ProviderCloud || strings.HasPrefix(step.Model, "gemini-") {
			t.Fatalf("local-only route leaked to cloud step: %+v", plan)
		}
	}
	if len(plan.Steps) == 0 || plan.Steps[0].Model != "qwen4-35b-a3b" {
		t.Fatalf("expected heavy local model on complex prompt, got %+v", plan.Steps)
	}
}
