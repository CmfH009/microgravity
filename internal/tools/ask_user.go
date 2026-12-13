package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/CmfH009/microgravity/internal/mcp"
	"github.com/mattn/go-isatty"
)

// AskUserRequest describes a structured prompt presented to the user.
type AskUserRequest struct {
	Question    string   `json:"question"`
	Options     []string `json:"options,omitempty"`
	MultiSelect bool     `json:"multi_select,omitempty"`
	Default     string   `json:"default,omitempty"`
}

// AskUserFunc handles interactive user prompts (e.g. from TUI or test harnesses).
type AskUserFunc func(ctx context.Context, req AskUserRequest) (string, error)

var (
	askUserMu      sync.RWMutex
	askUserHandler AskUserFunc
)

// SetAskUserFunc registers a pluggable callback for the ask_user tool.
// Passing nil restores the default CLI stdin fallback.
func SetAskUserFunc(fn AskUserFunc) {
	askUserMu.Lock()
	defer askUserMu.Unlock()
	askUserHandler = fn
}

func getAskUserFunc() AskUserFunc {
	askUserMu.RLock()
	defer askUserMu.RUnlock()
	return askUserHandler
}

// RegisterAskUserTool registers the native ask_user tool.
func RegisterAskUserTool(r *Registry) {
	r.Register(mcp.Tool{
		Name:        "ask_user",
		Description: "Ask the user a structured multiple-choice or free-text question and wait for their response",
		InputSchema: mcp.Schema{
			Type: "object",
			Properties: map[string]interface{}{
				"question": map[string]interface{}{
					"type":        "string",
					"description": "The question to ask the user",
				},
				"options": map[string]interface{}{
					"type":        "array",
					"description": "Optional list of multiple-choice options",
					"items":       map[string]interface{}{"type": "string"},
				},
				"multi_select": map[string]interface{}{
					"type":        "boolean",
					"description": "Whether multiple options may be selected",
				},
				"default": map[string]interface{}{
					"type":        "string",
					"description": "Optional default answer used when input is empty or non-interactive",
				},
				"toolAction":  map[string]interface{}{"type": "string"},
				"toolSummary": map[string]interface{}{"type": "string"},
			},
			Required: []string{"question"},
		},
	}, func(ctx context.Context, args map[string]interface{}) (string, error) {
		question, _ := args["question"].(string)
		if question == "" {
			question, _ = args["Question"].(string)
		}
		question = strings.TrimSpace(question)
		if question == "" {
			return "", fmt.Errorf("question is required")
		}

		req := AskUserRequest{
			Question: question,
			Options:  extractStringSlice(args, "options", "Options"),
		}
		if ms, ok := args["multi_select"].(bool); ok {
			req.MultiSelect = ms
		} else if ms, ok := args["is_multi_select"].(bool); ok {
			req.MultiSelect = ms
		} else if ms, ok := args["MultiSelect"].(bool); ok {
			req.MultiSelect = ms
		}
		if def, ok := args["default"].(string); ok {
			req.Default = def
		} else if def, ok := args["Default"].(string); ok {
			req.Default = def
		}

		if handler := getAskUserFunc(); handler != nil {
			ans, err := handler(ctx, req)
			if err != nil {
				return "", err
			}
			out, _ := json.MarshalIndent(map[string]interface{}{
				"question": req.Question,
				"answer":   ans,
			}, "", "  ")
			return string(out), nil
		}

		ans := promptCLIStdin(req)
		out, _ := json.MarshalIndent(map[string]interface{}{
			"question": req.Question,
			"answer":   ans,
		}, "", "  ")
		return string(out), nil
	})
}

func promptCLIStdin(req AskUserRequest) string {
	isTerminal := isatty.IsTerminal(os.Stdin.Fd()) || isatty.IsCygwinTerminal(os.Stdin.Fd())
	if !isTerminal {
		if req.Default != "" {
			return req.Default
		}
		if len(req.Options) > 0 {
			return req.Options[0]
		}
		return ""
	}

	fmt.Printf("\n? %s\n", req.Question)
	for i, opt := range req.Options {
		fmt.Printf("  [%d] %s\n", i+1, opt)
	}
	if len(req.Options) > 0 {
		if req.MultiSelect {
			fmt.Print("Enter choice number(s) (comma-separated) or custom text: ")
		} else {
			fmt.Print("Enter choice number or custom text: ")
		}
	} else {
		fmt.Print("Your answer: ")
	}

	reader := bufio.NewReader(os.Stdin)
	line, _ := reader.ReadString('\n')
	line = strings.TrimSpace(line)
	if line == "" {
		if req.Default != "" {
			return req.Default
		}
		if len(req.Options) > 0 {
			return req.Options[0]
		}
		return ""
	}

	if len(req.Options) > 0 {
		if req.MultiSelect && strings.Contains(line, ",") {
			parts := strings.Split(line, ",")
			var picked []string
			for _, p := range parts {
				p = strings.TrimSpace(p)
				var idx int
				if _, err := fmt.Sscanf(p, "%d", &idx); err == nil && idx >= 1 && idx <= len(req.Options) {
					picked = append(picked, req.Options[idx-1])
				} else if p != "" {
					picked = append(picked, p)
				}
			}
			if len(picked) > 0 {
				return strings.Join(picked, ", ")
			}
		} else {
			var idx int
			if _, err := fmt.Sscanf(line, "%d", &idx); err == nil && idx >= 1 && idx <= len(req.Options) {
				return req.Options[idx-1]
			}
		}
	}

	return line
}

func extractStringSlice(args map[string]interface{}, keys ...string) []string {
	for _, k := range keys {
		raw, exists := args[k]
		if !exists || raw == nil {
			continue
		}
		switch v := raw.(type) {
		case []string:
			out := make([]string, 0, len(v))
			for _, s := range v {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					out = append(out, trimmed)
				}
			}
			return out
		case []interface{}:
			out := make([]string, 0, len(v))
			for _, item := range v {
				if s, ok := item.(string); ok {
					if trimmed := strings.TrimSpace(s); trimmed != "" {
						out = append(out, trimmed)
					}
				} else if m, ok := item.(map[string]interface{}); ok {
					if label, ok := m["label"].(string); ok && strings.TrimSpace(label) != "" {
						out = append(out, strings.TrimSpace(label))
					} else if text, ok := m["text"].(string); ok && strings.TrimSpace(text) != "" {
						out = append(out, strings.TrimSpace(text))
					}
				}
			}
			return out
		}
	}
	return nil
}
