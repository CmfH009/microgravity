package ollama

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CmfH009/microgravity/internal/mcp"
)

func TestClient_Generate(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.Write([]byte(`{"message": {"role": "assistant", "content": "Hello "}, "done": false}` + "\n"))
		w.Write([]byte(`{"message": {"role": "assistant", "content": "from Gemma!"}, "done": true}` + "\n"))
	}))
	defer server.Close()

	client := NewClient(server.URL)
	var out bytes.Buffer
	response, err := client.Generate(context.Background(), "gemma2", "Hello", nil, &out)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	expected := "Hello from Gemma!"
	if response != expected {
		t.Errorf("expected %q, got %q", expected, response)
	}
	if out.String() != expected+"\n" {
		t.Errorf("expected out %q, got %q", expected+"\n", out.String())
	}
}

func TestClient_Pull(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client := NewClient(server.URL)
	err := client.Pull(context.Background(), "gemma2", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestMCPToOllamaTools(t *testing.T) {
	tools := []mcp.Tool{
		{
			Name:        "run_command",
			Description: "Run shell command",
			InputSchema: mcp.Schema{
				Type: "object",
				Properties: map[string]interface{}{
					"CommandLine": map[string]interface{}{"type": "string"},
				},
				Required: []string{"CommandLine"},
			},
		},
	}

	ollamaTools := MCPToOllamaTools(tools)
	if len(ollamaTools) != 1 {
		t.Fatalf("expected 1 OllamaTool, got %d", len(ollamaTools))
	}
	if ollamaTools[0].Type != "function" {
		t.Errorf("expected type function, got %s", ollamaTools[0].Type)
	}
	if ollamaTools[0].Function.Name != "run_command" {
		t.Errorf("expected name run_command, got %s", ollamaTools[0].Function.Name)
	}
}

func TestClient_GenerateWithTools_OllamaToolCall(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		chunk1 := `{"message": {"role": "assistant", "content": "Running command..."}, "done": false}` + "\n"
		chunk2 := `{"message": {"role": "assistant", "content": "", "tool_calls": [{"function": {"name": "run_command", "arguments": {"CommandLine": "dir"}}}]}, "done": true}` + "\n"
		w.Write([]byte(chunk1))
		w.Write([]byte(chunk2))
	}))
	defer server.Close()

	client := NewClient(server.URL)
	tools := []mcp.Tool{
		{
			Name:        "run_command",
			Description: "Run shell command",
			InputSchema: mcp.Schema{Type: "object"},
		},
	}

	var out bytes.Buffer
	res, err := client.GenerateWithTools(context.Background(), "gemma4:e2b", "list files", nil, tools, &out)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if res.Text != "Running command..." {
		t.Errorf("expected text 'Running command...', got %q", res.Text)
	}
	if len(res.ToolCalls) != 1 {
		t.Fatalf("expected 1 tool call, got %d", len(res.ToolCalls))
	}
	if res.ToolCalls[0].ToolCall != "run_command" {
		t.Errorf("expected tool_call 'run_command', got %q", res.ToolCalls[0].ToolCall)
	}
	if res.ToolCalls[0].Arguments["CommandLine"] != "dir" {
		t.Errorf("expected CommandLine 'dir', got %v", res.ToolCalls[0].Arguments["CommandLine"])
	}
}

func TestClient_GenerateWithTools_ThinkingFieldWrappedInThinkTags(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.Write([]byte(`{"message": {"role": "assistant", "thinking": "Inspecting prompt. "}, "done": false}` + "\n"))
		w.Write([]byte(`{"message": {"role": "assistant", "thinking": "Ready."}, "done": false}` + "\n"))
		w.Write([]byte(`{"message": {"role": "assistant", "content": "Clean answer."}, "done": true}` + "\n"))
	}))
	defer server.Close()

	client := NewClient(server.URL)
	var out bytes.Buffer
	res, err := client.GenerateWithTools(context.Background(), "gemma4:e2b", "hello", nil, nil, &out)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := "<think>Inspecting prompt. Ready.</think>\nClean answer."
	if res.Text != want {
		t.Fatalf("res.Text = %q, want %q", res.Text, want)
	}
	if out.String() != want+"\n" {
		t.Fatalf("streamed out = %q, want %q", out.String(), want+"\n")
	}
}

func TestOllama_ConsecutiveSameNameToolCallsNotMerged(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		// Two identical same-name calls without IDs -> must remain 2 distinct calls.
		w.Write([]byte(`{"message":{"role":"assistant","tool_calls":[{"function":{"name":"read_file","arguments":{"path":"a.go"}}}]},"done":false}` + "\n"))
		w.Write([]byte(`{"message":{"role":"assistant","tool_calls":[{"function":{"name":"read_file","arguments":{"path":"a.go"}}}]},"done":false}` + "\n"))
		// Two same-name calls with different IDs -> must remain distinct.
		w.Write([]byte(`{"message":{"role":"assistant","tool_calls":[{"id":"call_1","function":{"name":"list_dir","arguments":{}}}]},"done":false}` + "\n"))
		w.Write([]byte(`{"message":{"role":"assistant","tool_calls":[{"id":"call_2","function":{"name":"list_dir","arguments":{}}}]},"done":false}` + "\n"))
		// Fragmented call with matching ID -> must merge into 1 call.
		w.Write([]byte(`{"message":{"role":"assistant","tool_calls":[{"id":"call_3","function":{"name":"run_command","arguments":{"CommandLine":"go test"}}}]},"done":false}` + "\n"))
		w.Write([]byte(`{"message":{"role":"assistant","tool_calls":[{"id":"call_3","function":{"name":"run_command","arguments":{"Cwd":"."}}}]},"done":true}` + "\n"))
	}))
	defer server.Close()

	client := NewClient(server.URL)
	res, err := client.GenerateWithTools(context.Background(), "qwen2.5-coder:3b", "test", nil, nil, io.Discard)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(res.ToolCalls) != 5 {
		t.Fatalf("expected 5 tool calls, got %d: %+v", len(res.ToolCalls), res.ToolCalls)
	}
	if res.ToolCalls[4].ToolCall != "run_command" || res.ToolCalls[4].Arguments["CommandLine"] != "go test" || res.ToolCalls[4].Arguments["Cwd"] != "." {
		t.Fatalf("expected merged call_3 run_command, got %+v", res.ToolCalls[4])
	}
}

func TestOllama_ChatRequestExtendedFieldsAndEnsureOllamaAtQuiet(t *testing.T) {
	req := ChatRequest{
		Model:    "gemma4:e2b",
		Messages: []ChatMessage{{Role: "user", Content: "hi"}},
		Stream:   true,
		Format:   "json",
		Think:    "medium",
		Options: map[string]any{
			"num_ctx":     16384,
			"temperature": 0.2,
		},
	}
	b, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal ChatRequest: %v", err)
	}
	s := string(b)
	for _, want := range []string{`"format":"json"`, `"think":"medium"`, `"num_ctx":16384`, `"temperature":0.2`} {
		if !strings.Contains(s, want) {
			t.Fatalf("expected %s in %s", want, s)
		}
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	EnsureOllamaAt(srv.URL, true)
}

