package cmd

import (
	"github.com/CmfH009/microgravity/internal/router"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CmfH009/microgravity/internal/config"
)

func TestBuildEngineSession_RebindsPersistedMagnitudeModelOnRestart(t *testing.T) {
	tmp := isolateCmdTestEnv(t)

	magID := "hf:HauhauCS/Gemma-4-E4B-Uncensored-HauhauCS-Aggressive/Gemma-4-E4B-Uncensored-HauhauCS-Aggressive-Q4_K_P.gguf"
	magSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/inference/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"` + magID + `","name":"Gemma 4 E4B Uncensored"}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer magSrv.Close()

	t.Setenv("OLLAMA_HOST", "http://127.0.0.1:1")
	t.Setenv("MG_MAGNITUDE_URL", magSrv.URL+"/inference/v1")
	t.Setenv("MG_LLAMA_NVME_URL", "http://127.0.0.1:1/v1")
	t.Setenv("MG_LMSTUDIO_URL", "http://127.0.0.1:1/v1")

	// Simulate config.json saving ActiveModel without OpenAIBaseURL (pre-fix state).
	if err := config.SetActiveModel(magID); err != nil {
		t.Fatalf("SetActiveModel failed: %v", err)
	}

	sess, cleanup, err := BuildEngineSession(context.Background(), SessionOptions{
		RoutePolicy: router.RoutePolicy{
			ActiveModel: magID,
		},
		SessionName: "restart-magnitude-rebind",
		Cwd:         tmp,
	})
	if err != nil {
		t.Fatalf("BuildEngineSession failed: %v", err)
	}
	defer cleanup()

	if sess.Config.ExplicitProvider != "openai" {
		t.Fatalf("ExplicitProvider = %q, want openai", sess.Config.ExplicitProvider)
	}
	if sess.Config.OpenAIBaseURL != magSrv.URL+"/inference/v1" {
		t.Fatalf("OpenAIBaseURL = %q, want %q", sess.Config.OpenAIBaseURL, magSrv.URL+"/inference/v1")
	}
	if sess.Config.OpenAIModel != magID || sess.Config.ActiveModel != magID {
		t.Fatalf("expected Magnitude model bound, got active=%q openai=%q", sess.Config.ActiveModel, sess.Config.OpenAIModel)
	}
	if sess.OpenAIClient == nil {
		t.Fatalf("expected OpenAIClient initialized for re-bound Magnitude model")
	}
}

func TestBuildEngineSession_AutoDiscoversOnFreshInstallEvenWithDefaultActiveModel(t *testing.T) {
	tmp := isolateCmdTestEnv(t)

	fastID := "hf:LiquidAI/LFM3-1.7B-GGUF/LFM3-1.7B-QAD-Q4_0.gguf"
	magSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/inference/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"` + fastID + `","name":"Liquid LFM3 1.7B"}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer magSrv.Close()

	t.Setenv("OLLAMA_HOST", "http://127.0.0.1:1")
	t.Setenv("MG_MAGNITUDE_URL", magSrv.URL+"/inference/v1")
	t.Setenv("MG_LLAMA_NVME_URL", "http://127.0.0.1:1/v1")
	t.Setenv("MG_LMSTUDIO_URL", "http://127.0.0.1:1/v1")

	// Simulate mg tui / mg -p passing default resolved ActiveModel ("gemma4:e2b") on a fresh machine
	// that only has Magnitude running.
	sess, cleanup, err := BuildEngineSession(context.Background(), SessionOptions{
		RoutePolicy: router.RoutePolicy{
			ActiveModel: "gemma4:e2b",
		},
		SessionName: "fresh-install-autodiscover",
		Cwd:         tmp,
	})
	if err != nil {
		t.Fatalf("BuildEngineSession failed: %v", err)
	}
	defer cleanup()

	if sess.Config.ExplicitProvider != "openai" {
		t.Fatalf("ExplicitProvider = %q, want openai", sess.Config.ExplicitProvider)
	}
	if sess.Config.OpenAIBaseURL != magSrv.URL+"/inference/v1" {
		t.Fatalf("OpenAIBaseURL = %q, want %q", sess.Config.OpenAIBaseURL, magSrv.URL+"/inference/v1")
	}
	if sess.Config.ActiveModel != fastID {
		t.Fatalf("ActiveModel = %q, want %q", sess.Config.ActiveModel, fastID)
	}
}

func TestRunPrintPrompt_DoesNotDoublePrintStreamedText(t *testing.T) {
	var out strings.Builder
	streamedRun := func(prompt string, w interface{ Write([]byte) (int, error) }) (string, error) {
		if w != nil {
			_, _ = w.Write([]byte("Hello once"))
		}
		return "Hello once", nil
	}
	err := dispatchPrintTurn("say hi", "text", "", &out, streamedRun)
	if err != nil {
		t.Fatalf("dispatchPrintTurn failed: %v", err)
	}
	got := out.String()
	if strings.Count(got, "Hello once") != 1 {
		t.Fatalf("expected response printed exactly once, got %q", got)
	}

	// Non-streaming fallback must still print once.
	out.Reset()
	nonStreamRun := func(prompt string, w interface{ Write([]byte) (int, error) }) (string, error) {
		return "Fallback once", nil
	}
	err = dispatchPrintTurn("say hi", "text", "", &out, nonStreamRun)
	if err != nil {
		t.Fatalf("dispatchPrintTurn fallback failed: %v", err)
	}
	if strings.Count(out.String(), "Fallback once") != 1 {
		t.Fatalf("expected non-streamed fallback printed once, got %q", out.String())
	}

	// JSON output format must emit valid JSON and suppress raw streaming.
	out.Reset()
	err = dispatchPrintTurn("say hi", "json", "", &out, streamedRun)
	if err != nil {
		t.Fatalf("dispatchPrintTurn json failed: %v", err)
	}
	if !strings.Contains(out.String(), `"response": "Hello once"`) {
		t.Fatalf("expected JSON envelope, got %q", out.String())
	}
}

func TestChatAndTUIFlags_DoNotCollide(t *testing.T) {
	if chatCmd.Flags().Lookup("model").DefValue == tuiCmd.Flags().Lookup("model").DefValue {
		t.Fatalf("chatCmd and tuiCmd should have independent model defaults")
	}
	if modelName == tuiModelName && modelName == "" {
		t.Fatalf("tuiCmd init clobbered chatCmd modelName default")
	}
}

