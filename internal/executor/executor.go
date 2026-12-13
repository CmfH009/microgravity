package executor

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/CmfH009/microgravity/internal/cmdparse"
	"github.com/CmfH009/microgravity/internal/hooks"
	"github.com/CmfH009/microgravity/internal/mcp"
	"github.com/CmfH009/microgravity/internal/plan"
	"github.com/CmfH009/microgravity/internal/policy"
	"github.com/CmfH009/microgravity/internal/tools"
	"github.com/CmfH009/microgravity/internal/ui"
)

type ToolExecutionResult struct {
	ToolName  string
	Arguments map[string]interface{}
	Output    string
	Success   bool
	Duration  time.Duration
}

type ApprovalFunc func(toolName, filePath, oldContent, newContent string) (approved bool, alwaysAllow bool, err error)

type Executor struct {
	mu             sync.RWMutex
	Registry       *tools.Registry
	MCPRouter      map[string]*mcp.Client
	maxParallel    int
	suppressStdout bool
	onToolEvent    func(ToolExecutionResult)
	policy         *policy.Policy
	readOnly       bool
	autoApprove    bool
	approvalFn     ApprovalFunc
	hooksMgr       *hooks.Manager
}

func New(registry *tools.Registry, mcpRouter map[string]*mcp.Client) *Executor {
	if mcpRouter == nil {
		mcpRouter = make(map[string]*mcp.Client)
	}
	return &Executor{
		Registry:    registry,
		MCPRouter:   mcpRouter,
		maxParallel: maxParallelFromEnv(),
	}
}

// SetSuppressStdout disables direct fmt.Println tool-card writes to os.Stdout
// (required when running inside an alternate-screen Bubble Tea TUI).
func (e *Executor) SetSuppressStdout(suppress bool) {
	if e == nil {
		return
	}
	e.mu.Lock()
	e.suppressStdout = suppress
	e.mu.Unlock()
}

// SetOnToolEvent registers a callback invoked synchronously whenever a tool
// finishes executing so interactive UIs can render live tool cards.
func (e *Executor) SetOnToolEvent(fn func(ToolExecutionResult)) {
	if e == nil {
		return
	}
	e.mu.Lock()
	e.onToolEvent = fn
	e.mu.Unlock()
}

// SetPolicy attaches an execution policy to the executor.
func (e *Executor) SetPolicy(p *policy.Policy) {
	if e == nil {
		return
	}
	e.mu.Lock()
	e.policy = p
	e.mu.Unlock()
}

// SetReadOnly enables or disables read-only plan mode enforcement on the executor.
func (e *Executor) SetReadOnly(ro bool) {
	if e == nil {
		return
	}
	e.mu.Lock()
	e.readOnly = ro
	e.mu.Unlock()
}

// IsReadOnly reports whether read-only plan mode is active on the executor or its policy.
func (e *Executor) IsReadOnly() bool {
	if e == nil {
		return false
	}
	e.mu.RLock()
	ro := e.readOnly
	pol := e.policy
	e.mu.RUnlock()
	return ro || (pol != nil && pol.IsReadOnly())
}

// SetAutoApprove controls whether file-mutating tools skip interactive diff approval.
func (e *Executor) SetAutoApprove(auto bool) {
	if e == nil {
		return
	}
	e.mu.Lock()
	e.autoApprove = auto
	e.mu.Unlock()
}

// AutoApprove reports whether file-mutating tools are auto-approved.
func (e *Executor) AutoApprove() bool {
	if e == nil {
		return false
	}
	e.mu.RLock()
	auto := e.autoApprove
	e.mu.RUnlock()
	return auto
}

// SetApprovalFunc registers a callback invoked before file-mutating tools execute when AutoApprove is false.
func (e *Executor) SetApprovalFunc(fn func(toolName, filePath, oldContent, newContent string) (approved bool, alwaysAllow bool, err error)) {
	if e == nil {
		return
	}
	e.mu.Lock()
	e.approvalFn = fn
	e.mu.Unlock()
}

// SetHooksManager attaches a lifecycle hooks manager to the executor.
func (e *Executor) SetHooksManager(m *hooks.Manager) {
	if e == nil {
		return
	}
	e.mu.Lock()
	e.hooksMgr = m
	e.mu.Unlock()
}

func (e *Executor) emitToolResult(toolName string, args map[string]interface{}, duration time.Duration, success bool, output string) {
	e.mu.RLock()
	suppress := e.suppressStdout
	cb := e.onToolEvent
	e.mu.RUnlock()

	if cb != nil {
		cb(ToolExecutionResult{
			ToolName:  toolName,
			Arguments: args,
			Output:    output,
			Success:   success,
			Duration:  duration,
		})
	}
	if !suppress {
		toolCard := ui.RenderToolCallCard(toolName, args, duration, success, output)
		fmt.Println()
		fmt.Println(toolCard)
	}
}

// maxParallelFromEnv reads MG_MAX_PARALLEL_TOOLS (default 1 = sequential).
func maxParallelFromEnv() int {
	if v := os.Getenv("MG_MAX_PARALLEL_TOOLS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return 1
}

// SetMaxParallel sets the maximum number of concurrent tool executions.
func (e *Executor) SetMaxParallel(n int) {
	if n < 1 {
		n = 1
	}
	e.maxParallel = n
}

// MaxParallel returns the current concurrency limit.
func (e *Executor) MaxParallel() int {
	return e.maxParallel
}

// isMutatingTool returns true for tools that modify files, execute commands, or alter persistent state.
func isMutatingTool(toolName string) bool {
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "write_to_file", "write_file", "replace_file_content", "edit_file", "multi_replace_file_content",
		"run_command", "run_terminal_command", "manage_task",
		"browser_interact", "browser_execute_plan", "generate_image",
		"letta_memory_core", "letta_memory_episodic", "letta_memory_archival":
		return true
	default:
		return false
	}
}

func isFileMutatingTool(toolName string) bool {
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "write_to_file", "write_file", "replace_file_content", "edit_file", "multi_replace_file_content":
		return true
	default:
		return false
	}
}

func extractFileDiffPreview(toolName string, args map[string]interface{}) (filePath, oldContent, newContent string) {
	for _, k := range []string{"TargetFile", "path", "file", "file_path", "filePath", "target_file", "filename"} {
		if v, ok := args[k].(string); ok && v != "" {
			filePath = v
			break
		}
	}
	if filePath != "" {
		if data, err := os.ReadFile(filePath); err == nil {
			oldContent = string(data)
		}
	}
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "write_to_file", "write_file":
		for _, k := range []string{"CodeContent", "content", "code"} {
			if v, ok := args[k].(string); ok {
				newContent = v
				break
			}
		}
	case "replace_file_content", "edit_file":
		target, _ := args["TargetContent"].(string)
		repl, _ := args["ReplacementContent"].(string)
		if target == "" {
			target, _ = args["old_content"].(string)
		}
		if repl == "" {
			repl, _ = args["new_content"].(string)
		}
		if oldContent != "" && target != "" && strings.Contains(oldContent, target) {
			newContent = strings.Replace(oldContent, target, repl, 1)
		} else {
			if oldContent == "" {
				oldContent = target
			}
			newContent = repl
		}
	}
	return filePath, oldContent, newContent
}

// ExecuteTool executes a native or MCP tool, measures duration, and returns the raw output.
func (e *Executor) ExecuteTool(ctx context.Context, toolName string, args map[string]interface{}) (output string, success bool, duration time.Duration) {
	startTime := time.Now()
	success = true

	if e.IsReadOnly() && isMutatingTool(toolName) {
		return fmt.Sprintf("Error: tool %q is blocked in read-only plan mode.", toolName), false, time.Since(startTime)
	}

	e.mu.RLock()
	hooksMgr := e.hooksMgr
	approvalFn := e.approvalFn
	autoApprove := e.autoApprove
	e.mu.RUnlock()

	if hooksMgr != nil {
		if _, err := hooksMgr.ExecuteWithResult(ctx, hooks.Payload{
			Event:    hooks.EventPreToolCall,
			ToolName: toolName,
			ToolArgs: args,
		}); err != nil {
			return fmt.Sprintf("Blocked by pre_tool_call hook: %v", err), false, time.Since(startTime)
		}
	}

	if approvalFn != nil && !autoApprove && isFileMutatingTool(toolName) {
		filePath, oldContent, newContent := extractFileDiffPreview(toolName, args)
		approved, alwaysAllow, err := approvalFn(toolName, filePath, oldContent, newContent)
		if err != nil {
			return fmt.Sprintf("Error during diff approval for %s: %v", toolName, err), false, time.Since(startTime)
		}
		if !approved {
			return fmt.Sprintf("Tool %s cancelled by user.", toolName), false, time.Since(startTime)
		}
		if alwaysAllow {
			e.SetAutoApprove(true)
		}
	}

	if e.Registry.IsNative(toolName) {
		out, err := e.Registry.Execute(ctx, toolName, args)
		if err != nil {
			output = fmt.Sprintf("Error calling native tool: %v", err)
			success = false
		} else {
			output = out
		}
	} else if client, ok := e.MCPRouter[toolName]; ok {
		content, err := client.CallTool(toolName, args)
		if err != nil {
			output = fmt.Sprintf("Error calling MCP tool: %v", err)
			success = false
		} else {
			for _, c := range content {
				output += c.Text + "\n"
			}
		}
	} else {
		output = fmt.Sprintf("Error: Unknown tool %s and no native/MCP provider found.", toolName)
		success = false
	}

	if hooksMgr != nil {
		errStr := ""
		if !success {
			errStr = output
		}
		if res, err := hooksMgr.ExecuteWithResult(ctx, hooks.Payload{
			Event:    hooks.EventPostToolCall,
			ToolName: toolName,
			ToolArgs: args,
			Result:   output,
			Error:    errStr,
		}); err == nil && res.AdditionalContext != "" {
			if output != "" && !strings.HasSuffix(output, "\n") {
				output += "\n"
			}
			output += "[Hook Context]: " + res.AdditionalContext
		}
	}

	duration = time.Since(startTime)
	return output, success, duration
}

// HandleToolCall executes a single tool, renders TUI cards, runs doubt-driven verifiers, and updates active plans.
func (e *Executor) HandleToolCall(ctx context.Context, toolName string, args map[string]interface{}, cwd string, activePlan *plan.Plan) (toolOutput string, success bool) {
	output, success, duration := e.ExecuteTool(ctx, toolName, args)

	e.emitToolResult(toolName, args, duration, success, output)

	return output, success
}

// ExecuteToolCalls executes a batch of tool calls. When maxParallel > 1,
// independent calls run concurrently; results are aggregated in call order.
func (e *Executor) ExecuteToolCalls(ctx context.Context, calls []cmdparse.ToolCall, cwd string, activePlan *plan.Plan) (combinedOutput string, allSuccess bool) {
	if len(calls) == 0 {
		return "", true
	}

	if e.maxParallel <= 1 || len(calls) == 1 {
		return e.executeToolCallsSequential(ctx, calls, cwd, activePlan)
	}
	return e.executeToolCallsParallel(ctx, calls, cwd, activePlan)
}

type toolResult struct {
	index   int
	tool    string
	output  string
	success bool
}

// executeToolCallsSequential runs calls one at a time (original behavior).
func (e *Executor) executeToolCallsSequential(ctx context.Context, calls []cmdparse.ToolCall, cwd string, activePlan *plan.Plan) (combinedOutput string, allSuccess bool) {
	allSuccess = true
	var sb strings.Builder

	for i, call := range calls {
		if activePlan != nil {
			activePlan.MarkNextPending(plan.StatusInProgress)
		}

		output, success, duration := e.ExecuteTool(ctx, call.ToolCall, call.Arguments)
		if !success {
			allSuccess = false
		}

		e.emitToolResult(call.ToolCall, call.Arguments, duration, success, output)

		if len(calls) > 1 {
			sb.WriteString(fmt.Sprintf("── [Tool Call %d/%d: %s] ──\n%s\n\n", i+1, len(calls), call.ToolCall, strings.TrimSpace(output)))
		} else {
			sb.WriteString(strings.TrimSpace(output))
		}

		if activePlan != nil {
			if success {
				activePlan.MarkNextPending(plan.StatusCompleted)
			} else {
				activePlan.MarkNextPending(plan.StatusFailed)
			}
		}
	}

	return strings.TrimSpace(sb.String()), allSuccess
}

// executeToolCallsParallel runs calls concurrently (up to maxParallel),
// serializing TUI rendering and plan updates. Results are aggregated in order.
func (e *Executor) executeToolCallsParallel(ctx context.Context, calls []cmdparse.ToolCall, cwd string, activePlan *plan.Plan) (combinedOutput string, allSuccess bool) {
	n := len(calls)
	results := make([]toolResult, n)

	sem := make(chan struct{}, e.maxParallel)
	var wg sync.WaitGroup
	var renderMu sync.Mutex

	for i, call := range calls {
		wg.Add(1)
		go func(idx int, c cmdparse.ToolCall) {
			defer wg.Done()

			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				results[idx] = toolResult{index: idx, tool: c.ToolCall, output: "context cancelled", success: false}
				return
			}
			defer func() { <-sem }()

			if ctx.Err() != nil {
				results[idx] = toolResult{index: idx, tool: c.ToolCall, output: "context cancelled", success: false}
				return
			}

			output, success, duration := e.ExecuteTool(ctx, c.ToolCall, c.Arguments)

			// Serialize TUI rendering and plan updates.
			renderMu.Lock()
			e.emitToolResult(c.ToolCall, c.Arguments, duration, success, output)
			if activePlan != nil {
				if success {
					activePlan.MarkNextPending(plan.StatusCompleted)
				} else {
					activePlan.MarkNextPending(plan.StatusFailed)
				}
			}
			renderMu.Unlock()

			results[idx] = toolResult{index: idx, tool: c.ToolCall, output: output, success: success}
		}(i, call)
	}

	wg.Wait()

	// Aggregate results in original call order.
	allSuccess = true
	var sb strings.Builder
	for i := 0; i < n; i++ {
		r := results[i]
		if !r.success {
			allSuccess = false
		}
		if n > 1 {
			sb.WriteString(fmt.Sprintf("── [Tool Call %d/%d: %s] ──\n%s\n\n", i+1, n, r.tool, strings.TrimSpace(r.output)))
		} else {
			sb.WriteString(strings.TrimSpace(r.output))
		}
	}

	return strings.TrimSpace(sb.String()), allSuccess
}
