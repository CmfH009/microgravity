package hooks

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestHooksExecutionHTTP(t *testing.T) {
	received := make(chan bool, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received <- true
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	mgr := NewManager()
	mgr.RegisterHook(Hook{
		Event: EventPreToolCall,
		URL:   server.URL,
	})

	err := mgr.Execute(context.Background(), Payload{
		Event:    EventPreToolCall,
		ToolName: "test_tool",
	})
	if err != nil {
		t.Fatalf("hook execution failed: %v", err)
	}

	select {
	case <-received:
		// success
	default:
		t.Errorf("expected HTTP hook to be called")
	}
}

func TestHooksLoadConfigFile(t *testing.T) {
	tempDir := t.TempDir()
	configPath := filepath.Join(tempDir, "hooks.json")
	content := `{
		"hooks": [
			{
				"event": "pre_turn",
				"command": "echo",
				"args": ["hello"]
			}
		]
	}`
	if err := os.WriteFile(configPath, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write test hooks config: %v", err)
	}

	mgr := NewManager()
	if err := mgr.LoadConfig(configPath); err != nil {
		t.Fatalf("failed to load hooks config: %v", err)
	}

	if len(mgr.hooks) != 1 {
		t.Fatalf("expected 1 hook loaded, got %d", len(mgr.hooks))
	}
	if mgr.hooks[0].Event != EventPreTurn {
		t.Errorf("expected event pre_turn, got %s", mgr.hooks[0].Event)
	}
}

func TestHooksMatcherAndJSONDecision(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"decision":"allow","additionalContext":"checked-by-hook"}`))
	}))
	defer server.Close()

	mgr := NewManager()
	mgr.RegisterHook(Hook{
		Name:    "write-guard",
		Event:   EventPreToolCall,
		Matcher: "write_*",
		URL:     server.URL,
	})

	// Non-matching tool should not trigger hook.
	res, err := mgr.ExecuteWithResult(context.Background(), Payload{
		Event:    EventPreToolCall,
		ToolName: "read_file",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if calls != 0 || res.AdditionalContext != "" {
		t.Fatalf("expected non-matching tool to skip hook, got calls=%d ctx=%q", calls, res.AdditionalContext)
	}

	// Matching tool should trigger hook and return additionalContext.
	res, err = mgr.ExecuteWithResult(context.Background(), Payload{
		Event:    EventPreToolCall,
		ToolName: "write_to_file",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if calls != 1 || res.AdditionalContext != "checked-by-hook" {
		t.Fatalf("expected 1 call and additionalContext, got calls=%d ctx=%q", calls, res.AdditionalContext)
	}
}

func TestHooksExitCode2AndJSONDeny(t *testing.T) {
	// 1. JSON deny via HTTP
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"decision":"deny","reason":"policy blocked"}`))
	}))
	defer server.Close()

	mgr := NewManager()
	mgr.RegisterHook(Hook{Name: "deny-http", Event: EventPreToolCall, URL: server.URL})
	err := mgr.Execute(context.Background(), Payload{Event: EventPreToolCall, ToolName: "run_command"})
	var denied *HookDeniedError
	if !errors.As(err, &denied) {
		t.Fatalf("expected HookDeniedError for JSON deny, got %v", err)
	}

	// 2. Exit code 2 hard denial via command
	mgrCmd := NewManager()
	if runtime.GOOS == "windows" {
		mgrCmd.RegisterHook(Hook{
			Name:    "exit2-cmd",
			Event:   EventPreToolCall,
			Command: "cmd",
			Args:    []string{"/c", "exit 2"},
		})
	} else {
		mgrCmd.RegisterHook(Hook{
			Name:    "exit2-cmd",
			Event:   EventPreToolCall,
			Command: "sh",
			Args:    []string{"-c", "exit 2"},
		})
	}
	err = mgrCmd.Execute(context.Background(), Payload{Event: EventPreToolCall, ToolName: "run_command"})
	if !errors.As(err, &denied) {
		t.Fatalf("expected HookDeniedError for exit code 2, got %v", err)
	}
}
