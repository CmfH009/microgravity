package cmd

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/CmfH009/microgravity/internal/config"
	"github.com/CmfH009/microgravity/internal/engine"
	"github.com/CmfH009/microgravity/internal/router"
	"github.com/CmfH009/microgravity/internal/sessions"
	"github.com/CmfH009/microgravity/internal/slash"
	"github.com/CmfH009/microgravity/internal/subagent"
	"github.com/CmfH009/microgravity/internal/tasks"
	"github.com/CmfH009/microgravity/internal/ui"
)

// applyFilterListKey updates cursor/filter state for searchable picker overlays.
// Returns true when the key was handled by navigation or filter editing.
func applyFilterListKey(key string, runes []rune, filter *string, cursor *int, count int) bool {
	switch key {
	case "up", "ctrl+p":
		if *cursor > 0 {
			*cursor--
		}
		return true
	case "down", "ctrl+n":
		if *cursor < count-1 {
			*cursor++
		}
		return true
	case "backspace":
		r := []rune(*filter)
		if len(r) > 0 {
			*filter = string(r[:len(r)-1])
			*cursor = 0
		}
		return true
	case "ctrl+u":
		*filter = ""
		*cursor = 0
		return true
	default:
		if len(runes) > 0 {
			*filter += string(runes)
			*cursor = 0
			return true
		}
		return false
	}
}

func (m *model) handleApprovalKey(key string) (tea.Model, tea.Cmd) {
	switch key {
	case "a":
		m.approvalModal.Scroll = 0
		m.resolveApproval(ApprovalApprove)
	case "r", "esc":
		m.approvalModal.Scroll = 0
		m.resolveApproval(ApprovalReject)
	case "A":
		if m.alwaysAllowTools == nil {
			m.alwaysAllowTools = make(map[string]bool)
		}
		m.alwaysAllowTools[m.pendingApproval.toolName] = true
		m.approvalModal.Scroll = 0
		m.resolveApproval(ApprovalAlwaysAllow)
	case "up", "k":
		if m.approvalModal.Scroll > 0 {
			m.approvalModal.Scroll--
		}
	case "down", "j":
		m.approvalModal.Scroll++
	case "pgup":
		m.approvalModal.Scroll = maxInt(0, m.approvalModal.Scroll-10)
	case "pgdown":
		m.approvalModal.Scroll += 10
	}
	return m, nil
}

func (m *model) openModelPicker() (tea.Model, tea.Cmd) {
	m.modelPicker.Open = true
	m.sessionPicker.Open = false
	m.modelPicker.Filter = ""
	m.modelPicker.Cursor = 0
	activeID := m.activeModelName()
	for i, dm := range m.discoveredLocal.Models {
		if strings.EqualFold(dm.ID, activeID) {
			m.modelPicker.Cursor = i
			break
		}
	}
	return m, m.refreshLocalModelsCmd()
}

func (m *model) handleModelPickerKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	filtered := m.filteredLocalModels()
	switch key {
	case "esc":
		m.modelPicker.Open = false
		m.modelPicker.Filter = ""
		return m, nil
	case "ctrl+r":
		return m, m.refreshLocalModelsCmd()
	case "enter":
		return m.applySelectedLocalModel()
	default:
		applyFilterListKey(key, msg.Runes, &m.modelPicker.Filter, &m.modelPicker.Cursor, len(filtered))
		return m, nil
	}
}

func (m *model) filteredLocalModels() []router.DiscoveredModel {
	all := m.discoveredLocal.Models
	if len(all) == 0 {
		return nil
	}
	query := strings.ToLower(strings.TrimSpace(m.modelPicker.Filter))
	if query == "" {
		return all
	}
	terms := strings.Fields(query)
	out := make([]router.DiscoveredModel, 0, len(all))
	for _, dm := range all {
		haystack := strings.ToLower(strings.Join([]string{
			shortDisplayForDiscovered(dm),
			dm.Name,
			dm.ID,
			dm.Backend,
			formatBackendTag(dm.Backend),
		}, " "))
		matched := true
		for _, term := range terms {
			if !strings.Contains(haystack, term) {
				matched = false
				break
			}
		}
		if matched {
			out = append(out, dm)
		}
	}
	return out
}

func (m *model) applySelectedLocalModel() (tea.Model, tea.Cmd) {
	filtered := m.filteredLocalModels()
	m.modelPicker.Open = false
	m.modelPicker.Filter = ""
	if len(filtered) == 0 {
		return m, nil
	}
	idx := clampInt(m.modelPicker.Cursor, 0, len(filtered)-1)
	chosen := filtered[idx]

	if m.sess != nil {
		m.sess.SwitchLocalModel(chosen)
	}
	if chosen.Provider == router.ProviderOpenAI && strings.TrimSpace(chosen.BaseURL) != "" {
		_ = config.SetLocalModelSelection(chosen.ID, chosen.BaseURL, chosen.ID)
	} else {
		_ = config.SetLocalModelSelection(chosen.ID, "", "")
	}

	m.err = nil
	m.activeBackend = formatBackendTag(chosen.Backend)
	shortName := shortDisplayForDiscovered(chosen)
	notice := fmt.Sprintf("Switched to %s [%s]", shortName, m.activeBackend)
	m.statusNotice = notice
	if len(m.messages) > 0 {
		m.messages = append(m.messages, uiRenderable{
			role:    engine.RoleSystem,
			name:    "Model",
			content: notice,
			ts:      m.now(),
		})
	}
	m.syncScroll()
	return m, nil
}

func (m *model) renderModelPicker(width, height int) string {
	boxW := minInt(maxInt(52, width-4), 96)
	innerW := maxInt(36, boxW-6)

	all := m.discoveredLocal.Models
	filtered := m.filteredLocalModels()
	activeID := m.activeModelName()

	var sb strings.Builder
	title := lipStyle(ui.RolePrimary).Bold(true).Render("◆ LOCAL MODELS")
	countBadge := lipStyle(ui.RoleTextMuted).Render(fmt.Sprintf("(%d/%d)", len(filtered), len(all)))
	var magBadge string
	if !m.localModelsLoaded {
		magBadge = lipStyle(ui.RoleTextMuted).Render("Magnitude: scanning...")
	} else if magCount := m.discoveredLocal.BackendCounts["magnitude"]; magCount > 0 {
		magBadge = lipStyle(ui.RoleSuccess).Render(fmt.Sprintf("● Magnitude: online (%d)", magCount))
	} else {
		magBadge = lipStyle(ui.RoleTextMuted).Render("○ Magnitude: offline (/magnitude start)")
	}
	sb.WriteString(title + "  " + countBadge + "  " + magBadge + "\n")

	filterDisplay := lipStyle(ui.RoleText).Render(m.modelPicker.Filter) + lipgloss.NewStyle().Reverse(true).Render(" ")
	if m.modelPicker.Filter == "" {
		filterDisplay = lipgloss.NewStyle().Reverse(true).Render(" ") + lipStyle(ui.RoleTextMuted).Render("type to filter by name or engine (ollama, magnitude, nvme)...")
	}
	sb.WriteString(lipStyle(ui.RolePrimary).Bold(true).Render("› ") + filterDisplay + "\n")
	sb.WriteString(lipStyle(ui.RoleSeparator).Render(strings.Repeat("─", innerW)) + "\n")

	if len(all) == 0 && !m.localModelsLoaded {
		sb.WriteString(lipStyle(ui.RoleTextMuted).Render("Scanning Ollama, Magnitude, llama.cpp NVMe, and LM Studio...") + "\n")
	} else if len(filtered) == 0 {
		if len(all) == 0 {
			sb.WriteString(lipStyle(ui.RoleTextMuted).Render("No running local model servers detected. Start Ollama or Magnitude, then press Ctrl+R.") + "\n")
		} else {
			sb.WriteString(lipStyle(ui.RoleTextMuted).Render(fmt.Sprintf("No local models match %q.", m.modelPicker.Filter)) + "\n")
		}
	} else {
		maxVisible := maxInt(4, minInt(12, height-9))
		cursor := clampInt(m.modelPicker.Cursor, 0, len(filtered)-1)
		start := 0
		if cursor >= maxVisible {
			start = cursor - maxVisible + 1
		}
		end := minInt(len(filtered), start+maxVisible)

		for i := start; i < end; i++ {
			dm := filtered[i]
			prefix := "  "
			nameStyle := lipStyle(ui.RoleText)
			if i == cursor {
				prefix = lipStyle(ui.RolePrimary).Bold(true).Render("› ")
				nameStyle = lipStyle(ui.RolePrimary).Bold(true)
			}

			tag := formatBackendTag(dm.Backend)
			tagPill := lipStyle(ui.RoleTextMuted).Render(fmt.Sprintf("[%-9s]", tag))
			shortName := shortDisplayForDiscovered(dm)
			activeMark := ""
			if strings.EqualFold(dm.ID, activeID) {
				activeMark = "  " + lipStyle(ui.RoleSuccess).Bold(true).Render("● active")
			}

			availNameW := maxInt(16, innerW-26)
			sb.WriteString(prefix + tagPill + " " + nameStyle.Render(truncateRunes(shortName, availNameW)) + activeMark + "\n")
		}
		if len(filtered) > maxVisible {
			sb.WriteString(lipStyle(ui.RoleTextMuted).Render(fmt.Sprintf("  showing %d-%d of %d", start+1, end, len(filtered))) + "\n")
		}
	}

	sb.WriteString(lipStyle(ui.RoleSeparator).Render(strings.Repeat("─", innerW)) + "\n")
	sb.WriteString(lipStyle(ui.RoleTextMuted).Render(truncateRunes("[↑/↓] select  [Type] filter  [Enter] switch  [Ctrl+R] rescan  [Esc] cancel", innerW)))

	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(ui.RoleColor(ui.RolePrimary)).
		Padding(1, 2).
		Width(boxW).
		Render(sb.String())
}

func (m *model) openSessionPicker() (tea.Model, tea.Cmd) {
	m.sessionPicker.Open = true
	m.modelPicker.Open = false
	m.sessionPicker.Filter = ""
	m.sessionPicker.Cursor = 0

	var list []sessions.SessionInfo
	if m.listSessionsFn != nil {
		if loaded, err := m.listSessionsFn(); err == nil {
			list = loaded
		}
	}
	active := m.activeSessionName()
	foundActive := false
	for _, s := range list {
		if strings.EqualFold(s.Name, active) {
			foundActive = true
			break
		}
	}
	if !foundActive {
		list = append(list, sessions.SessionInfo{
			Name:    active,
			ModTime: m.now(),
		})
	}
	sort.SliceStable(list, func(i, j int) bool {
		if !list[i].ModTime.Equal(list[j].ModTime) {
			return list[i].ModTime.After(list[j].ModTime)
		}
		return list[i].Name < list[j].Name
	})
	m.sessionPicker.List = list
	for i, s := range m.sessionPicker.List {
		if strings.EqualFold(s.Name, active) {
			m.sessionPicker.Cursor = i
			break
		}
	}
	return m, nil
}

func (m *model) handleSessionPickerKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	filtered := m.filteredSessions()
	switch key {
	case "esc":
		m.sessionPicker.Open = false
		m.sessionPicker.Filter = ""
		return m, nil
	case "enter":
		return m.applySelectedSession()
	default:
		applyFilterListKey(key, msg.Runes, &m.sessionPicker.Filter, &m.sessionPicker.Cursor, len(filtered))
		return m, nil
	}
}

func (m *model) filteredSessions() []sessions.SessionInfo {
	q := strings.ToLower(strings.TrimSpace(m.sessionPicker.Filter))
	if q == "" {
		return m.sessionPicker.List
	}
	out := make([]sessions.SessionInfo, 0, len(m.sessionPicker.List))
	for _, s := range m.sessionPicker.List {
		hay := strings.ToLower(s.Name + " " + s.Snippet)
		if strings.Contains(hay, q) {
			out = append(out, s)
		}
	}
	return out
}

func sanitizeSessionNameInput(raw string) string {
	clean := strings.TrimSpace(raw)
	clean = strings.ReplaceAll(clean, " ", "-")
	clean = strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			return r
		}
		return -1
	}, clean)
	return clean
}

func (m *model) applySelectedSession() (tea.Model, tea.Cmd) {
	filtered := m.filteredSessions()
	rawFilter := strings.TrimSpace(m.sessionPicker.Filter)
	m.sessionPicker.Open = false
	m.sessionPicker.Filter = ""

	target := ""
	if len(filtered) > 0 {
		idx := clampInt(m.sessionPicker.Cursor, 0, len(filtered)-1)
		target = filtered[idx].Name
	} else if sanitized := sanitizeSessionNameInput(rawFilter); sanitized != "" {
		target = sanitized
	}
	if target == "" {
		return m, nil
	}

	if m.sess != nil {
		if err := m.slash().Sess.SwitchSession(target); err != nil {
			m.err = err
			return m, nil
		}
		m.reloadSessionMessages()
	}
	m.err = nil
	m.statusNotice = fmt.Sprintf("Switched to session %s", target)
	m.scrollOffset = 0
	m.autoScroll = true
	m.syncScroll()
	return m, nil
}

func (m *model) renderSessionPicker(width, height int) string {
	boxW := minInt(maxInt(52, width-4), 92)
	innerW := maxInt(36, boxW-6)

	all := m.sessionPicker.List
	filtered := m.filteredSessions()
	active := m.activeSessionName()

	var sb strings.Builder
	title := lipStyle(ui.RolePrimary).Bold(true).Render("◆ SESSIONS")
	countBadge := lipStyle(ui.RoleTextMuted).Render(fmt.Sprintf("(%d/%d)", len(filtered), len(all)))
	sb.WriteString(title + "  " + countBadge + "\n")

	filterDisplay := lipStyle(ui.RoleText).Render(m.sessionPicker.Filter) + lipgloss.NewStyle().Reverse(true).Render(" ")
	if m.sessionPicker.Filter == "" {
		filterDisplay = lipgloss.NewStyle().Reverse(true).Render(" ") + lipStyle(ui.RoleTextMuted).Render("filter sessions or type a new name to create...")
	}
	sb.WriteString(lipStyle(ui.RolePrimary).Bold(true).Render("› ") + filterDisplay + "\n")
	sb.WriteString(lipStyle(ui.RoleSeparator).Render(strings.Repeat("─", innerW)) + "\n")

	if len(filtered) == 0 {
		if newName := sanitizeSessionNameInput(m.sessionPicker.Filter); newName != "" {
			sb.WriteString(lipStyle(ui.RolePrimary).Bold(true).Render("› + ") +
				lipStyle(ui.RoleText).Bold(true).Render("Create & switch to "+newName) + "\n")
		} else {
			sb.WriteString(lipStyle(ui.RoleTextMuted).Render("No matching sessions. Type a name to create one.") + "\n")
		}
	} else {
		maxVisible := maxInt(4, minInt(12, height-9))
		cursor := clampInt(m.sessionPicker.Cursor, 0, len(filtered)-1)
		start := 0
		if cursor >= maxVisible {
			start = cursor - maxVisible + 1
		}
		end := minInt(len(filtered), start+maxVisible)

		for i := start; i < end; i++ {
			s := filtered[i]
			prefix := "  "
			nameStyle := lipStyle(ui.RoleText)
			if i == cursor {
				prefix = lipStyle(ui.RolePrimary).Bold(true).Render("› ")
				nameStyle = lipStyle(ui.RolePrimary).Bold(true)
			}
			activeMark := "  "
			if strings.EqualFold(s.Name, active) {
				activeMark = lipStyle(ui.RoleSuccess).Bold(true).Render("● ")
			}
			meta := ""
			if s.Size > 0 {
				meta = fmt.Sprintf("  %.1f KB", float64(s.Size)/1024.0)
			}
			snippet := ""
			if s.Snippet != "" {
				snippet = "  " + truncateRunes(s.Snippet, maxInt(12, innerW-len(s.Name)-len(meta)-12))
			}
			sb.WriteString(prefix + activeMark + nameStyle.Render(truncateRunes(s.Name, 28)) +
				lipStyle(ui.RoleTextMuted).Render(meta+snippet) + "\n")
		}
	}

	sb.WriteString(lipStyle(ui.RoleSeparator).Render(strings.Repeat("─", innerW)) + "\n")
	sb.WriteString(lipStyle(ui.RoleTextMuted).Render("↑/↓ select · Enter switch/create · Esc close"))

	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(ui.RoleColor(ui.RolePrimary)).
		Padding(1, 2).
		Width(boxW).
		Render(sb.String())
}

func (m *model) handleRewindPickerKey(key string) (tea.Model, tea.Cmd) {
	switch key {
	case "esc", "q":
		m.rewindPicker.Open = false
		return m, nil
	case "up", "k":
		if m.rewindPicker.Cursor > 0 {
			m.rewindPicker.Cursor--
		}
		return m, nil
	case "down", "j":
		if m.rewindPicker.Cursor < len(m.rewindPicker.Checkpoints)-1 {
			m.rewindPicker.Cursor++
		}
		return m, nil
	case "enter":
		return m.applySelectedCheckpoint()
	default:
		return m, nil
	}
}

func (m *model) applySelectedCheckpoint() (tea.Model, tea.Cmd) {
	m.rewindPicker.Open = false
	if len(m.rewindPicker.Checkpoints) == 0 || m.rewindPicker.Cursor < 0 || m.rewindPicker.Cursor >= len(m.rewindPicker.Checkpoints) {
		return m, nil
	}

	selected := m.rewindPicker.Checkpoints[m.rewindPicker.Cursor]
	if restoreErr := slash.RestoreCheckpoint(m.slash().Sess, selected); restoreErr != nil {
		m.err = restoreErr
		return m, nil
	}

	m.err = nil
	m.messages = append(m.messages, uiRenderable{
		role:    engine.RoleSystem,
		name:    "Rewind",
		content: fmt.Sprintf("Restored checkpoint %s (turn %d, %s).", selected.ID, selected.Turn, selected.ShortSHA),
		ts:      m.now(),
	})
	m.syncScroll()
	return m, refreshGitStatusCmd(m.cwd())
}

func (m *model) renderRewindPicker(width, height int) string {
	boxW := minInt(maxInt(48, width-4), 100)
	innerW := boxW - 6

	var sb strings.Builder
	sb.WriteString(lipStyle(ui.RoleHighlight).Bold(true).Render("◆ REWIND CHECKPOINT PICKER") + "\n")
	sb.WriteString(lipStyle(ui.RoleSeparator).Render(strings.Repeat("─", maxInt(20, innerW))) + "\n")

	if len(m.rewindPicker.Checkpoints) == 0 {
		sb.WriteString(lipStyle(ui.RoleTextMuted).Render("No git checkpoints found for this session.") + "\n")
	} else {
		maxVisible := maxInt(4, minInt(12, height-9))
		cursor := clampInt(m.rewindPicker.Cursor, 0, len(m.rewindPicker.Checkpoints)-1)
		start := 0
		if cursor >= maxVisible {
			start = cursor - maxVisible + 1
		}
		end := minInt(len(m.rewindPicker.Checkpoints), start+maxVisible)

		for i := start; i < end; i++ {
			cp := m.rewindPicker.Checkpoints[i]
			prefix := "  "
			lineStyle := lipStyle(ui.RoleText)
			if i == cursor {
				prefix = "› "
				lineStyle = lipStyle(ui.RolePrimary).Bold(true)
			}
			info := fmt.Sprintf("%s (Turn %d, %s)", cp.ID, cp.Turn, cp.ShortSHA)
			if cp.When != "" {
				info += " · " + cp.When
			}
			if cp.Message != "" {
				info += " — " + cp.Message
			}
			if cp.DiffStat != "" {
				info += " [" + cp.DiffStat + "]"
			}
			sb.WriteString(lineStyle.Render(prefix+truncateRunes(info, innerW)) + "\n")
		}
		if len(m.rewindPicker.Checkpoints) > maxVisible {
			sb.WriteString(lipStyle(ui.RoleTextMuted).Render(fmt.Sprintf("  showing %d-%d of %d", start+1, end, len(m.rewindPicker.Checkpoints))) + "\n")
		}
	}

	sb.WriteString(lipStyle(ui.RoleSeparator).Render(strings.Repeat("─", maxInt(20, innerW))) + "\n")
	sb.WriteString(lipStyle(ui.RoleTextMuted).Render("[↑/↓] select  [Enter] restore checkpoint  [Esc] cancel"))

	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(ui.RoleColor(ui.RoleBorder)).
		Padding(1, 2).
		Width(boxW).
		Render(sb.String())
}

func (m *model) handleThemePickerKey(key string) (tea.Model, tea.Cmd) {
	options := slash.SupportedThemes()
	switch key {
	case "esc", "q":
		m.showThemePicker = false
		return m, nil
	case "up", "k":
		if m.themeCursor > 0 {
			m.themeCursor--
		}
		return m, nil
	case "down", "j":
		if m.themeCursor < len(options)-1 {
			m.themeCursor++
		}
		return m, nil
	case "enter":
		if m.themeCursor >= 0 && m.themeCursor < len(options) {
			chosen := options[m.themeCursor]
			res := m.slash().ApplyTheme(chosen)
			if res.Err != nil {
				m.err = res.Err
			} else {
				m.err = nil
				m.activeTheme = ui.ActiveThemeName()
				m.messages = append(m.messages, uiRenderable{
					role:    engine.RoleSystem,
					name:    "Theme",
					content: fmt.Sprintf("Theme switched to %q (active: %s).", chosen, m.activeTheme),
					ts:      m.now(),
				})
				m.syncScroll()
			}
		}
		m.showThemePicker = false
		return m, nil
	default:
		return m, nil
	}
}

func (m *model) renderThemePicker(width, height int) string {
	boxW := minInt(maxInt(44, width-4), 80)
	innerW := boxW - 6
	options := slash.SupportedThemes()

	var sb strings.Builder
	sb.WriteString(lipStyle(ui.RolePrimary).Bold(true).Render("◆ SELECT THEME") + "\n")
	sb.WriteString(lipStyle(ui.RoleSeparator).Render(strings.Repeat("─", maxInt(20, innerW))) + "\n")

	for i, opt := range options {
		prefix := "  "
		style := lipStyle(ui.RoleText)
		if i == m.themeCursor {
			prefix = "› "
			style = lipStyle(ui.RolePrimary).Bold(true)
		}
		activeTag := ""
		if opt == m.activeTheme {
			activeTag = " ● active"
		}
		sb.WriteString(style.Render(prefix+opt+activeTag) + "\n")
	}

	sb.WriteString(lipStyle(ui.RoleSeparator).Render(strings.Repeat("─", maxInt(20, innerW))) + "\n")
	sb.WriteString(lipStyle(ui.RoleTextMuted).Render("[↑/↓] select  [Enter] apply theme  [Esc] cancel"))

	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(ui.RoleColor(ui.RoleBorder)).
		Padding(1, 2).
		Width(boxW).
		Render(sb.String())
}

func (m *model) handleHelpKey(key string) (tea.Model, tea.Cmd) {
	switch key {
	case "esc", "q", "enter", "f1":
		m.showHelp = false
		m.helpScroll = 0
	case "up", "k":
		if m.helpScroll > 0 {
			m.helpScroll--
		}
	case "down", "j":
		m.helpScroll++
	case "pgup":
		m.helpScroll = maxInt(0, m.helpScroll-8)
	case "pgdown":
		m.helpScroll += 8
	}
	return m, nil
}

func (m *model) renderHelp(width, height int) string {
	help := `Studio shortcuts:
  Alt+M / F2 / /model                   - Open local model & engine switcher
  Ctrl+S / /sessions                    - Open session switcher & create sessions
  Shift+Tab                             - Cycle mode: default -> plan -> accept-edits
  Alt+E                                 - Approve & execute active plan
  Ctrl+V / /paste                       - Attach image from system clipboard
  @                                     - Fuzzy workspace file & directory picker
  /                                     - Open live slash command autocomplete
  Esc (while streaming)                 - Cancel in-flight generation cleanly
  Alt+1 / Alt+2 / Alt+3                 - Fill welcome starter prompt
  Ctrl+T                                - Expand/collapse <think> reasoning blocks
  Ctrl+O / Tab                          - Expand/collapse tool cards & reasoning
  Ctrl+B                                - Toggle background task drawer
  Ctrl+W / Ctrl+K                       - Delete previous word / kill to end of line
  F1                                    - Show/hide this help
  PgUp/PgDn, Ctrl+U/Ctrl+D, Mouse Wheel - Scroll message viewport
  Alt+Enter / Ctrl+J                    - Insert newline in composer
  Up / Down                             - Navigate multi-line composer or recall prompts
  Ctrl+C                                - Quit

` + slash.HelpText()

	boxW := minInt(maxInt(52, width-4), 96)
	innerW := maxInt(36, boxW-6)
	lines := strings.Split(help, "\n")
	maxVisible := len(lines)
	if height > 0 {
		maxVisible = maxInt(6, height-9)
	}
	maxOff := maxInt(0, len(lines)-maxVisible)
	off := clampInt(m.helpScroll, 0, maxOff)
	end := minInt(len(lines), off+maxVisible)

	var sb strings.Builder
	sb.WriteString(lipStyle(ui.RolePrimary).Bold(true).Render("◆ HELP & SHORTCUTS") + "\n")
	sb.WriteString(lipStyle(ui.RoleSeparator).Render(strings.Repeat("─", innerW)) + "\n")
	for i := off; i < end; i++ {
		sb.WriteString(truncateRunes(lines[i], innerW) + "\n")
	}
	if len(lines) > maxVisible {
		sb.WriteString(lipStyle(ui.RoleSeparator).Render(strings.Repeat("─", innerW)) + "\n")
		sb.WriteString(lipStyle(ui.RoleTextMuted).Render(fmt.Sprintf("lines %d-%d of %d · ↑/↓ scroll · Esc/F1 close", off+1, end, len(lines))))
	}

	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(ui.RoleColor(ui.RolePrimary)).
		Padding(1, 2).
		Width(boxW).
		Foreground(ui.RoleColor(ui.RoleTextMuted)).
		Render(strings.TrimRight(sb.String(), "\n"))
}

func (m *model) handleAskUserKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.pendingAskUser == nil {
		return m, nil
	}
	req := m.pendingAskUser
	key := msg.String()
	reply := func(ans string) {
		if req.replyCh != nil {
			select {
			case req.replyCh <- ans:
			default:
			}
		}
		m.pendingAskUser = nil
		m.askUserInput = ""
		m.askUserCursor = 0
	}

	switch key {
	case "esc":
		reply(req.defaultVal)
		return m, nil
	case "up", "k":
		if len(req.options) > 0 && m.askUserCursor > 0 {
			m.askUserCursor--
		}
		return m, nil
	case "down", "j":
		if len(req.options) > 0 && m.askUserCursor < len(req.options) {
			m.askUserCursor++
		}
		return m, nil
	case "enter":
		if len(req.options) > 0 && m.askUserCursor < len(req.options) {
			reply(req.options[m.askUserCursor])
			return m, nil
		}
		ans := strings.TrimSpace(m.askUserInput)
		if ans == "" {
			ans = req.defaultVal
		}
		reply(ans)
		return m, nil
	case "backspace":
		r := []rune(m.askUserInput)
		if len(r) > 0 {
			m.askUserInput = string(r[:len(r)-1])
		}
		return m, nil
	default:
		if len(msg.Runes) > 0 {
			if len(req.options) > 0 {
				m.askUserCursor = len(req.options) // switch to custom input row
			}
			m.askUserInput += string(msg.Runes)
		}
		return m, nil
	}
}

func (m *model) renderAskUserModal(width int) string {
	req := m.pendingAskUser
	if req == nil {
		return ""
	}
	boxW := minInt(maxInt(48, width-4), 92)
	innerW := maxInt(30, boxW-6)
	var sb strings.Builder
	sb.WriteString(lipStyle(ui.RolePrimary).Bold(true).Render("◆ INPUT REQUESTED") + "\n")
	sb.WriteString(lipStyle(ui.RoleSeparator).Render(strings.Repeat("─", innerW)) + "\n")
	sb.WriteString(lipStyle(ui.RoleText).Bold(true).Render(wrapText(req.question, innerW)) + "\n\n")

	for i, opt := range req.options {
		prefix := "  "
		st := lipStyle(ui.RoleText)
		if i == m.askUserCursor {
			prefix = lipStyle(ui.RolePrimary).Bold(true).Render("› ")
			st = lipStyle(ui.RolePrimary).Bold(true)
		}
		sb.WriteString(prefix + st.Render(truncateRunes(opt, innerW-3)) + "\n")
	}

	customPrefix := "  "
	if len(req.options) == 0 || m.askUserCursor >= len(req.options) {
		customPrefix = lipStyle(ui.RolePrimary).Bold(true).Render("› ")
	}
	customVal := m.askUserInput
	if customVal == "" {
		customVal = "type custom answer..."
	}
	sb.WriteString(customPrefix + lipStyle(ui.RoleTextMuted).Render("Custom: ") + lipStyle(ui.RoleText).Render(truncateRunes(customVal, innerW-12)) + "\n")
	sb.WriteString(lipStyle(ui.RoleSeparator).Render(strings.Repeat("─", innerW)) + "\n")
	sb.WriteString(lipStyle(ui.RoleTextMuted).Render("[↑/↓] select  [Enter] submit  [Esc] default/cancel"))

	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(ui.RoleColor(ui.RolePrimary)).
		Padding(1, 2).
		Width(boxW).
		Render(sb.String())
}

func (m *model) handleBtwKey(key string) (tea.Model, tea.Cmd) {
	switch key {
	case "esc", "enter", "q":
		m.btwModal = nil
	}
	return m, nil
}

func (m *model) renderBtwModal(width, height int) string {
	if m.btwModal == nil {
		return ""
	}
	boxW := minInt(maxInt(48, width-4), 92)
	innerW := maxInt(30, boxW-6)
	var sb strings.Builder
	sb.WriteString(lipStyle(ui.RolePrimary).Bold(true).Render("◆ /btw EPHEMERAL ANSWER") + "\n")
	sb.WriteString(lipStyle(ui.RoleTextMuted).Render("Q: "+truncateRunes(m.btwModal.question, innerW-3)) + "\n")
	sb.WriteString(lipStyle(ui.RoleSeparator).Render(strings.Repeat("─", innerW)) + "\n")
	ansLines := strings.Split(wrapText(m.btwModal.answer, innerW), "\n")
	maxLines := maxInt(6, height-11)
	if len(ansLines) > maxLines {
		ansLines = append(ansLines[:maxLines-1], "...")
	}
	sb.WriteString(lipStyle(ui.RoleText).Render(strings.Join(ansLines, "\n")) + "\n")
	sb.WriteString(lipStyle(ui.RoleSeparator).Render(strings.Repeat("─", innerW)) + "\n")
	sb.WriteString(lipStyle(ui.RoleTextMuted).Render("[Esc / Enter] dismiss (history unchanged)"))

	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(ui.RoleColor(ui.RolePrimary)).
		Padding(1, 2).
		Width(boxW).
		Render(sb.String())
}

func (m *model) handleTaskDrawerKey(key string) (tea.Model, tea.Cmd) {
	list := tasks.GetManager().List()
	switch key {
	case "esc", "q", "ctrl+b":
		m.showTaskDrawer = false
	case "up":
		if m.taskCursor > 0 {
			m.taskCursor--
		}
	case "down":
		if m.taskCursor < len(list)-1 {
			m.taskCursor++
		}
	case "k", "x":
		if len(list) > 0 {
			idx := clampInt(m.taskCursor, 0, len(list)-1)
			_ = tasks.GetManager().Kill(list[idx].ID)
			m.statusNotice = fmt.Sprintf("Killed task %s", list[idx].ID)
		}
	}
	return m, nil
}

func (m *model) renderTaskDrawer(width, height int) string {
	list := tasks.GetManager().List()
	sort.SliceStable(list, func(i, j int) bool {
		return list[i].CreatedAt.After(list[j].CreatedAt)
	})
	boxW := minInt(maxInt(52, width-4), 100)
	innerW := maxInt(36, boxW-6)

	var sb strings.Builder
	sb.WriteString(lipStyle(ui.RolePrimary).Bold(true).Render(fmt.Sprintf("◆ BACKGROUND TASKS (%d)", len(list))) + "\n")
	sb.WriteString(lipStyle(ui.RoleSeparator).Render(strings.Repeat("─", innerW)) + "\n")

	if len(list) == 0 {
		sb.WriteString(lipStyle(ui.RoleTextMuted).Render("No background tasks recorded in this session.") + "\n")
	} else {
		maxVisible := maxInt(3, minInt(6, (height-12)/2))
		cursor := clampInt(m.taskCursor, 0, len(list)-1)
		start := 0
		if cursor >= maxVisible {
			start = cursor - maxVisible + 1
		}
		end := minInt(len(list), start+maxVisible)

		for i := start; i < end; i++ {
			t := &list[i]
			prefix := "  "
			st := lipStyle(ui.RoleText)
			if i == cursor {
				prefix = lipStyle(ui.RolePrimary).Bold(true).Render("› ")
				st = lipStyle(ui.RolePrimary).Bold(true)
			}
			line := fmt.Sprintf("[%s] %s — %s", t.Status, t.ID, t.CommandLine)
			sb.WriteString(prefix + st.Render(truncateRunes(line, innerW-2)) + "\n")
		}

		sel := &list[cursor]
		if sel.LogPath != "" {
			sb.WriteString(lipStyle(ui.RoleSeparator).Render(strings.Repeat("─", innerW)) + "\n")
			sb.WriteString(lipStyle(ui.RoleTextMuted).Render("Log tail: "+truncateRunes(sel.LogPath, innerW-10)) + "\n")
			if data, err := os.ReadFile(sel.LogPath); err == nil {
				logLines := strings.Split(strings.TrimRight(string(data), "\r\n"), "\n")
				if len(logLines) > 6 {
					logLines = logLines[len(logLines)-6:]
				}
				for _, ll := range logLines {
					sb.WriteString("  " + lipStyle(ui.RoleTextMuted).Render(truncateRunes(ll, innerW-2)) + "\n")
				}
			}
		}
	}

	sb.WriteString(lipStyle(ui.RoleSeparator).Render(strings.Repeat("─", innerW)) + "\n")
	sb.WriteString(lipStyle(ui.RoleTextMuted).Render("[↑/↓] select  [k] kill task  [Ctrl+B / Esc] close"))

	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(ui.RoleColor(ui.RolePrimary)).
		Padding(1, 2).
		Width(boxW).
		Render(sb.String())
}

func (m *model) renderSwarmPane(width, height int) string {
	workers := subagent.GetManager().List()
	sort.Slice(workers, func(i, j int) bool {
		if !workers[i].StartTime.Equal(workers[j].StartTime) {
			return workers[i].StartTime.Before(workers[j].StartTime)
		}
		return workers[i].ID < workers[j].ID
	})

	innerW := maxInt(20, width-4)
	title := lipStyle(ui.RolePrimary).Bold(true).Render(fmt.Sprintf("◆ SWARM MONITOR (%d)", len(workers)))

	var lines []string
	lines = append(lines, title)
	lines = append(lines, lipStyle(ui.RoleSeparator).Render(strings.Repeat("─", innerW)))

	if len(workers) == 0 {
		lines = append(lines, lipStyle(ui.RoleTextMuted).Render("No active subagents."))
		lines = append(lines, lipStyle(ui.RoleTextMuted).Render("Run /swarm again to close."))
	} else {
		for _, w := range workers {
			roleName := w.Role
			if roleName == "" {
				roleName = w.ID
			}
			stateStr := string(w.State)
			if stateStr == "" {
				stateStr = w.Status
			}
			badgeColor := ui.RoleColor(ui.RoleSystem)
			switch w.State {
			case subagent.StateRunning:
				badgeColor = ui.RoleColor(ui.RolePrimary)
			case subagent.StateCompleted:
				badgeColor = ui.RoleColor(ui.RoleSuccess)
			case subagent.StateErrored:
				badgeColor = ui.RoleColor(ui.RoleError)
			case subagent.StateKilled:
				badgeColor = ui.RoleColor(ui.RoleHighlight)
			}
			badge := lipgloss.NewStyle().
				Foreground(badgeColor).
				Bold(true).
				Render("[" + strings.ToUpper(stateStr) + "]")

			elapsed := time.Since(w.StartTime).Truncate(time.Second)
			if !w.EndTime.IsZero() {
				elapsed = w.EndTime.Sub(w.StartTime).Truncate(time.Millisecond)
			}

			summary := w.Result
			if summary == "" {
				summary = w.StateDetail
			}
			if summary == "" {
				summary = w.Prompt
			}
			summary = strings.ReplaceAll(strings.TrimSpace(summary), "\n", " ")
			summary = truncateRunes(summary, innerW)

			lines = append(lines, fmt.Sprintf("%s %s %s",
				lipStyle(ui.RoleText).Bold(true).Render(truncateRunes(roleName, maxInt(8, innerW-16))),
				badge,
				lipStyle(ui.RoleTextMuted).Render(elapsed.String()),
			))
			if summary != "" {
				lines = append(lines, "  "+lipStyle(ui.RoleTextMuted).Render(summary))
			}
		}
	}

	maxLines := maxInt(3, height-2)
	if len(lines) > maxLines {
		lines = append(lines[:maxLines-1], lipStyle(ui.RoleTextMuted).Render(fmt.Sprintf("... (%d more)", len(workers))))
	}

	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(ui.RoleColor(ui.RoleBorder)).
		Padding(0, 1).
		Width(width - 2).
		Height(height - 2)

	return box.Render(strings.Join(lines, "\n"))
}
