package cmd

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/CmfH009/microgravity/internal/router"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBenchCommand_RegisteredAndSelectTargets(t *testing.T) {
	sub, _, err := rootCmd.Find([]string{"bench"})
	require.NoError(t, err)
	assert.Equal(t, "bench", sub.Name())

	disc := router.LocalDiscovery{
		Models: []router.DiscoveredModel{
			{ID: "gemma4:e2b", Name: "gemma4:e2b", Provider: router.ProviderOllama, Backend: "ollama", BaseURL: "http://127.0.0.1:11434"},
			{ID: "hf:LiquidAI/LFM3-1.7B-GGUF/LFM3-1.7B-QAD-Q4_0.gguf", Name: "Liquid LFM3 1.7B", Provider: router.ProviderOpenAI, Backend: "magnitude", BaseURL: "http://127.0.0.1:10100/inference/v1"},
			{ID: "hf:ISTA-DASLab/Qwen4-35B-A3B-GSQ-RCO-GGUF/Qwen4-35B-A3B-GSQ-RCO-IQ2_S-00001-of-00002.gguf", Name: "Qwen4 35B-A3B", Provider: router.ProviderOpenAI, Backend: "magnitude", BaseURL: "http://127.0.0.1:10100/inference/v1"},
		},
	}

	// Default selects active model
	active := SelectBenchmarkTargets(disc, "hf:LiquidAI/LFM3-1.7B-GGUF/LFM3-1.7B-QAD-Q4_0.gguf", "", nil, false, 1)
	require.Len(t, active, 1)
	assert.Equal(t, "Liquid LFM3 1.7B", active[0].Name)

	// Substring filter selects matching models
	filtered := SelectBenchmarkTargets(disc, "", "", []string{"qwen4"}, false, 5)
	require.Len(t, filtered, 1)
	assert.Contains(t, filtered[0].Name, "Qwen4")

	// Backend filter + --all selects only Magnitude models
	magOnly := SelectBenchmarkTargets(disc, "", "magnitude", nil, true, 10)
	require.Len(t, magOnly, 2)
	for _, dm := range magOnly {
		assert.Equal(t, "magnitude", dm.Backend)
	}
}

func TestRunModelBenchmark_OpenAIAndOllamaAndRenderTable(t *testing.T) {
	// Mock OpenAI/Magnitude SSE server
	magSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		chunks := []string{
			`data: {"choices":[{"delta":{"reasoning_content":"Think fast."}}]}`,
			`data: {"choices":[{"delta":{"content":"A B-tree index keeps sorted keys in balanced pages "}}]}`,
			`data: {"choices":[{"delta":{"content":"so SQL lookups run in logarithmic time."}}]}`,
			`data: [DONE]`,
		}
		for _, c := range chunks {
			_, _ = w.Write([]byte(c + "\n\n"))
			if flusher != nil {
				flusher.Flush()
			}
			time.Sleep(10 * time.Millisecond)
		}
	}))
	defer magSrv.Close()

	// Mock Ollama NDJSON server
	ollamaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = w.Write([]byte(`{"message":{"role":"assistant","content":"Balanced tree pages speed up lookups."},"done":true}` + "\n"))
	}))
	defer ollamaSrv.Close()

	rMag := RunModelBenchmark(context.Background(), router.DiscoveredModel{
		ID:       "hf:LiquidAI/LFM3-1.7B-GGUF/LFM3-1.7B-QAD-Q4_0.gguf",
		Name:     "Liquid LFM3 1.7B",
		Provider: router.ProviderOpenAI,
		Backend:  "magnitude",
		BaseURL:  magSrv.URL + "/inference/v1",
	}, "Explain B-trees")

	assert.Empty(t, rMag.Error)
	assert.Greater(t, rMag.OutputTokens, 5)
	assert.Greater(t, rMag.TokPerSec, 0.0)
	assert.GreaterOrEqual(t, rMag.TotalDuration, rMag.TTFT)

	rOll := RunModelBenchmark(context.Background(), router.DiscoveredModel{
		ID:       "gemma4:e2b",
		Name:     "gemma4:e2b",
		Provider: router.ProviderOllama,
		Backend:  "ollama",
		BaseURL:  ollamaSrv.URL,
	}, "Explain B-trees")

	assert.Empty(t, rOll.Error)
	assert.Greater(t, rOll.OutputTokens, 3)

	table := RenderBenchTable([]BenchResult{rMag, rOll})
	assertTUINoEmoji(t, "bench-table", table)
	assert.Contains(t, table, "LOCAL MODEL BENCHMARK")
	assert.Contains(t, table, "Liquid LFM3 1.7B")
	assert.Contains(t, table, "gemma4:e2b")
	assert.Contains(t, table, "magnitude")
	assert.Contains(t, table, "ollama")
	assert.Contains(t, strings.ToLower(table), "tok/s")
}
