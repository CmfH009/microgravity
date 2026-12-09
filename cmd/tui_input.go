package cmd

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/CmfH009/microgravity/internal/engine"
	"github.com/CmfH009/microgravity/internal/slash"
	"github.com/CmfH009/microgravity/internal/ui"
)

// preferredSlashOrder promotes the highest-frequency studio commands to the top of
// the `/` autocomplete popup when the user first types `/`.
var preferredSlashOrder = []string{
	"/model",
	"/copy",
	"/export",
	"/theme",
	"/local",
	"/help",
	"/clear",
	"/diff",
	"/rewind",
	"/swarm",
	"/usage",
	"/plan",
	"/undo",
	"/sessions",
}

var studioWelcomeStarters = []string{
	"Explain the architecture of this repository",
	"Find and fix any failing tests",
	"Review my uncommitted git diff for risks",
}

// slashCommandsWithRequiredArg complete with a trailing space on Enter so the user
// can immediately type the required argument instead of getting a usage message.
var slashCommandsWithRequiredArg = map[string]bool{
	"/plan":     true,
	"/goal":     true,
	"/grill-me": true,
	"/learn":    true,
	"/memory":   true,
	"/session":  true,
	"/schedule": true,
}

func (m *model) updateKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.quitting {
		return m, tea.Quit
	}

	key := msg.String()
	if key == "ctrl+c" {
		if m.turnCancel != nil {
			m.turnCancel()
			m.turnCancel = nil
		}
		if m.pendingApproval != nil && m.pendingApproval.replyCh != nil {
			select {
			case m.pendingApproval.replyCh <- ApprovalReject:
			default:
			}
			m.pendingApproval = nil
		}
		m.quitting = true
		return m, tea.Quit
	}

	// 1. Active modal overlays take precedence.
	if m.pendingApproval != nil {
		return m.handleApprovalKey(key)
	}
	if m.showModelPicker {
		return m.handleModelPickerKey(msg)
	}
	if m.showSessionPicker {
		return m.handleSessionPickerKey(msg)
	}
	if m.showRewindPicker {
		return m.handleRewindPickerKey(key)
	}
	if m.showThemePicker {
		return m.handleThemePickerKey(key)
	}
	if m.showHelp {
		return m.handleHelpKey(key)
	}

	// 2. Global viewport scrolling & studio toggles (active in both idle and streaming states).
	if next, cmd, handled := m.handleGlobalToggleKey(key); handled {
		return next, cmd
	}

	// 3. Only accept prompt editing when idle; allow Esc to cancel an active turn cleanly.
	if m.status != engine.StateIdle {
		if key == "esc" {
			m.cancelActiveTurn()
		}
		return m, nil
	}

	// 4. Welcome starter shortcuts (Alt+1..3) when input is empty on welcome screen.
	if len(m.messages) == 0 && strings.TrimSpace(m.input) == "" {
		switch key {
		case "alt+1":
			if len(studioWelcomeStarters) >= 1 {
				m.input = studioWelcomeStarters[0]
				m.cursor = len([]rune(m.input))
				return m, nil
			}
		case "alt+2":
			if len(studioWelcomeStarters) >= 2 {
				m.input = studioWelcomeStarters[1]
				m.cursor = len([]rune(m.input))
				return m, nil
			}
		case "alt+3":
			if len(studioWelcomeStarters) >= 3 {
				m.input = studioWelcomeStarters[2]
				m.cursor = len([]rune(m.input))
				return m, nil
			}
		}
	}

	// 5. Live /slash autocomplete popup navigation while typing a slash command.
	if m.slashMenuActive() {
		if next, cmd, handled := m.handleSlashMenuKey(key); handled {
			return next, cmd
		}
	}

	// 6. Standard composer editing & submission.
	return m.handleComposerKey(msg, key)
}

func (m *model) handleGlobalToggleKey(key string) (tea.Model, tea.Cmd, bool) {
	switch key {
	case "ctrl+m", "alt+m", "f2":
		next, cmd := m.openModelPicker()
		return next, cmd, true
	case "ctrl+s":
		next, cmd := m.openSessionPicker()
		return next, cmd, true
	case "ctrl+t":
		m.thinkingExpanded = !m.thinkingExpanded
		m.syncScroll()
		return m, nil, true
	case "ctrl+o":
		next := !m.toolsExpanded
		m.toolsExpanded = next
		m.thinkingExpanded = next
		m.syncScroll()
		return m, nil, true
	case "pgup":
		m.scrollBy(-maxInt(1, m.viewportHeight()-1))
		return m, nil, true
	case "pgdown":
		m.scrollBy(maxInt(1, m.viewportHeight()-1))
		return m, nil, true
	case "ctrl+u":
		m.scrollBy(-maxInt(1, m.viewportHeight()/2))
		return m, nil, true
	case "ctrl+d":
		m.scrollBy(maxInt(1, m.viewportHeight()/2))
		return m, nil, true
	case "f1":
		m.showHelp = true
		return m, nil, true
	case "tab":
		if m.status == engine.StateIdle && m.slashMenuActive() {
			m.acceptSlashCompletion(false)
			return m, nil, true
		}
		m.toolsExpanded = !m.toolsExpanded
		m.syncScroll()
		return m, nil, true
	}
	return m, nil, false
}

func (m *model) handleSlashMenuKey(key string) (tea.Model, tea.Cmd, bool) {
	matches := m.slashSuggestions()
	switch key {
	case "esc":
		m.slashDismissed = true
		return m, nil, true
	case "up":
		if m.slashCursor > 0 {
			m.slashCursor--
		} else if len(matches) > 0 {
			m.slashCursor = len(matches) - 1
		}
		return m, nil, true
	case "down":
		if m.slashCursor < len(matches)-1 {
			m.slashCursor++
		} else {
			m.slashCursor = 0
		}
		return m, nil, true
	case "enter":
		if len(matches) > 0 {
			idx := clampInt(m.slashCursor, 0, len(matches)-1)
			chosen := matches[idx]
			if !strings.EqualFold(strings.TrimSpace(m.input), chosen.Name) {
				if slashCommandsWithRequiredArg[chosen.Name] {
					m.acceptSlashCompletion(true)
					return m, nil, true
				}
				m.input = ""
				m.cursor = 0
				m.historyIdx = -1
				m.historyDraft = ""
				m.slashCursor = 0
				m.slashDismissed = false
				if len(m.inputHistory) == 0 || m.inputHistory[len(m.inputHistory)-1] != chosen.Name {
					m.inputHistory = append(m.inputHistory, chosen.Name)
				}
				next, cmd := m.handleInput(chosen.Name)
				return next, cmd, true
			}
		}
	}
	return m, nil, false
}

func (m *model) handleComposerKey(msg tea.KeyMsg, key string) (tea.Model, tea.Cmd) {
	// Multi-line newline insertion (Alt+Enter or Ctrl+J).
	if key == "alt+enter" || key == "ctrl+j" || (msg.Type == tea.KeyEnter && msg.Alt) || msg.Type == tea.KeyCtrlJ {
		m.insertAtCursor("\n")
		return m, nil
	}

	switch key {
	case "enter":
		text := strings.TrimSpace(m.input)
		m.input = ""
		m.cursor = 0
		m.historyIdx = -1
		m.historyDraft = ""
		m.slashCursor = 0
		m.slashDismissed = false
		if text == "" {
			// In VT100/ConPTY/Bubble Tea v1, Ctrl+M sends CR (0x0D == KeyEnter).
			// Treating empty Enter/Ctrl+M as opening the local model switcher makes
			// Ctrl+M work seamlessly on Windows Terminal alongside Alt+M, F2, and /model.
			return m.openModelPicker()
		}
		if len(m.inputHistory) == 0 || m.inputHistory[len(m.inputHistory)-1] != text {
			m.inputHistory = append(m.inputHistory, text)
		}
		return m.handleInput(text)

	case "up":
		if len(m.inputHistory) == 0 {
			return m, nil
		}
		if m.historyIdx == -1 {
			m.historyDraft = m.input
			m.historyIdx = len(m.inputHistory) - 1
		} else if m.historyIdx > 0 {
			m.historyIdx--
		}
		m.input = m.inputHistory[m.historyIdx]
		m.cursor = len([]rune(m.input))
		return m, nil

	case "down":
		if m.historyIdx == -1 {
			return m, nil
		}
		if m.historyIdx < len(m.inputHistory)-1 {
			m.historyIdx++
			m.input = m.inputHistory[m.historyIdx]
		} else {
			m.historyIdx = -1
			m.input = m.historyDraft
		}
		m.cursor = len([]rune(m.input))
		return m, nil

	case "backspace":
		m.backspaceAtCursor()
		return m, nil

	case "delete":
		m.deleteAtCursor()
		return m, nil

	case "left":
		if m.cursor > 0 {
			m.cursor--
		}
		return m, nil

	case "right":
		if m.cursor < len([]rune(m.input)) {
			m.cursor++
		}
		return m, nil

	case "home", "ctrl+a":
		m.cursor = 0
		return m, nil

	case "end", "ctrl+e":
		m.cursor = len([]rune(m.input))
		return m, nil

	default:
		if len(msg.Runes) > 0 {
			m.insertAtCursor(string(msg.Runes))
		}
		return m, nil
	}
}

func (m *model) slashMenuActive() bool {
	if m.status != engine.StateIdle || m.slashDismissed || m.historyIdx != -1 {
		return false
	}
	if m.pendingApproval != nil || m.showModelPicker || m.showSessionPicker || m.showRewindPicker || m.showThemePicker || m.showHelp {
		return false
	}
	if !strings.HasPrefix(m.input, "/") || strings.Contains(m.input, "\n") || strings.Contains(m.input, " ") {
		return false
	}
	return len(m.slashSuggestions()) > 0
}

func (m *model) slashSuggestions() []slash.CommandSpec {
	if !strings.HasPrefix(m.input, "/") || strings.Contains(m.input, "\n") || strings.Contains(m.input, " ") {
		return nil
	}
	query := strings.ToLower(strings.TrimSpace(m.input))
	catalog := slash.Catalog()

	if query == "/" {
		byName := make(map[string]slash.CommandSpec, len(catalog))
		for _, spec := range catalog {
			byName[spec.Name] = spec
		}
		ordered := make([]slash.CommandSpec, 0, len(catalog))
		seen := make(map[string]bool, len(catalog))
		for _, name := range preferredSlashOrder {
			if spec, ok := byName[name]; ok {
				ordered = append(ordered, spec)
				seen[name] = true
			}
		}
		for _, spec := range catalog {
			if !seen[spec.Name] {
				ordered = append(ordered, spec)
			}
		}
		return ordered
	}

	prefixMatches := make([]slash.CommandSpec, 0, len(catalog))
	nameSubMatches := make([]slash.CommandSpec, 0, len(catalog))
	descMatches := make([]slash.CommandSpec, 0, len(catalog))
	needle := strings.TrimPrefix(query, "/")
	for _, spec := range catalog {
		lowerName := strings.ToLower(spec.Name)
		if strings.HasPrefix(lowerName, query) {
			prefixMatches = append(prefixMatches, spec)
		} else if needle != "" && strings.Contains(lowerName, needle) {
			nameSubMatches = append(nameSubMatches, spec)
		} else if needle != "" && strings.Contains(strings.ToLower(spec.Description), needle) {
			descMatches = append(descMatches, spec)
		}
	}
	if len(prefixMatches) > 0 {
		return prefixMatches
	}
	if len(nameSubMatches) > 0 {
		return nameSubMatches
	}
	return descMatches
}

func (m *model) acceptSlashCompletion(trailingSpace bool) {
	matches := m.slashSuggestions()
	if len(matches) == 0 {
		return
	}
	idx := clampInt(m.slashCursor, 0, len(matches)-1)
	completed := matches[idx].Name
	if trailingSpace {
		completed += " "
	}
	m.input = completed
	m.cursor = len([]rune(m.input))
	m.slashCursor = 0
	m.slashDismissed = !trailingSpace
}

func (m *model) resolveApproval(decision ApprovalDecision) {
	if m.pendingApproval == nil {
		return
	}
	req := m.pendingApproval
	m.lastApprovalDecision = decision
	if req.replyCh != nil {
		select {
		case req.replyCh <- decision:
		default:
		}
	}

	var msgText string
	switch decision {
	case ApprovalApprove:
		msgText = fmt.Sprintf("Approved %s edit on %s.", req.toolName, req.filePath)
	case ApprovalReject:
		msgText = fmt.Sprintf("Rejected %s edit on %s.", req.toolName, req.filePath)
	case ApprovalAlwaysAllow:
		msgText = fmt.Sprintf("Approved and enabled session auto-allow for %s.", req.toolName)
	}
	m.messages = append(m.messages, uiRenderable{
		role:    engine.RoleSystem,
		name:    "Approval",
		content: msgText,
		ts:      m.now(),
	})
	m.pendingApproval = nil
	m.syncScroll()
}

func (m *model) insertAtCursor(s string) {
	runes := []rune(m.input)
	if m.cursor < 0 {
		m.cursor = 0
	}
	if m.cursor > len(runes) {
		m.cursor = len(runes)
	}
	ins := []rune(s)
	next := make([]rune, 0, len(runes)+len(ins))
	next = append(next, runes[:m.cursor]...)
	next = append(next, ins...)
	next = append(next, runes[m.cursor:]...)
	m.input = string(next)
	m.cursor += len(ins)
	m.historyIdx = -1
	m.slashDismissed = false
	m.slashCursor = 0
}

func (m *model) backspaceAtCursor() {
	runes := []rune(m.input)
	if m.cursor <= 0 || len(runes) == 0 {
		m.cursor = 0
		return
	}
	if m.cursor > len(runes) {
		m.cursor = len(runes)
	}
	next := append(runes[:m.cursor-1], runes[m.cursor:]...)
	m.input = string(next)
	m.cursor--
	m.historyIdx = -1
	m.slashDismissed = false
	m.slashCursor = 0
}

func (m *model) deleteAtCursor() {
	runes := []rune(m.input)
	if m.cursor < 0 {
		m.cursor = 0
	}
	if m.cursor >= len(runes) {
		return
	}
	next := append(runes[:m.cursor], runes[m.cursor+1:]...)
	m.input = string(next)
	m.historyIdx = -1
	m.slashDismissed = false
	m.slashCursor = 0
}

func (m *model) slash() *slash.Handler {
	if m.slashHandler == nil {
		m.slashHandler = newSlashHandler(m.sess, nil, true)
	}
	return m.slashHandler
}

func (m *model) handleInput(text string) (tea.Model, tea.Cmd) {
	trimmed := strings.TrimSpace(text)
	if res := m.slash().Execute(m.ctx, trimmed); res.Handled {
		if res.Err != nil {
			m.err = res.Err
			return m, nil
		}
		m.err = nil
		m.activeTheme = ui.ActiveThemeName()

		switch res.Action {
		case slash.ActionExit:
			m.quitting = true
			return m, tea.Quit

		case slash.ActionClear:
			if m.sess != nil {
				m.turnStartMsgIdx = 0
			}
			m.messages = make([]uiRenderable, 0)
			m.streamingText = ""
			m.scrollOffset = 0
			m.autoScroll = true
			m.statusNotice = ""
			return m, nil

		case slash.ActionHelp:
			m.showHelp = true
			return m, nil

		case slash.ActionCopy:
			m.copyLastAssistantResponse(res.ActionArg)
			return m, nil

		case slash.ActionExport:
			m.exportTranscript(res.ActionArg)
			return m, nil

		case slash.ActionPickModel:
			return m.openModelPicker()

		case slash.ActionPickSession:
			return m.openSessionPicker()

		case slash.ActionOpenThemePicker:
			m.showThemePicker = true
			m.themeCursor = 0
			options := slash.SupportedThemes()
			for i, opt := range options {
				if opt == m.activeTheme {
					m.themeCursor = i
					break
				}
			}
			return m, nil

		case slash.ActionOpenRewindPicker:
			m.checkpoints = slash.LoadCheckpoints(m.slash().Sess)
			m.rewindCursor = 0
			m.showRewindPicker = true
			return m, nil

		case slash.ActionToggleSwarm:
			switch res.ActionArg {
			case "on":
				m.showSwarm = true
			case "off":
				m.showSwarm = false
			default:
				m.showSwarm = !m.showSwarm
			}
			m.syncScroll()
			if m.showSwarm && hasRunningSubagents() {
				return m, tickCmd()
			}
			return m, nil

		case slash.ActionReloadSession:
			if m.sess != nil {
				m.reloadSessionMessages()
				m.syncScroll()
			}
			return m, nil

		case slash.ActionRefreshGit:
			if res.Output != "" {
				title := res.Title
				if title == "" {
					title = "System Directive"
				}
				m.messages = append(m.messages, uiRenderable{
					role:    engine.RoleSystem,
					name:    title,
					content: res.Output,
					ts:      m.now(),
				})
				m.syncScroll()
			}
			return m, refreshGitStatusCmd(m.cwd())
		}

		if res.Prompt != "" {
			text = res.Prompt
		} else {
			if res.Output != "" {
				title := res.Title
				if title == "" {
					title = "System"
				}
				m.messages = append(m.messages, uiRenderable{
					role:    engine.RoleSystem,
					name:    title,
					content: res.Output,
					ts:      m.now(),
				})
				m.syncScroll()
			}
			return m, nil
		}
	}

	if m.sess == nil {
		m.err = fmt.Errorf("session is not initialized")
		return m, nil
	}
	m.err = nil
	m.statusNotice = ""
	m.messages = append(m.messages, uiRenderable{
		role:    engine.RoleUser,
		content: text,
		ts:      m.now(),
	})
	m.turnStartMsgIdx = len(m.sess.GetMessages())
	m.streamingText = ""
	m.turnStartedAt = m.now()
	m.firstTokenAt = time.Time{}
	m.liveToolCount = 0
	m.status = engine.StateThinking
	m.autoScroll = true
	m.syncScroll()
	if m.turnCancel != nil {
		m.turnCancel()
	}
	baseCtx := m.ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	turnCtx, cancel := context.WithCancel(baseCtx)
	m.turnCancel = cancel
	m.turnGen++
	gen := m.turnGen
	go m.executeTurn(turnCtx, gen, text)
	return m, tickCmd()
}
