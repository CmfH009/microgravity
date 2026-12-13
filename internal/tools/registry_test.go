package tools

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/CmfH009/microgravity/internal/cache"
	"github.com/CmfH009/microgravity/internal/mcp"
)

func TestRegistry(t *testing.T) {
	registry := NewRegistry()

	mockHandler := func(ctx context.Context, args map[string]interface{}) (string, error) {
		if val, ok := args["fail"]; ok && val == true {
			return "", fmt.Errorf("mock error")
		}
		return "mock result", nil
	}

	mockTool := mcp.Tool{Name: "mock_tool"}

	// Test Register
	err := registry.Register(mockTool, mockHandler)
	if err != nil {
		t.Fatalf("failed to register tool: %v", err)
	}

	// Test IsNative
	if !registry.IsNative("mock_tool") {
		t.Errorf("mock_tool should be native")
	}
	if registry.IsNative("unknown_tool") {
		t.Errorf("unknown_tool should not be native")
	}

	// Test duplicate Register (should silently skip)
	err = registry.Register(mockTool, mockHandler)
	if err != nil {
		t.Errorf("expected nil when re-registering tool, got error: %v", err)
	}

	// Test GetNativeTools
	tools := registry.GetNativeTools()
	if len(tools) != 1 {
		t.Errorf("expected 1 tool, got %d", len(tools))
	} else if tools[0].Name != "mock_tool" {
		t.Errorf("expected tool name mock_tool, got %s", tools[0].Name)
	}

	// Ensure GetNativeTools returns a copy
	tools[0].Name = "mutated"
	tools2 := registry.GetNativeTools()
	if tools2[0].Name == "mutated" {
		t.Errorf("GetNativeTools should return a copy to prevent mutation")
	}

	// Test Execute success
	res, err := registry.Execute(context.Background(), "mock_tool", map[string]interface{}{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res != "mock result" {
		t.Errorf("expected 'mock result', got %q", res)
	}

	// Test Execute returning error
	_, err = registry.Execute(context.Background(), "mock_tool", map[string]interface{}{"fail": true})
	if err == nil {
		t.Errorf("expected error from handler, got nil")
	}

	// Test Execute non-existent tool
	_, err = registry.Execute(context.Background(), "unknown_tool", map[string]interface{}{})
	if err == nil {
		t.Errorf("expected error executing unknown tool, got nil")
	}
}

func TestRegistryCacheAllowlistAndWriteInvalidation(t *testing.T) {
	reg := NewRegistry()
	reg.SetCache(cache.NewTTLCache(time.Minute))
	ctx := context.Background()

	readCalls := 0
	fileContent := "v1"
	_ = reg.Register(mcp.Tool{Name: "view_file"}, func(ctx context.Context, args map[string]interface{}) (string, error) {
		readCalls++
		return fileContent, nil
	})

	_ = reg.Register(mcp.Tool{Name: "write_file"}, func(ctx context.Context, args map[string]interface{}) (string, error) {
		fileContent = "v2"
		return "ok", nil
	})

	customCalls := 0
	_ = reg.Register(mcp.Tool{Name: "custom_mutator"}, func(ctx context.Context, args map[string]interface{}) (string, error) {
		customCalls++
		return fmt.Sprintf("call-%d", customCalls), nil
	})

	// 1. Allowlisted read tool should cache.
	r1, err := reg.Execute(ctx, "view_file", map[string]interface{}{"AbsolutePath": "a.txt"})
	if err != nil || r1 != "v1" {
		t.Fatalf("unexpected view_file result: %q, %v", r1, err)
	}
	r2, err := reg.Execute(ctx, "view_file", map[string]interface{}{"AbsolutePath": "a.txt"})
	if err != nil || r2 != "v1" {
		t.Fatalf("unexpected cached view_file result: %q, %v", r2, err)
	}
	if readCalls != 1 {
		t.Errorf("expected 1 read call due to cache, got %d", readCalls)
	}

	// 2. Write tool must invalidate file-read cache.
	if _, err := reg.Execute(ctx, "write_file", map[string]interface{}{"path": "a.txt", "content": "v2"}); err != nil {
		t.Fatalf("write_file failed: %v", err)
	}
	r3, err := reg.Execute(ctx, "view_file", map[string]interface{}{"AbsolutePath": "a.txt"})
	if err != nil || r3 != "v2" {
		t.Fatalf("expected invalidated view_file to return v2, got %q, %v", r3, err)
	}
	if readCalls != 2 {
		t.Errorf("expected 2 read calls after invalidation, got %d", readCalls)
	}

	// 3. Non-allowlisted tool must NOT be cached.
	c1, _ := reg.Execute(ctx, "custom_mutator", nil)
	c2, _ := reg.Execute(ctx, "custom_mutator", nil)
	if c1 == c2 || customCalls != 2 {
		t.Errorf("expected non-allowlisted tool not to be cached: c1=%q c2=%q calls=%d", c1, c2, customCalls)
	}
}
