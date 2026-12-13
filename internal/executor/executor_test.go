package executor

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/CmfH009/microgravity/internal/cmdparse"
	"github.com/CmfH009/microgravity/internal/events"
	"github.com/CmfH009/microgravity/internal/plan"
	"github.com/CmfH009/microgravity/internal/scheduler"
	"github.com/CmfH009/microgravity/internal/tools"
)

func TestExecuteToolNative(t *testing.T) {
	registry := tools.NewRegistry()
	eb := events.NewEventBus()
	sched := scheduler.New()
	defer sched.Stop()
	tools.RegisterBuiltins(registry, eb, sched, nil, nil)

	exec := New(registry, nil)

	ctx := context.Background()
	args := map[string]interface{}{"command": "echo hello"}

	startTime := time.Now()
	output, success, duration := exec.ExecuteTool(ctx, "run_terminal_command", args)

	if !success {
		t.Fatalf("Expected native tool execution to succeed, output: %s", output)
	}

	if !strings.Contains(output, "hello") {
		t.Errorf("Expected output to contain 'hello', got: %s", output)
	}

	if duration < 0 {
		t.Errorf("Expected non-negative duration")
	}
	_ = startTime
}

func TestExecuteToolUnknown(t *testing.T) {
	registry := tools.NewRegistry()
	exec := New(registry, nil)

	ctx := context.Background()
	output, success, _ := exec.ExecuteTool(ctx, "non_existent_tool", nil)

	if success {
		t.Errorf("Expected unknown tool execution to fail")
	}

	if !strings.Contains(output, "Unknown tool") {
		t.Errorf("Expected output to contain 'Unknown tool', got: %s", output)
	}
}

func TestExecuteTool_GetCurrentTime(t *testing.T) {
	registry := tools.NewRegistry()
	eb := events.NewEventBus()
	sched := scheduler.New()
	defer sched.Stop()
	tools.RegisterBuiltins(registry, eb, sched, nil, nil)

	exec := New(registry, nil)
	ctx := context.Background()

	output, success, _ := exec.ExecuteTool(ctx, "get_current_time", map[string]interface{}{})
	if !success {
		t.Fatalf("Expected get_current_time execution to succeed, output: %s", output)
	}

	if !strings.Contains(output, "Current Date & Time") {
		t.Errorf("Expected output to contain 'Current Date & Time', got: %s", output)
	}
}

func TestHandleToolCall_Success(t *testing.T) {
	registry := tools.NewRegistry()
	eb := events.NewEventBus()
	sched := scheduler.New()
	defer sched.Stop()
	tools.RegisterBuiltins(registry, eb, sched, nil, nil)

	exec := New(registry, nil)
	ctx := context.Background()

	out, ok := exec.HandleToolCall(ctx, "get_current_time", map[string]interface{}{}, ".", nil)
	if !ok {
		t.Fatalf("Expected HandleToolCall to succeed")
	}
	if !strings.Contains(out, "Current Date & Time") {
		t.Errorf("Expected output to contain 'Current Date & Time', got: %s", out)
	}
}

func TestExecuteToolCalls_WithActivePlan(t *testing.T) {
	registry := tools.NewRegistry()
	eb := events.NewEventBus()
	sched := scheduler.New()
	defer sched.Stop()
	tools.RegisterBuiltins(registry, eb, sched, nil, nil)

	exec := New(registry, nil)
	ctx := context.Background()

	p := plan.NewPlan("Test Plan")
	p.AddTask("Step 1: Check time")
	p.AddTask("Step 2: Run invalid tool")

	calls := []cmdparse.ToolCall{
		{ToolCall: "get_current_time", Arguments: map[string]interface{}{}},
		{ToolCall: "non_existent_tool", Arguments: map[string]interface{}{}},
	}

	_, allSuccess := exec.ExecuteToolCalls(ctx, calls, ".", p)
	if allSuccess {
		t.Errorf("Expected allSuccess to be false due to non_existent_tool")
	}

	tasks := p.GetTasks()
	if len(tasks) != 2 {
		t.Fatalf("Expected 2 tasks, got %d", len(tasks))
	}

	if tasks[0].Status != plan.StatusCompleted {
		t.Errorf("Expected task 0 to be StatusCompleted, got %v", tasks[0].Status)
	}

	if tasks[1].Status != plan.StatusFailed {
		t.Errorf("Expected task 1 to be StatusFailed, got %v", tasks[1].Status)
	}
}

func TestExecutor_SuppressStdoutAndEmitToolEvent(t *testing.T) {
	registry := tools.NewRegistry()
	eb := events.NewEventBus()
	sched := scheduler.New()
	defer sched.Stop()
	tools.RegisterBuiltins(registry, eb, sched, nil, nil)

	exec := New(registry, nil)
	exec.SetSuppressStdout(true)

	var received []ToolExecutionResult
	exec.SetOnToolEvent(func(res ToolExecutionResult) {
		received = append(received, res)
	})

	calls := []cmdparse.ToolCall{
		{ToolCall: "get_current_time", Arguments: map[string]interface{}{}},
	}
	out, allSuccess := exec.ExecuteToolCalls(context.Background(), calls, ".", nil)
	if !allSuccess {
		t.Fatalf("expected success, got output: %s", out)
	}
	if len(received) != 1 {
		t.Fatalf("expected 1 live tool event, got %d", len(received))
	}
	if received[0].ToolName != "get_current_time" || !received[0].Success {
		t.Fatalf("unexpected tool event: %+v", received[0])
	}
	if !strings.Contains(received[0].Output, "Current Date & Time") {
		t.Fatalf("expected tool output in event, got %q", received[0].Output)
	}
}

func TestExecuteToolCallsParallel_MixedSuccess(t *testing.T) {
	registry := tools.NewRegistry()
	eb := events.NewEventBus()
	sched := scheduler.New()
	defer sched.Stop()
	tools.RegisterBuiltins(registry, eb, sched, nil, nil)

	exec := New(registry, nil)
	exec.SetSuppressStdout(true)
	exec.SetMaxParallel(4)

	calls := []cmdparse.ToolCall{
		{ToolCall: "get_current_time", Arguments: map[string]interface{}{}},
		{ToolCall: "non_existent_tool", Arguments: map[string]interface{}{}},
		{ToolCall: "get_current_time", Arguments: map[string]interface{}{}},
	}

	out, allSuccess := exec.ExecuteToolCalls(context.Background(), calls, ".", nil)
	if allSuccess {
		t.Fatalf("expected allSuccess=false when one parallel call fails")
	}
	if !strings.Contains(out, "[Tool Call 1/3: get_current_time]") || !strings.Contains(out, "[Tool Call 2/3: non_existent_tool]") {
		t.Fatalf("expected ordered tool call outputs, got: %s", out)
	}
}

func TestExecutor_ReadOnlyPlanModeBlocksMutatingTools(t *testing.T) {
	registry := tools.NewRegistry()
	eb := events.NewEventBus()
	sched := scheduler.New()
	defer sched.Stop()
	tools.RegisterBuiltins(registry, eb, sched, nil, nil)

	exec := New(registry, nil)
	exec.SetSuppressStdout(true)
	exec.SetReadOnly(true)

	for _, toolName := range []string{"write_to_file", "write_file", "replace_file_content", "run_command"} {
		out, ok, _ := exec.ExecuteTool(context.Background(), toolName, map[string]interface{}{})
		if ok {
			t.Fatalf("expected %s to be blocked in read-only mode", toolName)
		}
		if !strings.Contains(out, "read-only plan mode") {
			t.Fatalf("expected read-only error for %s, got %q", toolName, out)
		}
	}

	out, ok, _ := exec.ExecuteTool(context.Background(), "get_current_time", map[string]interface{}{})
	if !ok || !strings.Contains(out, "Current Date & Time") {
		t.Fatalf("expected read-only tool get_current_time to succeed, got ok=%v out=%q", ok, out)
	}
}

func TestExecutor_DiffApprovalHook(t *testing.T) {
	registry := tools.NewRegistry()
	eb := events.NewEventBus()
	sched := scheduler.New()
	defer sched.Stop()
	tools.RegisterBuiltins(registry, eb, sched, nil, nil)

	exec := New(registry, nil)
	exec.SetSuppressStdout(true)
	exec.SetAutoApprove(false)

	var seenTool, seenPath, seenNew string
	allow := false
	always := false
	exec.SetApprovalFunc(func(toolName, filePath, oldContent, newContent string) (bool, bool, error) {
		seenTool = toolName
		seenPath = filePath
		seenNew = newContent
		return allow, always, nil
	})

	target := t.TempDir() + "/demo.txt"
	args := map[string]interface{}{"TargetFile": target, "CodeContent": "hello", "Overwrite": true}

	// 1. Denied
	out, ok, _ := exec.ExecuteTool(context.Background(), "write_to_file", args)
	if ok || !strings.Contains(out, "cancelled by user") {
		t.Fatalf("expected cancellation when approval returns false, got ok=%v out=%q", ok, out)
	}
	if seenTool != "write_to_file" || seenPath != target || seenNew != "hello" {
		t.Fatalf("unexpected approval args: tool=%q path=%q new=%q", seenTool, seenPath, seenNew)
	}

	// 2. Approved with alwaysAllow=true flips AutoApprove to true
	allow = true
	always = true
	_, ok, _ = exec.ExecuteTool(context.Background(), "write_to_file", args)
	if !ok {
		t.Fatalf("expected write_to_file to succeed when approved")
	}
	if !exec.AutoApprove() {
		t.Fatalf("expected AutoApprove() to become true after alwaysAllow")
	}
}


