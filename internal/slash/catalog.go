package slash

import (
	"strings"

	"github.com/CmfH009/microgravity/internal/ui"
)

// CommandSpec describes a slash command for help and autocomplete.
type CommandSpec struct {
	Name        string
	Description string
}

// Catalog returns the canonical list of interactive slash commands shared by
// the CLI prompt and Bubble Tea TUI.
func Catalog() []CommandSpec {
	return []CommandSpec{
		{Name: "/exit", Description: "Exit the chat session"},
		{Name: "/quit", Description: "Exit the chat session"},
		{Name: "/help", Description: "Show available commands"},
		{Name: "/clear", Description: "Clear context history"},
		{Name: "/copy", Description: "Copy last answer or code block (/copy [code|N])"},
		{Name: "/export", Description: "Export conversation transcript to Markdown (/export [path] [--thinking])"},
		{Name: "/skills", Description: "List loaded skills"},
		{Name: "/subagents", Description: "List, spawn, or kill subagents (/subagents list|spawn|kill-all)"},
		{Name: "/schedule", Description: "Schedule timers or cron jobs (/schedule timer 10s 'task')"},
		{Name: "/audit", Description: "Run project setup & directive health audit"},
		{Name: "/plan", Description: "Generate structured execution plan before proceeding"},
		{Name: "/goal", Description: "Run autonomous goal mode until fully complete"},
		{Name: "/learn", Description: "Persist custom directive to workspace rules"},
		{Name: "/paste", Description: "Open multi-line paste buffer mode"},
		{Name: "/grill-me", Description: "Interactive interview mode to clarify requirements"},
		{Name: "/model", Description: "Inspect catalog or switch active model (e.g. /model gemini-3.1-pro)"},
		{Name: "/diff", Description: "View git diff or working tree changes"},
		{Name: "/rewind", Description: "Rollback or open interactive checkpoint picker"},
		{Name: "/undo", Description: "Instant rollback of last turn's file modifications"},
		{Name: "/usage", Description: "View token usage, budget, and model quotas"},
		{Name: "/context", Description: "Show itemized context token breakdown bar chart"},
		{Name: "/compact", Description: "Summarize older turns to free context (/compact [focus])"},
		{Name: "/btw", Description: "Ask an ephemeral side question without polluting history"},
		{Name: "/quota", Description: "View token usage, budget, and model quotas"},
		{Name: "/credits", Description: "Inspect remaining G1 credits & tier status"},
		{Name: "/changelog", Description: "View release notes & changelog in TUI"},
		{Name: "/statusline", Description: "Render current status bar line"},
		{Name: "/caveman", Description: "Toggle caveman mode (/caveman lite|full|ultra|off)"},
		{Name: "/dashboard", Description: "Launch Web & Terminal Telemetry Control Center"},
		{Name: "/fix", Description: "Run autonomous self-healing test repair & doubt loop"},
		{Name: "/ci", Description: "Generate production CI/CD GitHub Actions workflows"},
		{Name: "/mcp", Description: "Inspect and manage MCP servers (/mcp list|add|remove)"},
		{Name: "/rules", Description: "Inspect active project and global rules"},
		{Name: "/local", Description: "Toggle or set routing mode (/local [on|off|hybrid|local-only|cloud-only|status])"},
		{Name: "/magnitude", Description: "Inspect, start, or refresh Magnitude local inference server (/magnitude [status|start|refresh])"},
		{Name: "/theme", Description: "Switch UI theme (/theme [dark|light|auto|tokyo-night|catppuccin|high-contrast])"},
		{Name: "/swarm", Description: "Toggle split-pane subagent/swarm monitor panel"},
		{Name: "/session", Description: "Switch or resume a named session (/session <name>)"},
		{Name: "/sessions", Description: "Open session selector or switch session"},
		{Name: "/memory", Description: "Search persistent conversation memory (/memory <query>)"},
		{Name: "/teamwork-preview", Description: "Multi-agent swarm collaboration preview"},
		{Name: "/teamwork", Description: "Multi-agent swarm collaboration preview"},
	}
}

// SupportedThemes returns all valid theme arguments including "auto" followed
// by the concrete UI theme names.
func SupportedThemes() []string {
	opts := []string{"auto"}
	opts = append(opts, ui.ThemeNames()...)
	return opts
}

// IsSupportedTheme reports whether name is "auto" or a registered UI theme.
func IsSupportedTheme(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" {
		return false
	}
	for _, t := range SupportedThemes() {
		if t == n {
			return true
		}
	}
	return false
}

// HelpText returns the shared command overview.
func HelpText() string {
	return strings.Join([]string{
		"Available commands:",
		"  /exit, /quit - Leave chat",
		"  /clear       - Clear history",
		"  /local       - Toggle local-only routing (/local [on|off|hybrid|local-only|cloud-only|status])",
		"  /theme       - Switch UI theme (/theme [dark|light|auto|tokyo-night|catppuccin|high-contrast])",
		"  /model       - Interactive model selector / switch model (/model [id])",
		"  /caveman     - Toggle caveman mode (/caveman [lite|full|ultra|off])",
		"  /subagents   - Inspect/spawn/kill subagents (/subagents list|spawn|kill-all)",
		"  /swarm       - Toggle swarm monitor panel (/swarm [on|off])",
		"  /schedule    - Set timers (/schedule timer 10s 'msg')",
		"  /session     - Switch/resume a session (/session <name>)",
		"  /rewind      - Rollback or open checkpoint picker",
		"  /undo        - Rollback last turn's file modifications",
		"  /diff        - View working tree git diff",
		"  /usage       - Show session context & token budget",
		"  /context     - Show itemized context token breakdown",
		"  /compact     - Compact older conversation turns (/compact [focus])",
		"  /btw         - Ask an ephemeral side question (/btw <question>)",
		"  /audit       - Run project health & directive audit",
		"  /paste       - Multi-line paste buffer mode",
		"  /skills      - List or search loaded skills",
		"  /memory      - Search session conversation memory",
		"  /rules       - Show active workspace & global rules",
		"  /mcp         - List configured MCP servers",
		"  /plan        - Request structured execution plan",
		"  /goal        - Execute autonomous goal loop",
		"  /learn       - Persist custom directive to rules.md",
		"  /grill-me    - Interactive requirements interview",
		"  /help        - Show this message",
	}, "\n")
}
