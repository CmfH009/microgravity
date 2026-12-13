package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/CmfH009/microgravity/internal/mcp"
	"github.com/CmfH009/microgravity/internal/router"
	"github.com/CmfH009/microgravity/internal/rules"
	"github.com/CmfH009/microgravity/internal/skills"
	"github.com/CmfH009/microgravity/internal/tools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSession_SwitchLocalModelRewiresOpenAIAndOllama(t *testing.T) {
	var openAIModelHit string
	openAISrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/inference/v1/chat/completions" {
			var body struct {
				Model string `json:"model"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			openAIModelHit = body.Model
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(`data: {"choices":[{"index":0,"delta":{"content":"magnitude-ok"}}]}` + "\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer openAISrv.Close()

	var ollamaModelHit string
	ollamaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/chat" {
			var body struct {
				Model string `json:"model"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			ollamaModelHit = body.Model
			w.Header().Set("Content-Type", "application/x-ndjson")
			_, _ = w.Write([]byte(`{"message":{"role":"assistant","content":"ollama-ok"},"done":true}` + "\n"))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer ollamaSrv.Close()

	sess, err := NewSession(SessionConfig{
		RoutePolicy: router.RoutePolicy{
			RoutingMode:    router.ModeLocalOnly,
			ActiveModel:    "gemma4:e2b",
			LocalModel: "gemma4:e2b",
		},
		SessionName:    "switch-local-model-test",
		OllamaBaseURL:  ollamaSrv.URL,
		Cwd:            t.TempDir(),
		CoreMemory:     DefaultCoreMemory,
	})
	require.NoError(t, err)
	defer sess.Close()

	// 1. Switch from Ollama to Magnitude (OpenAI-compatible endpoint)
	magModelID := "hf:LiquidAI/LFM3-1.7B-GGUF/LFM3-1.7B-QAD-Q4_0.gguf"
	sess.SwitchLocalModel(router.DiscoveredModel{
		ID:       magModelID,
		Name:     "Liquid LFM3 1.7B",
		Provider: router.ProviderOpenAI,
		Backend:  "magnitude",
		BaseURL:  openAISrv.URL + "/inference/v1",
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	resp, err := sess.ExecuteTurn(ctx, "hi", nil, io.Discard)
	require.NoError(t, err)
	assert.Equal(t, "magnitude-ok", resp)
	assert.Equal(t, magModelID, openAIModelHit)
	assert.Equal(t, openAISrv.URL+"/inference/v1", sess.Config.OpenAIBaseURL)
	assert.Equal(t, magModelID, sess.Config.ActiveModel)

	// 2. Switch back to Ollama backend
	sess.SwitchLocalModel(router.DiscoveredModel{
		ID:       "qwen2.5-coder:7b",
		Name:     "qwen2.5-coder:7b",
		Provider: router.ProviderOllama,
		Backend:  "ollama",
		BaseURL:  ollamaSrv.URL,
	})

	resp2, err := sess.ExecuteTurn(ctx, "hello", nil, io.Discard)
	require.NoError(t, err)
	assert.Equal(t, "ollama-ok", resp2)
	assert.Equal(t, "qwen2.5-coder:7b", ollamaModelHit)
	assert.Empty(t, sess.Config.OpenAIBaseURL)
	assert.Equal(t, "qwen2.5-coder:7b", sess.Config.ActiveModel)
}

func TestLocalTurnPromptBudgeting_PreventsPrefillStall(t *testing.T) {
	var capturedPrompt string
	var capturedToolCount int

	fakeOpenAI := router.ProviderFunc(func(ctx context.Context, model, prompt string, images []string, toolList []mcp.Tool, out io.Writer) (*router.GenerateResult, error) {
		capturedPrompt = prompt
		capturedToolCount = len(toolList)
		return &router.GenerateResult{Text: "Tuesday"}, nil
	})

	noopHandler := func(ctx context.Context, args map[string]interface{}) (string, error) {
		return "ok", nil
	}
	reg := tools.NewRegistry()
	for i := 0; i < 40; i++ {
		name := fmt.Sprintf("extra_tool_%02d", i)
		reg.Register(mcp.Tool{
			Name:        name,
			Description: strings.Repeat("verbose tool description ", 8),
			InputSchema: mcp.Schema{Type: "object", Properties: map[string]interface{}{}},
		}, noopHandler)
	}
	reg.Register(mcp.Tool{
		Name:        "read_file",
		Description: "Read a file from disk",
		InputSchema: mcp.Schema{Type: "object", Properties: map[string]interface{}{}},
	}, noopHandler)
	reg.Register(mcp.Tool{
		Name:        "get_current_time",
		Description: "Get current system date and time",
		InputSchema: mcp.Schema{Type: "object", Properties: map[string]interface{}{}},
	}, noopHandler)

	manySkills := make([]*skills.Skill, 0, 40)
	for i := 0; i < 40; i++ {
		manySkills = append(manySkills, &skills.Skill{
			Name:        fmt.Sprintf("skill-%02d", i),
			Description: strings.Repeat("detailed skill instructions ", 10),
		})
	}

	sess, err := NewSession(SessionConfig{
		RoutePolicy: router.RoutePolicy{
			RoutingMode:      router.ModeLocalOnly,
			ExplicitProvider: router.ProviderOpenAI,
			OpenAIBaseURL:    "http://127.0.0.1:10100/inference/v1",
			OpenAIModel:      "gemma4:e2b",
			ActiveModel:      "gemma4:e2b",
		},
		SessionName:      "local-budget-test",
		Cwd:              t.TempDir(),
		CoreMemory:       DefaultCoreMemory,
		Registry:         reg,
		LoadedSkills:     manySkills,
		LoadedRules: &rules.Rules{
			GlobalContent:    strings.Repeat("global rule directive line\n", 400),
			WorkspaceContent: strings.Repeat("project rule directive line\n", 400),
		},
		Providers: router.Providers{OpenAI: fakeOpenAI},
	})
	require.NoError(t, err)
	defer sess.Close()

	resp, err := sess.ExecuteTurn(context.Background(), "What day is it?", nil, io.Discard)
	require.NoError(t, err)
	assert.Equal(t, "Tuesday", resp)
	assert.Less(t, len(capturedPrompt), 6000, "local system prompt must stay compact to prevent CPU prefill stall")
	assert.LessOrEqual(t, capturedToolCount, 12, "local turns must cap OpenAI/Ollama tool schemas to prevent prefill stall")
	assert.Contains(t, capturedPrompt, "Current System Date and Time:")
}
