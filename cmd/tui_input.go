package cmd

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	mgctx "github.com/CmfH009/microgravity/internal/context"
	"github.com/CmfH009/microgravity/internal/engine"
	"github.com/CmfH009/microgravity/internal/slash"
	"github.com/CmfH009/microgravity/internal/ui"
	"github.com/CmfH009/microgravity/internal/vision"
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
	"/btw":      true,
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
		if m.pendingAskUser != nil && m.pendingAskUser.replyCh != nil {
			select {
			case m.pendingAskUser.replyCh <- m.pendingAskUser.defaultVal:
			default:
			}
			m.pendingAskUser = nil
		}
		m.quitting = true
		return m, tea.Quit
	}

	// 1. Active modal overlays take precedence.
	if m.pendingApproval != nil {
		return m.handleApprovalKey(key)
	}
	if m.pendingAskUser != nil {
		return m.handleAskUserKey(msg)
	}
	if m.btwModal != nil {
		return m.handleBtwKey(key)
	}
	if m.showTaskDrawer {
		return m.handleTaskDrawerKey(key)
	}
	if m.modelPicker.Open {
		return m.handleModelPickerKey(msg)
	}
	if m.sessionPicker.Open {
		return m.handleSessionPickerKey(msg)
	}
	if m.rewindPicker.Open {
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

	// 5. Live /slash and @file autocomplete popup navigation.
	if m.slashMenuActive() {
		if next, cmd, handled := m.handleSlashMenuKey(key); handled {
			return next, cmd
		}
	}
	if m.atMenuActive() {
		if next, cmd, handled := m.handleAtMenuKey(key); handled {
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
	case "ctrl+b":
		m.showTaskDrawer = !m.showTaskDrawer
		m.taskCursor = 0
		return m, nil, true
	case "shift+tab":
		m.cycleSessionMode()
		return m, nil, true
	case "alt+e":
		if m.status == engine.StateIdle && m.planPendingExec {
			next, cmd := m.approveAndExecutePlan()
			return next, cmd, true
		}
		return m, nil, true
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
		m.helpScroll = 0
		return m, nil, true
	case "tab":
		if m.status == engine.StateIdle && m.slashMenuActive() {
			m.acceptSlashCompletion(false)
			return m, nil, true
		}
		if m.status == engine.StateIdle && m.atMenuActive() {
			m.acceptAtCompletion()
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
		if text == "" && len(m.pendingImages) == 0 {
			return m, nil
		}
		m.input = ""
		m.cursor = 0
		m.historyIdx = -1
		m.historyDraft = ""
		m.slashCursor = 0
		m.slashDismissed = false
		m.atCursor = 0
		m.atDismissed = false
		if text == "" && len(m.pendingImages) > 0 {
			text = "Please inspect the attached image(s)."
		}
		if len(m.inputHistory) == 0 || m.inputHistory[len(m.inputHistory)-1] != text {
			m.inputHistory = append(m.inputHistory, text)
		}
		return m.handleInput(text)

	case "ctrl+v":
		m.attachClipboardImage()
		return m, nil

	case "ctrl+w":
		m.deletePrevWordAtCursor()
		return m, nil

	case "ctrl+k":
		m.killToEndOfLineAtCursor()
		return m, nil

	case "up":
		if m.moveComposerCursorVertical(-1) {
			return m, nil
		}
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
		if m.moveComposerCursorVertical(1) {
			return m, nil
		}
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
	if m.pendingApproval != nil || m.pendingAskUser != nil || m.btwModal != nil || m.showTaskDrawer ||
		m.modelPicker.Open || m.sessionPicker.Open || m.rewindPicker.Open || m.showThemePicker || m.showHelp {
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
	m.atDismissed = false
	m.atCursor = 0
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
	m.atDismissed = false
	m.atCursor = 0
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
	m.atDismissed = false
	m.atCursor = 0
}

func (m *model) deletePrevWordAtCursor() {
	runes := []rune(m.input)
	cur := clampInt(m.cursor, 0, len(runes))
	if cur == 0 {
		return
	}
	pos := cur
	for pos > 0 && (runes[pos-1] == ' ' || runes[pos-1] == '\t' || runes[pos-1] == '\n') {
		pos--
	}
	for pos > 0 && runes[pos-1] != ' ' && runes[pos-1] != '\t' && runes[pos-1] != '\n' {
		pos--
	}
	next := append(runes[:pos], runes[cur:]...)
	m.input = string(next)
	m.cursor = pos
	m.historyIdx = -1
	m.slashDismissed = false
	m.atDismissed = false
}

func (m *model) killToEndOfLineAtCursor() {
	runes := []rune(m.input)
	cur := clampInt(m.cursor, 0, len(runes))
	if cur >= len(runes) {
		return
	}
	end := cur
	for end < len(runes) && runes[end] != '\n' {
		end++
	}
	if end == cur && runes[cur] == '\n' {
		end = cur + 1
	}
	next := append(runes[:cur], runes[end:]...)
	m.input = string(next)
	m.historyIdx = -1
}

// moveComposerCursorVertical moves the cursor up (delta=-1) or down (delta=+1)
// within multi-line composer input, returning false when already at the top/bottom
// line so Up/Down can fall back to prompt history.
func (m *model) moveComposerCursorVertical(delta int) bool {
	if !strings.Contains(m.input, "\n") {
		return false
	}
	runes := []rune(m.input)
	cur := clampInt(m.cursor, 0, len(runes))

	type lineSpan struct{ start, end int }
	var lines []lineSpan
	lineStart := 0
	for i, r := range runes {
		if r == '\n' {
			lines = append(lines, lineSpan{start: lineStart, end: i})
			lineStart = i + 1
		}
	}
	lines = append(lines, lineSpan{start: lineStart, end: len(runes)})

	curLine := 0
	curCol := 0
	for i, sp := range lines {
		if cur >= sp.start && cur <= sp.end {
			curLine = i
			curCol = cur - sp.start
			break
		}
	}

	targetLine := curLine + delta
	if targetLine < 0 || targetLine >= len(lines) {
		return false
	}
	target := lines[targetLine]
	lineLen := target.end - target.start
	if curCol > lineLen {
		curCol = lineLen
	}
	m.cursor = target.start + curCol
	return true
}

func (m *model) atTokenAtCursor() (start, end int, query string, ok bool) {
	runes := []rune(m.input)
	cur := clampInt(m.cursor, 0, len(runes))
	for i := cur - 1; i >= 0; i-- {
		r := runes[i]
		if r == '@' {
			if i == 0 || runes[i-1] == ' ' || runes[i-1] == '\t' || runes[i-1] == '\n' {
				return i, cur, string(runes[i+1 : cur]), true
			}
			return 0, 0, "", false
		}
		if r == ' ' || r == '\t' || r == '\n' {
			return 0, 0, "", false
		}
	}
	return 0, 0, "", false
}

func (m *model) atMenuActive() bool {
	if m.status != engine.StateIdle || m.atDismissed || m.historyIdx != -1 {
		return false
	}
	if m.pendingApproval != nil || m.pendingAskUser != nil || m.btwModal != nil || m.showTaskDrawer ||
		m.modelPicker.Open || m.sessionPicker.Open || m.rewindPicker.Open || m.showThemePicker || m.showHelp {
		return false
	}
	_, _, _, ok := m.atTokenAtCursor()
	if !ok {
		return false
	}
	return len(m.atSuggestions()) > 0
}

func (m *model) atSuggestions() []mgctx.FileEntry {
	_, _, query, ok := m.atTokenAtCursor()
	if !ok {
		return nil
	}
	if m.fileIndex == nil {
		if idx, err := mgctx.BuildFileIndex(m.cwd(), 5000); err == nil {
			m.fileIndex = idx
		}
	}
	if m.fileIndex == nil {
		return nil
	}
	return m.fileIndex.Search(query, 8)
}

func (m *model) handleAtMenuKey(key string) (tea.Model, tea.Cmd, bool) {
	matches := m.atSuggestions()
	switch key {
	case "esc":
		m.atDismissed = true
		return m, nil, true
	case "up":
		if m.atCursor > 0 {
			m.atCursor--
		} else if len(matches) > 0 {
			m.atCursor = len(matches) - 1
		}
		return m, nil, true
	case "down":
		if m.atCursor < len(matches)-1 {
			m.atCursor++
		} else {
			m.atCursor = 0
		}
		return m, nil, true
	case "enter", "tab":
		if len(matches) > 0 {
			m.acceptAtCompletion()
			return m, nil, true
		}
	}
	return m, nil, false
}

func (m *model) acceptAtCompletion() {
	start, end, _, ok := m.atTokenAtCursor()
	if !ok {
		return
	}
	matches := m.atSuggestions()
	if len(matches) == 0 {
		return
	}
	idx := clampInt(m.atCursor, 0, len(matches)-1)
	chosen := "@" + matches[idx].Path + " "
	runes := []rune(m.input)
	ins := []rune(chosen)
	next := make([]rune, 0, len(runes)-(end-start)+len(ins))
	next = append(next, runes[:start]...)
	next = append(next, ins...)
	next = append(next, runes[end:]...)
	m.input = string(next)
	m.cursor = start + len(ins)
	m.atCursor = 0
	m.atDismissed = true
}

func (m *model) slashArgHint() string {
	if !strings.HasPrefix(m.input, "/") || strings.Contains(m.input, "\n") {
		return ""
	}
	idx := strings.IndexByte(m.input, ' ')
	if idx == -1 {
		return ""
	}
	cmdWord := strings.ToLower(strings.TrimSpace(m.input[:idx]))
	for _, spec := range slash.Catalog() {
		if spec.Name == cmdWord {
			return fmt.Sprintf("%s — %s", spec.Name, spec.Description)
		}
	}
	return ""
}

func (m *model) cycleSessionMode() {
	modes := []string{"default", "plan", "accept-edits"}
	cur := strings.ToLower(strings.TrimSpace(m.sessionMode))
	nextMode := modes[0]
	for i, mode := range modes {
		if mode == cur {
			nextMode = modes[(i+1)%len(modes)]
			break
		}
	}
	m.sessionMode = nextMode
	if nextMode != "plan" {
		m.planPendingExec = false
	}
	if m.sess != nil {
		m.slash().Sess.SetMode(nextMode)
	}
	m.statusNotice = fmt.Sprintf("Mode: %s", nextMode)
}

func (m *model) approveAndExecutePlan() (tea.Model, tea.Cmd) {
	m.planPendingExec = false
	m.sessionMode = "default"
	if m.sess != nil {
		m.slash().Sess.SetMode("default")
	}
	m.statusNotice = "Plan approved — executing"
	return m.handleInput("Proceed and execute the approved plan above.")
}

func (m *model) attachClipboardImage() {
	imgPath, err := vision.ReadClipboardImage(m.ctx, "")
	if err != nil {
		m.statusNotice = "Clipboard: no image found"
		return
	}
	m.pendingImages = append(m.pendingImages, imgPath)
	m.statusNotice = fmt.Sprintf("Attached clipboard image #%d", len(m.pendingImages))
}

func (m *model) slash() *slash.Handler {
	if m.slashHandler == nil {
		m.slashHandler = newSlashHandler(m.sess, nil, true)
		wireSlashSessionHooks(m.slashHandler, m.sess)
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
			m.rewindPicker.Checkpoints = slash.LoadCheckpoints(m.slash().Sess)
			m.rewindPicker.Cursor = 0
			m.rewindPicker.Open = true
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

		case slash.ActionShowBtwModal:
			m.btwModal = &btwModalState{
				question: res.ActionArg,
				answer:   res.Output,
			}
			return m, nil

		case slash.ActionPickSkill:
			if res.Output != "" {
				m.messages = append(m.messages, uiRenderable{
					role:    engine.RoleSystem,
					name:    res.Title,
					content: res.Output,
					ts:      m.now(),
				})
				m.syncScroll()
			}
			return m, nil

		case slash.ActionPaste:
			if imgPath, err := vision.ReadClipboardImage(m.ctx, ""); err == nil && imgPath != "" {
				m.pendingImages = append(m.pendingImages, imgPath)
				m.statusNotice = fmt.Sprintf("Attached clipboard image #%d", len(m.pendingImages))
			} else {
				m.statusNotice = "Use Alt+Enter / Ctrl+J for multiline, or copy an image then Ctrl+V"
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

		case slash.ActionRefreshLocalModels:
			if res.Output != "" {
				title := res.Title
				if title == "" {
					title = "Magnitude"
				}
				m.messages = append(m.messages, uiRenderable{
					role:    engine.RoleSystem,
					name:    title,
					content: res.Output,
					ts:      m.now(),
				})
				m.syncScroll()
			}
			m.statusNotice = "Refreshing Local Discovery..."
			return m, m.refreshLocalModelsCmd()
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
	m.planPendingExec = false
	images := append([]string(nil), m.pendingImages...)
	m.pendingImages = nil
	m.messages = append(m.messages, uiRenderable{
		role:    engine.RoleUser,
		content: text,
		ts:      m.now(),
	})
	m.turnStartMsgIdx = len(m.sess.GetMessages())
	m.streamingText = ""
	m.streamingThought = ""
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
	go m.executeTurn(turnCtx, gen, text, images)
	return m, tickCmd()
}
