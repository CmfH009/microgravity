package slash

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/CmfH009/microgravity/internal/router"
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
	lines := []string{
		fmt.Sprintf(" • Active Model Tier: %s", activeModel),
		fmt.Sprintf(" • Session Context: ~%d / %d tokens (%d%%) • ~%d characters • Messages: %d", usedTokens, maxTokens, pct, chars, msgCount),
	}
	if h.Opts.GetBudgetStatus != nil {
		st := h.Opts.GetBudgetStatus()
		lines = append(lines, fmt.Sprintf(" • Daily Budget (%s): %d / %d tokens (%.1f%%) · $%.4f / $%.2f",
			st.Date, st.TotalTokens, st.Limits.MaxTokens, st.UtilizationPct, st.CostUSD, st.Limits.MaxCostUSD))
		lines = append(lines, fmt.Sprintf("   Prompt: %d · Completion: %d", st.PromptTokens, st.CompletionTokens))
		if len(st.Models) > 0 {
			modelNames := make([]string, 0, len(st.Models))
			for m := range st.Models {
				modelNames = append(modelNames, m)
			}
			sort.Strings(modelNames)
			var mParts []string
			for _, m := range modelNames {
				mParts = append(mParts, fmt.Sprintf("%s=%d", m, st.Models[m]))
			}
			lines = append(lines, "   Models: "+strings.Join(mParts, ", "))
		}
	}
	return Result{
		Handled: true,
		Title:   "Usage",
		Output:  strings.Join(lines, "\n"),
	}
}

func (h *Handler) handleContext() Result {
	var info ContextBreakdownInfo
	if h.Opts.ContextBreakdown != nil {
		info = h.Opts.ContextBreakdown()
	} else {
		used, limit, _, _, _ := h.ContextUsage()
		info = ContextBreakdownInfo{
			Conversation: used,
			Total:        used,
			Limit:        limit,
		}
	}
	limit := info.Limit
	if limit <= 0 {
		limit = 16000
	}
	total := info.Total
	if total <= 0 {
		total = info.SystemPrompt + info.Rules + info.Skills + info.ToolsAndMCP + info.Memory + info.Conversation
	}

	type row struct {
		label  string
		tokens int
	}
	rows := []row{
		{"System Prompt", info.SystemPrompt},
		{"Rules", info.Rules},
		{"Skills", info.Skills},
		{"Tools & MCP", info.ToolsAndMCP},
		{"Memory", info.Memory},
		{"Conversation", info.Conversation},
	}

	const barW = 20
	var lines []string
	for _, r := range rows {
		pct := float64(r.tokens*100) / float64(limit)
		filled := (r.tokens * barW) / limit
		if r.tokens > 0 && filled == 0 {
			filled = 1
		}
		if filled > barW {
			filled = barW
		}
		bar := strings.Repeat("█", filled) + strings.Repeat("░", barW-filled)
		lines = append(lines, fmt.Sprintf("  %-14s %s %6d tok (%4.1f%%)", r.label, bar, r.tokens, pct))
	}
	totalPct := float64(total*100) / float64(limit)
	lines = append(lines, fmt.Sprintf("  %-14s %s %6d / %d tok (%4.1f%%)", "Total", strings.Repeat("─", barW), total, limit, totalPct))

	return Result{
		Handled: true,
		Title:   "Context Breakdown",
		Output:  strings.Join(lines, "\n"),
	}
}

func (h *Handler) handleCompact(ctx context.Context, raw string) Result {
	if h.Opts.CompactHistory == nil {
		return Result{
			Handled: true,
			Title:   "Compact",
			Err:     fmt.Errorf("context compaction is not available on this session"),
		}
	}
	before, after, err := h.Opts.CompactHistory(ctx, strings.TrimSpace(raw))
	if err != nil {
		return Result{
			Handled: true,
			Title:   "Compact",
			Err:     err,
		}
	}
	saved := before - after
	pct := 0.0
	if before > 0 {
		pct = float64(saved*100) / float64(before)
	}
	return Result{
		Handled: true,
		Title:   "Compact",
		Output:  fmt.Sprintf("Compacted history: %d -> %d tokens (saved %d tokens, %.1f%%).", before, after, saved, pct),
		Action:  ActionReloadSession,
	}
}

func (h *Handler) handleBtw(ctx context.Context, raw string) Result {
	q := strings.TrimSpace(raw)
	if q == "" {
		return Result{
			Handled: true,
			Title:   "BTW",
			Output:  "Usage: /btw <ephemeral question>",
		}
	}
	if h.Opts.AskEphemeral == nil {
		return Result{
			Handled: true,
			Title:   "BTW",
			Err:     fmt.Errorf("ephemeral /btw queries are not available on this session"),
		}
	}
	ans, err := h.Opts.AskEphemeral(ctx, q)
	if err != nil {
		return Result{
			Handled: true,
			Title:   "BTW",
			Err:     err,
		}
	}
	return Result{
		Handled:   true,
		Title:     "BTW",
		Output:    ans,
		Action:    ActionShowBtwModal,
		ActionArg: q,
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
	var matches []string
	seen := make(map[string]bool)

	if h.Opts.SearchMemory != nil {
		if semanticMatches, err := h.Opts.SearchMemory(query); err == nil {
			for _, m := range semanticMatches {
				m = strings.TrimSpace(m)
				if m != "" && !seen[m] {
					seen[m] = true
					matches = append(matches, " • "+m)
				}
			}
		}
	}

	savedConvo := h.snapshot().ConversationText
	qLower := strings.ToLower(query)
	for _, line := range strings.Split(savedConvo, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.Contains(strings.ToLower(trimmed), qLower) && !seen[trimmed] {
			seen[trimmed] = true
			matches = append(matches, " • "+trimmed)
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

func formatMagnitudeStatus(st router.MagnitudeStatus) string {
	state := "offline"
	if st.Reachable {
		state = fmt.Sprintf("online (%d model(s))", st.ModelCount)
	}
	binLine := "not found"
	if st.BinaryFound {
		binLine = st.BinaryPath
	}
	lines := []string{
		fmt.Sprintf("Magnitude: %s", state),
		fmt.Sprintf("Endpoint:  %s", st.BaseURL),
		fmt.Sprintf("Binary:    %s", binLine),
	}
	if !st.Reachable && st.BinaryFound {
		lines = append(lines, "Hint:      run /magnitude start to launch Magnitude and refresh Local Discovery.")
	}
	return strings.Join(lines, "\n")
}

func (h *Handler) handleMagnitude(ctx context.Context, raw string) Result {
	sub := strings.ToLower(strings.TrimSpace(raw))
	switch sub {
	case "", "status":
		st := h.Opts.Magnitude.Inspect(ctx)
		return Result{
			Handled: true,
			Title:   "Magnitude",
			Output:  formatMagnitudeStatus(st),
		}
	case "start":
		started := h.Opts.Magnitude.Start(ctx)
		st := h.Opts.Magnitude.Inspect(ctx)
		prefix := "Magnitude start attempted."
		if started || st.Reachable {
			prefix = "Magnitude is ready. Refreshing Local Discovery..."
		}
		return Result{
			Handled: true,
			Title:   "Magnitude",
			Output:  prefix + "\n" + formatMagnitudeStatus(st),
			Action:  ActionRefreshLocalModels,
		}
	case "refresh":
		st := h.Opts.Magnitude.Inspect(ctx)
		return Result{
			Handled: true,
			Title:   "Magnitude",
			Output:  "Refreshing Local Discovery...\n" + formatMagnitudeStatus(st),
			Action:  ActionRefreshLocalModels,
		}
	default:
		return Result{
			Handled: true,
			Title:   "Magnitude",
			Output:  "Usage: /magnitude [status|start|refresh]",
		}
	}
}
