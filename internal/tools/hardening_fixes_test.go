package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CmfH009/microgravity/internal/mcp"
	"github.com/CmfH009/microgravity/internal/policy"
	"github.com/CmfH009/microgravity/internal/tasks"
)

func TestWriteFileEnforcesSecretScan(t *testing.T) {
	dir := t.TempDir()
	pol := policy.New([]string{dir}, false, false)
	reg := NewRegistry()
	registerLegacyTools(reg, pol, nil)

	target := filepath.Join(dir, "secret.env")
	_, err := reg.Execute(context.Background(), "write_file", map[string]interface{}{
		"path":    target,
		"content": "OPENAI_API_KEY=sk-proj-1234567890abcdef1234567890abcdef1234567890abcdef",
	})
	if err == nil {
		t.Fatalf("expected write_file to block secret content")
	}
}

func TestCallMCPToolReturnsRealErrors(t *testing.T) {
	reg := NewRegistry()
	RegisterMCPResourceTools(reg, map[string]*mcp.Client{})

	_, err := reg.Execute(context.Background(), "call_mcp_tool", map[string]interface{}{
		"ServerName": "nonexistent",
		"ToolName":   "some_tool",
		"Arguments":  map[string]interface{}{},
	})
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected real error for missing MCP server, got %v", err)
	}
}

func TestRunCommandChecksWorkingDirectory(t *testing.T) {
	allowed := t.TempDir()
	outside := t.TempDir()
	pol := policy.New([]string{allowed}, false, false)
	reg := NewRegistry()
	mgr := tasks.NewManager(allowed, nil, nil)
	RegisterCmdTools(reg, pol, mgr)

	_, err := reg.Execute(context.Background(), "run_command", map[string]interface{}{
		"CommandLine":       "echo hi",
		"Cwd":               outside,
		"WaitMsBeforeAsync": float64(1000),
	})
	if err == nil {
		t.Fatalf("expected run_command to reject Cwd outside policy")
	}
}

func TestGrepSearchMatchPerLineAndIncludes(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "a.go"), []byte("needle 1\nneedle 2\n"), 0644)
	_ = os.WriteFile(filepath.Join(dir, "b.txt"), []byte("needle 3\n"), 0644)

	pol := policy.New([]string{dir}, false, false)
	reg := NewRegistry()
	RegisterFSTools(reg, pol)

	out, err := reg.Execute(context.Background(), "grep_search", map[string]interface{}{
		"SearchPath":   dir,
		"Query":        "needle",
		"MatchPerLine": false,
		"Includes":     []interface{}{"*.go"},
	})
	if err != nil {
		t.Fatalf("grep_search failed: %v", err)
	}
	var results []struct {
		Filename string `json:"Filename"`
	}
	if err := json.Unmarshal([]byte(out), &results); err != nil {
		t.Fatalf("unmarshal grep_search output: %v (raw: %s)", err, out)
	}
	if len(results) != 1 || !strings.HasSuffix(results[0].Filename, "a.go") {
		t.Fatalf("expected 1 match in a.go with MatchPerLine=false & Includes=*.go, got %+v", results)
	}
}

func TestFindByNameParameters(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	ignored := filepath.Join(dir, "ignored")
	_ = os.MkdirAll(filepath.Join(sub, "deep"), 0755)
	_ = os.MkdirAll(ignored, 0755)

	_ = os.WriteFile(filepath.Join(dir, "top.go"), []byte("package main"), 0644)
	_ = os.WriteFile(filepath.Join(dir, "top.md"), []byte("# doc"), 0644)
	_ = os.WriteFile(filepath.Join(sub, "nested.go"), []byte("package sub"), 0644)
	_ = os.WriteFile(filepath.Join(sub, "deep", "too_deep.go"), []byte("package deep"), 0644)
	_ = os.WriteFile(filepath.Join(ignored, "skip.go"), []byte("package ignored"), 0644)

	pol := policy.New([]string{dir}, false, false)
	reg := NewRegistry()
	RegisterFSTools(reg, pol)

	out, err := reg.Execute(context.Background(), "find_by_name", map[string]interface{}{
		"SearchDirectory": dir,
		"Pattern":         "*",
		"Extensions":      []interface{}{"go"},
		"Excludes":        []interface{}{"ignored"},
		"MaxDepth":        float64(2),
		"Type":            "file",
	})
	if err != nil {
		t.Fatalf("find_by_name failed: %v", err)
	}
	if !strings.Contains(out, "top.go") || !strings.Contains(out, "nested.go") {
		t.Errorf("expected top.go and nested.go in output, got:\n%s", out)
	}
	if strings.Contains(out, "top.md") || strings.Contains(out, "too_deep.go") || strings.Contains(out, "skip.go") {
		t.Errorf("unexpected filtered file in output:\n%s", out)
	}
}

func TestAskUserPluggableHandler(t *testing.T) {
	reg := NewRegistry()
	RegisterAskUserTool(reg)
	defer SetAskUserFunc(nil)

	SetAskUserFunc(func(ctx context.Context, req AskUserRequest) (string, error) {
		if req.Question != "Pick one?" || len(req.Options) != 2 {
			t.Fatalf("unexpected AskUserRequest: %+v", req)
		}
		return req.Options[1], nil
	})

	out, err := reg.Execute(context.Background(), "ask_user", map[string]interface{}{
		"question": "Pick one?",
		"options":  []interface{}{"Alpha", "Beta"},
	})
	if err != nil {
		t.Fatalf("ask_user failed: %v", err)
	}
	if !strings.Contains(out, "Beta") {
		t.Errorf("expected Beta in ask_user output, got %s", out)
	}
}
