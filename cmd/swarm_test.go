package cmd

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSwarmCmd(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-test","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()

	t.Setenv("MG_OPENAI_BASE_URL", srv.URL)
	t.Setenv("MG_ROUTING_MODE", "local-only")
	t.Setenv("MG_NO_AUTOSTART_MAGNITUDE", "1")

	buf := new(bytes.Buffer)
	swarmCmd.SetOut(buf)
	swarmCmd.SetErr(buf)

	args := []string{"Task 1: Verify code quality", "Task 2: Audit dependencies"}
	if err := swarmCmd.RunE(swarmCmd, args); err != nil {
		t.Fatalf("swarmCmd execute failed: %v", err)
	}

	out := buf.String()
	if out == "" {
		t.Errorf("Expected non-empty output from swarmCmd")
	}
}
