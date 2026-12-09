package slash

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/CmfH009/microgravity/internal/skills"
	"github.com/CmfH009/microgravity/internal/ui"
)

// ApplyTheme validates, applies to UI, and persists the chosen theme via the
// Handler's ConfigStore seam.
func (h *Handler) ApplyTheme(raw string) Result {
	arg := strings.ToLower(strings.TrimSpace(raw))
	if !IsSupportedTheme(arg) {
		return Result{
			Handled: true,
			Title:   "Theme",
			Err:     fmt.Errorf("unknown theme %q (supported: %s)", arg, strings.Join(SupportedThemes(), ", ")),
		}
	}
	active := h.Opts.Config.ApplyUITheme(arg)
	if err := h.Opts.Config.SetTheme(arg); err != nil {
		return Result{
			Handled: true,
			Title:   "Theme",
			Err:     err,
		}
	}
	msg := fmt.Sprintf("Theme switched to %s.", arg)
	if active != "" && active != arg {
		msg = fmt.Sprintf("Theme switched to %s (active: %s).", arg, active)
	}
	return Result{
		Handled:   true,
		Title:     "Theme",
		Output:    msg,
		ActionArg: active,
	}
}

func (h *Handler) handleTheme(raw string) Result {
	arg := strings.ToLower(strings.TrimSpace(raw))
	active := h.Opts.Config.ActiveUITheme()
	if active == "" {
		active = "dark"
	}
	statusMsg := fmt.Sprintf("Active theme: %s (available: %s)", active, strings.Join(SupportedThemes(), ", "))
	if arg == "" {
		act := ActionNone
		if h.Opts.SupportsOverlays {
			act = ActionOpenThemePicker
		}
		return Result{
			Handled: true,
			Title:   "Theme",
			Output:  statusMsg,
			Action:  act,
		}
	}
	if arg == "status" {
		return Result{
			Handled: true,
			Title:   "Theme",
			Output:  statusMsg,
		}
	}
	return h.ApplyTheme(arg)
}

func (h *Handler) applyRoutingMode(mode, successMsg string) Result {
	if h.Sess != nil {
		h.Sess.SetRoutingMode(mode)
	}
	if err := h.Opts.Config.SetRoutingMode(mode); err != nil {
		return Result{Handled: true, Title: "Local Routing", Err: err}
	}
	return Result{
		Handled: true,
		Title:   "Local Routing",
		Output:  successMsg,
	}
}

func (h *Handler) handleLocal(raw string) Result {
	arg := strings.ToLower(strings.TrimSpace(raw))
	switch arg {
	case "", "status":
		info := h.snapshot()
		mode := info.RoutingMode
		if mode == "" {
			mode = h.Opts.Config.GetRoutingMode()
		}
		fast := h.Opts.DefaultLocalModel
		if fast == "" {
			fast = "gemma:2b"
		}
		if info.LocalFastModel != "" {
			fast = info.LocalFastModel
		} else if info.LocalModelName != "" {
			fast = info.LocalModelName
		}
		heavy := info.LocalHeavyModel
		if heavy == "" {
			heavy = fast
		}
		msg := fmt.Sprintf("Routing mode: %s (fast=%s, heavy=%s)", mode, fast, heavy)
		if info.OpenAIBaseURL != "" {
			msg += fmt.Sprintf(" [openai base-url=%s]", info.OpenAIBaseURL)
		}
		return Result{
			Handled: true,
			Title:   "Local Routing",
			Output:  msg,
		}

	case "on", "local", "local-only", "offline":
		return h.applyRoutingMode(RoutingModeLocalOnly, "Routing mode switched to local-only (cloud calls disabled).")

	case "off", "hybrid", "auto":
		return h.applyRoutingMode(RoutingModeHybrid, "Routing mode switched to hybrid.")

	case "cloud", "cloud-only":
		return h.applyRoutingMode(RoutingModeCloudOnly, "Routing mode switched to cloud-only.")

	default:
		return Result{
			Handled: true,
			Title:   "Local Routing",
			Output:  "Usage: /local [on|off|hybrid|local-only|cloud-only|status]",
		}
	}
}

// ApplyModel updates the session and persisted active model from a catalog entry.
func (h *Handler) ApplyModel(ctx context.Context, m ModelOption) Result {
	if h.Sess != nil {
		h.Sess.SetModel(m.ID, m.Provider)
	}
	if err := h.Opts.Config.SetActiveModel(m.ID); err != nil {
		return Result{Handled: true, Title: "Model", Err: err}
	}
	var extra string
	if m.Provider != "cloud" && h.Opts.EnsureLocalModel != nil {
		if h.Opts.EnsureLocalModel(ctx, m.ID) {
			extra = fmt.Sprintf("\nModel %s downloading in background — prompt anytime!", m.ID)
		}
	}
	badge := m.Badge
	if badge == "" {
		badge = strings.ToUpper(m.Provider)
	}
	name := m.Name
	if name == "" {
		name = m.ID
	}
	return Result{
		Handled:   true,
		Title:     "Model",
		Output:    fmt.Sprintf("Active model switched to: %s [%s] (%s)%s", m.ID, badge, name, extra),
		ActionArg: m.ID,
	}
}

func (h *Handler) handleModel(ctx context.Context, raw string) Result {
	target := strings.TrimSpace(raw)
	if target == "" {
		return Result{
			Handled: true,
			Title:   "Model",
			Output:  fmt.Sprintf("Active model: %s (use '/model <id>' to switch)", h.activeModelName(h.snapshot())),
			Action:  ActionPickModel,
		}
	}
	if h.Opts.ScanModels != nil {
		catalog, _ := h.Opts.ScanModels(ctx)
		for _, m := range catalog {
			if m.ID == target {
				return h.ApplyModel(ctx, m)
			}
		}
	}
	return Result{
		Handled: true,
		Title:   "Model",
		Err:     fmt.Errorf("Unknown model '%s'. Launch selector with '/model' or list with 'mg models list'.", target),
	}
}

func (h *Handler) handleCaveman(raw string) Result {
	arg := strings.ToLower(strings.TrimSpace(raw))
	if arg == "off" || arg == "disable" || arg == "stop" {
		if h.Sess != nil {
			h.Sess.SetCavemanLevel("off")
		}
		return Result{
			Handled: true,
			Title:   "Caveman",
			Output:  "Caveman mode disabled. Normal communication restored.",
		}
	}
	level := "full"
	if arg == "lite" || arg == "ultra" || arg == "max" {
		level = arg
	}
	if h.Sess != nil {
		h.Sess.SetCavemanLevel(level)
	}
	return Result{
		Handled: true,
		Title:   "Caveman",
		Output:  fmt.Sprintf("Caveman mode active (level: %s). Ultra-compressed responses.", level),
	}
}

func (h *Handler) handlePromptMode(title, usage, prefix, arg, sessionMode string) Result {
	if arg == "" {
		return Result{
			Handled: true,
			Title:   title,
			Output:  usage,
		}
	}
	if sessionMode != "" && h.Sess != nil {
		h.Sess.SetMode(sessionMode)
	}
	return Result{
		Handled: true,
		Title:   title,
		Prompt:  prefix + arg,
	}
}

func (h *Handler) handleDiff() Result {
	diff, err := h.Opts.GitDiff(h.cwd())
	if err != nil || strings.TrimSpace(diff) == "" {
		return Result{
			Handled: true,
			Title:   "Git Diff",
			Output:  "No git changes or working tree is clean.",
		}
	}
	return Result{
		Handled: true,
		Title:   "Working Copy Git Diff",
		Output:  diff,
	}
}

func (h *Handler) handleImmediateRewind() Result {
	if h.Sess == nil {
		return Result{
			Handled: true,
			Title:   "Rewind",
			Err:     fmt.Errorf("no active engine session to rewind"),
		}
	}
	rewound, err := h.Sess.Rewind()
	if err != nil {
		return Result{
			Handled: true,
			Title:   "Rewind",
			Err:     fmt.Errorf("Rewind failed: %w", err),
		}
	}
	shortSHA := rewound.CommitSHA
	if len(shortSHA) > 8 {
		shortSHA = shortSHA[:8]
	}
	return Result{
		Handled: true,
		Title:   "System Directive",
		Output:  fmt.Sprintf("Rewound working tree to checkpoint %s (Turn %d, Commit: %s)", rewound.ID, rewound.Turn, shortSHA),
		Action:  ActionRefreshGit,
	}
}

func (h *Handler) handleRewind(arg string) Result {
	if h.Opts.SupportsOverlays && strings.TrimSpace(arg) == "" {
		return Result{
			Handled: true,
			Title:   "Rewind",
			Action:  ActionOpenRewindPicker,
		}
	}
	return h.handleImmediateRewind()
}

func (h *Handler) handleSwarm(arg string) Result {
	mode := "toggle"
	switch strings.ToLower(strings.TrimSpace(arg)) {
	case "on", "open", "show":
		mode = "on"
	case "off", "close", "hide":
		mode = "off"
	}
	return Result{
		Handled:   true,
		Title:     "Swarm",
		Output:    "Swarm monitor toggled. Launch parallel tasks with: mg swarm <task 1> <task 2>",
		Action:    ActionToggleSwarm,
		ActionArg: mode,
	}
}

func (h *Handler) handleTeamwork() Result {
	return Result{
		Handled: true,
		Title:   "Autonomous Agent Teamwork & Swarm Mode",
		Output: strings.Join([]string{
			" • Swarm Workers: Researcher, Code Reviewer, Security Auditor, Test Engineer",
			" • Workspaces: Branch / Share / Inherit",
			" • Launch parallel tasks with: mg swarm <task 1> <task 2>",
		}, "\n"),
	}
}

func (h *Handler) handleSession(cmdWord, raw string) Result {
	name := strings.TrimSpace(raw)
	if name == "" {
		if cmdWord == "/sessions" {
			return Result{
				Handled: true,
				Title:   "Session",
				Output:  "Usage: /session <name>",
				Action:  ActionPickSession,
			}
		}
		current := h.snapshot().SessionName
		if current == "" {
			current = "default"
		}
		return Result{
			Handled: true,
			Title:   "Session",
			Output:  fmt.Sprintf("Active session: %s (Usage: /session <name>)", current),
		}
	}
	if h.Sess == nil {
		return Result{
			Handled: true,
			Title:   "Session",
			Err:     fmt.Errorf("no active session"),
		}
	}
	if err := h.Sess.SwitchSession(name); err != nil {
		return Result{
			Handled: true,
			Title:   "Session",
			Err:     err,
		}
	}
	return Result{
		Handled:   true,
		Title:     "Session",
		Output:    fmt.Sprintf("Switched to session %q", name),
		Action:    ActionReloadSession,
		ActionArg: name,
	}
}

func (h *Handler) handleUsage() Result {
	usedTokens, maxTokens, pct, chars, msgCount := h.ContextUsage()
	activeModel := h.activeModelName(h.snapshot())
	output := strings.Join([]string{
		fmt.Sprintf(" • Active Model Tier: %s", activeModel),
		" • Remaining G1 Credits: Unlimited Developer Tier",
		fmt.Sprintf(" • Context: ~%d / %d tokens (%d%%) • ~%d characters • Messages: %d", usedTokens, maxTokens, pct, chars, msgCount),
	}, "\n")
	return Result{
		Handled: true,
		Title:   "Usage",
		Output:  output,
	}
}

func (h *Handler) handleAudit() Result {
	scorecard, err := h.Opts.AuditWorkspace(h.cwd())
	if err != nil {
		return Result{Handled: true, Title: "Audit", Err: err}
	}
	return Result{
		Handled: true,
		Title:   "Audit",
		Output:  scorecard,
	}
}

func (h *Handler) handleSubagents(ctx context.Context, raw string) Result {
	arg := strings.TrimSpace(raw)
	switch {
	case arg == "" || arg == "list":
		list := h.Opts.Subagents.List()
		if len(list) == 0 {
			return Result{
				Handled: true,
				Title:   "Active Subagents",
				Output:  "No subagents currently active.",
			}
		}
		var lines []string
		for _, sa := range list {
			lines = append(lines, fmt.Sprintf(" • [%s] %s (%s) - %s [Workspace: %s]", sa.Status, sa.ID, sa.Role, sa.Prompt, sa.Workspace))
		}
		return Result{
			Handled: true,
			Title:   "Active Subagents",
			Output:  strings.Join(lines, "\n"),
		}

	case arg == "kill-all":
		count := h.Opts.Subagents.KillAll()
		return Result{
			Handled: true,
			Title:   "Subagents",
			Output:  fmt.Sprintf("Terminated %d active subagent(s).", count),
		}

	case strings.HasPrefix(arg, "spawn "):
		promptTask := strings.TrimSpace(strings.TrimPrefix(arg, "spawn "))
		if promptTask == "" {
			return Result{
				Handled: true,
				Title:   "Subagents",
				Output:  "Usage: /subagents [list|kill-all|spawn <task>]",
			}
		}
		info, err := h.Opts.Subagents.Spawn(ctx, promptTask)
		if err != nil {
			return Result{Handled: true, Title: "Subagents", Err: err}
		}
		return Result{
			Handled: true,
			Title:   "Subagents",
			Output:  fmt.Sprintf("Spawned Subagent [%s] for task: %s", info.ID, promptTask),
		}

	default:
		return Result{
			Handled: true,
			Title:   "Subagents",
			Output:  "Usage: /subagents [list|kill-all|spawn <task>]",
		}
	}
}

func (h *Handler) handleSchedule(raw string) Result {
	parts := strings.Fields(strings.TrimSpace(raw))
	if len(parts) < 3 || parts[0] != "timer" {
		return Result{
			Handled: true,
			Title:   "Schedule",
			Output:  "Usage: /schedule timer <duration e.g. 10s|5m> <message>",
		}
	}
	dur, err := time.ParseDuration(parts[1])
	if err != nil {
		return Result{
			Handled: true,
			Title:   "Schedule",
			Err:     fmt.Errorf("Invalid duration: %w", err),
		}
	}
	if h.Sess == nil {
		return Result{
			Handled: true,
			Title:   "Schedule",
			Err:     fmt.Errorf("scheduler is not initialized on this session"),
		}
	}
	msg := strings.Join(parts[2:], " ")
	id, err := h.Sess.ScheduleTimer(dur, msg)
	if err != nil {
		return Result{
			Handled: true,
			Title:   "Schedule",
			Err:     err,
		}
	}
	return Result{
		Handled: true,
		Title:   "Schedule",
		Output:  fmt.Sprintf("Scheduled timer #%d for %s: %s", id, dur, msg),
	}
}

func (h *Handler) handleSkills(raw string) Result {
	loaded := h.snapshot().LoadedSkills
	if len(loaded) == 0 {
		return Result{
			Handled: true,
			Title:   "Skills",
			Output:  "No skills loaded. Run 'microgravity skills add <name>' to create one.",
		}
	}
	query := strings.TrimSpace(raw)
	if query == "" || query == "pick" {
		var lines []string
		for _, s := range loaded {
			lines = append(lines, skills.FormatSkillSummary(s))
		}
		return Result{
			Handled: true,
			Title:   fmt.Sprintf("Loaded Skills (%d)", len(loaded)),
			Output:  strings.Join(lines, "\n"),
			Action:  ActionPickSkill,
		}
	}

	q := strings.ToLower(query)
	var matches []string
	for _, s := range loaded {
		if strings.Contains(strings.ToLower(s.Name), q) ||
			strings.Contains(strings.ToLower(s.Description), q) ||
			strings.Contains(strings.ToLower(s.Type), q) {
			matches = append(matches, skills.FormatSkillSummary(s))
		}
	}
	if len(matches) == 0 {
		return Result{
			Handled: true,
			Title:   "Skills",
			Output:  fmt.Sprintf("No skills matching %q", query),
		}
	}
	return Result{
		Handled: true,
		Title:   fmt.Sprintf("Skill Search: %q (%d)", query, len(matches)),
		Output:  strings.Join(matches, "\n"),
	}
}

func (h *Handler) handleMemory(raw string) Result {
	query := strings.TrimSpace(raw)
	if query == "" {
		return Result{
			Handled: true,
			Title:   "Memory",
			Output:  "Usage: /memory <search terms>",
		}
	}
	savedConvo := h.snapshot().ConversationText
	var matches []string
	qLower := strings.ToLower(query)
	for _, line := range strings.Split(savedConvo, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if strings.Contains(strings.ToLower(line), qLower) {
			matches = append(matches, " • "+line)
		}
	}
	if len(matches) == 0 {
		return Result{
			Handled: true,
			Title:   "Memory",
			Output:  fmt.Sprintf("No persistent memory results for %q", query),
		}
	}
	total := len(matches)
	if len(matches) > 10 {
		matches = matches[:10]
	}
	return Result{
		Handled: true,
		Title:   fmt.Sprintf("Memory Context Search (%d)", total),
		Output:  strings.Join(matches, "\n"),
	}
}

func (h *Handler) handleLearn(raw string) Result {
	ruleText := strings.TrimSpace(raw)
	if ruleText == "" {
		return Result{
			Handled: true,
			Title:   "Learn",
			Output:  "Usage: /learn <directive or rule text>",
		}
	}
	rulesDir := filepath.Join(h.cwd(), ".microgravity")
	if err := os.MkdirAll(rulesDir, 0o755); err != nil {
		return Result{Handled: true, Title: "Learn", Err: err}
	}
	rulesPath := filepath.Join(rulesDir, "rules.md")
	f, err := os.OpenFile(rulesPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return Result{Handled: true, Title: "Learn", Err: err}
	}
	defer f.Close()
	if _, err := f.WriteString("\n- " + ruleText + "\n"); err != nil {
		return Result{Handled: true, Title: "Learn", Err: err}
	}
	return Result{
		Handled: true,
		Title:   "Learn",
		Output:  "Directive persisted to " + rulesPath,
	}
}

func (h *Handler) handleStatusline() Result {
	info := h.snapshot()
	statusLine := ui.RenderStatusLine(h.activeModelName(info), len(info.LoadedSkills), info.MCPCount, h.cwd())
	return Result{
		Handled: true,
		Title:   "Statusline",
		Output:  "Statusline: " + statusLine,
	}
}

func (h *Handler) handleRules() Result {
	formatted, _ := h.Opts.LoadRules(h.cwd())
	return Result{
		Handled: true,
		Title:   "Active Antigravity Rules",
		Output:  formatted,
	}
}

func (h *Handler) handleMCP() Result {
	servers := h.Opts.Config.GetMCPServers()
	if len(servers) == 0 {
		return Result{
			Handled: true,
			Title:   "MCP Servers & Extensions",
			Output:  " • No external MCP servers configured. (Use 'mg mcp add' or config.json)",
		}
	}
	var lines []string
	for _, s := range servers {
		lines = append(lines, " • "+s)
	}
	return Result{
		Handled: true,
		Title:   "MCP Servers & Extensions",
		Output:  strings.Join(lines, "\n"),
	}
}
