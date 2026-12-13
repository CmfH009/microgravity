package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// EventType defines lifecycle hook trigger points.
type EventType string

const (
	EventPreToolCall  EventType = "pre_tool_call"
	EventPostToolCall EventType = "post_tool_call"
	EventPreTurn      EventType = "pre_turn"
	EventPostTurn     EventType = "post_turn"
)

// Hook represents an individual lifecycle hook handler.
type Hook struct {
	Name           string    `json:"name,omitempty"`
	Event          EventType `json:"event"`
	Matcher        string    `json:"matcher,omitempty"`
	Command        string    `json:"command,omitempty"`
	Args           []string  `json:"args,omitempty"`
	URL            string    `json:"url,omitempty"`
	TimeoutSeconds int       `json:"timeout_seconds,omitempty"`
}

// HookResult holds aggregated output directives returned by executed hooks.
type HookResult struct {
	Decision          string `json:"decision,omitempty"`
	AdditionalContext string `json:"additionalContext,omitempty"`
}

// HookDeniedError is returned when a hook blocks execution (exit code 2 or decision "deny"/"block").
type HookDeniedError struct {
	HookName string
	Reason   string
}

func (e *HookDeniedError) Error() string {
	name := e.HookName
	if name == "" {
		name = "hook"
	}
	if e.Reason != "" {
		return fmt.Sprintf("%s denied execution: %s", name, e.Reason)
	}
	return fmt.Sprintf("%s denied execution", name)
}

// Config represents a hooks.json configuration file.
type Config struct {
	Hooks []Hook `json:"hooks"`
}

// Payload is the data sent to the hook executor.
type Payload struct {
	Event     EventType              `json:"event"`
	Timestamp time.Time              `json:"timestamp"`
	ToolName  string                 `json:"tool_name,omitempty"`
	ToolArgs  map[string]interface{} `json:"tool_args,omitempty"`
	Result    string                 `json:"result,omitempty"`
	Error     string                 `json:"error,omitempty"`
	TurnIndex int                    `json:"turn_index,omitempty"`
	Prompt    string                 `json:"prompt,omitempty"`
}

// Manager orchestrates hook discovery and execution.
type Manager struct {
	mu    sync.RWMutex
	hooks []Hook
}

func NewManager() *Manager {
	return &Manager{
		hooks: make([]Hook, 0),
	}
}

// RegisterHook adds a runtime hook.
func (m *Manager) RegisterHook(h Hook) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.hooks = append(m.hooks, h)
}

// LoadConfig loads hooks from a JSON file.
func (m *Manager) LoadConfig(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.hooks = append(m.hooks, cfg.Hooks...)
	return nil
}

// DiscoverWorkspaceHooks scans workspace root for hooks.json.
func (m *Manager) DiscoverWorkspaceHooks(workspaceDir string) {
	candidates := []string{
		filepath.Join(workspaceDir, "hooks.json"),
		filepath.Join(workspaceDir, ".agents", "hooks.json"),
		filepath.Join(workspaceDir, ".agent", "hooks.json"),
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			_ = m.LoadConfig(c)
		}
	}
}

func matchesHook(h Hook, payload Payload) bool {
	if h.Event != payload.Event {
		return false
	}
	matcher := strings.TrimSpace(h.Matcher)
	if matcher == "" || matcher == "*" {
		return true
	}
	if payload.ToolName == "" {
		return false
	}
	if matcher == payload.ToolName {
		return true
	}
	if matched, err := filepath.Match(matcher, payload.ToolName); err == nil && matched {
		return true
	}
	return false
}

type hookJSONOutput struct {
	Decision          string `json:"decision"`
	AdditionalContext string `json:"additionalContext"`
	Reason            string `json:"reason"`
}

func parseHookOutput(raw []byte) (hookJSONOutput, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return hookJSONOutput{}, false
	}
	var parsed hookJSONOutput
	if err := json.Unmarshal(trimmed, &parsed); err != nil {
		return hookJSONOutput{}, false
	}
	return parsed, true
}

func executeSingleHook(ctx context.Context, h Hook, payload Payload, payloadBytes []byte) (hookJSONOutput, error) {
	timeout := 10 * time.Second
	if h.TimeoutSeconds > 0 {
		timeout = time.Duration(h.TimeoutSeconds) * time.Second
	}
	hookCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	if h.URL != "" {
		req, err := http.NewRequestWithContext(hookCtx, "POST", h.URL, bytes.NewReader(payloadBytes))
		if err != nil {
			return hookJSONOutput{}, nil
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp == nil {
			return hookJSONOutput{}, nil
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if out, ok := parseHookOutput(body); ok {
			dec := strings.ToLower(strings.TrimSpace(out.Decision))
			if dec == "deny" || dec == "block" {
				reason := strings.TrimSpace(out.Reason)
				if reason == "" {
					reason = strings.TrimSpace(out.AdditionalContext)
				}
				return out, &HookDeniedError{HookName: h.Name, Reason: reason}
			}
			return out, nil
		}
		return hookJSONOutput{}, nil
	}

	if h.Command != "" {
		cmd := exec.CommandContext(hookCtx, h.Command, h.Args...)
		cmd.Stdin = bytes.NewReader(payloadBytes)
		cmd.Env = append(os.Environ(), fmt.Sprintf("AGY_HOOK_EVENT=%s", payload.Event))
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		runErr := cmd.Run()

		out, hasJSON := parseHookOutput(stdout.Bytes())
		if runErr != nil {
			var exitErr *exec.ExitError
			if errors.As(runErr, &exitErr) && exitErr.ExitCode() == 2 {
				reason := strings.TrimSpace(out.Reason)
				if reason == "" {
					reason = strings.TrimSpace(stderr.String())
				}
				if reason == "" {
					reason = strings.TrimSpace(stdout.String())
				}
				return out, &HookDeniedError{HookName: h.Name, Reason: reason}
			}
		}
		if hasJSON {
			dec := strings.ToLower(strings.TrimSpace(out.Decision))
			if dec == "deny" || dec == "block" {
				reason := strings.TrimSpace(out.Reason)
				if reason == "" {
					reason = strings.TrimSpace(out.AdditionalContext)
				}
				return out, &HookDeniedError{HookName: h.Name, Reason: reason}
			}
			return out, nil
		}
	}

	return hookJSONOutput{}, nil
}

// ExecuteWithResult triggers matching hooks for payload, returning any denial error or additionalContext.
func (m *Manager) ExecuteWithResult(ctx context.Context, payload Payload) (HookResult, error) {
	if m == nil {
		return HookResult{}, nil
	}
	m.mu.RLock()
	activeHooks := make([]Hook, 0)
	for _, h := range m.hooks {
		if matchesHook(h, payload) {
			activeHooks = append(activeHooks, h)
		}
	}
	m.mu.RUnlock()

	if len(activeHooks) == 0 {
		return HookResult{}, nil
	}

	payload.Timestamp = time.Now()
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return HookResult{}, err
	}

	var result HookResult
	var ctxParts []string
	for _, h := range activeHooks {
		out, hookErr := executeSingleHook(ctx, h, payload, payloadBytes)
		if hookErr != nil {
			return result, hookErr
		}
		if strings.TrimSpace(out.AdditionalContext) != "" {
			ctxParts = append(ctxParts, strings.TrimSpace(out.AdditionalContext))
		}
	}
	if len(ctxParts) > 0 {
		result.AdditionalContext = strings.Join(ctxParts, "\n")
	}
	return result, nil
}

// Execute triggers all registered hooks for the specified event.
func (m *Manager) Execute(ctx context.Context, payload Payload) error {
	_, err := m.ExecuteWithResult(ctx, payload)
	return err
}
