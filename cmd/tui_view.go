package cmd

import (
	"fmt"
	"hash/fnv"
	"path/filepath"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/CmfH009/microgravity/internal/engine"
	"github.com/CmfH009/microgravity/internal/pruner"
	"github.com/CmfH009/microgravity/internal/router"
	"github.com/CmfH009/microgravity/internal/tasks"
	"github.com/CmfH009/microgravity/internal/ui"
)

// View renders the full Minimalist Studio Bubble Tea interface.
func (m *model) View() string {
	if m.quitting {
		return ""
	}

	totalW := m.effectiveWidth()
	totalH := m.effectiveHeight()

	header := m.renderHeader(totalW)
	slashPopup := ""
	if m.slashMenuActive() {
		slashPopup = m.renderSlashPopup(totalW)
	}
	atPopup := ""
	if slashPopup == "" && m.atMenuActive() {
		atPopup = m.renderAtPopup(totalW)
	}
	argHint := ""
	if slashPopup == "" && atPopup == "" {
		if h := m.slashArgHint(); h != "" {
			argHint = " " + lipStyle(ui.RoleTextMuted).Render("◆ "+truncateRunes(h, maxInt(20, totalW-4)))
		}
	}
	planBanner := ""
	if m.planPendingExec && m.status == engine.StateIdle {
		planBanner = " " + lipStyle(ui.RoleHighlight).Bold(true).Render("[Approve & Execute]") + " " +
			lipStyle(ui.RoleTextMuted).Render("Press Alt+E to approve plan and execute, or Shift+Tab to change mode")
	}
	inputView := m.renderInput(totalW)
	footerView := m.renderKeybindFooter(totalW)

	var errView string
	if m.err != nil {
		errView = ui.PrintError(m.err)
	}

	chatW := totalW
	splitHorizontal := m.showSwarm && totalW >= 60
	swarmW := 0
	if splitHorizontal {
		swarmW = m.swarmPaneWidth(totalW)
		chatW = totalW - swarmW - 1
	}

	vpH := m.viewportHeightFor(totalW, totalH)
	vpContent, scrollEnd, totalLines := m.renderViewport(chatW, vpH)
	statusBar := m.renderStatusBar(totalW, scrollEnd, totalLines)

	var body string
	switch {
	case m.pendingApproval != nil:
		req := m.pendingApproval
		body = ui.RenderDiffApprovalModalWindow(req.toolName, req.filePath, req.oldContent, req.newContent, totalW, vpH, m.approvalModal.Scroll)
	case m.pendingAskUser != nil:
		body = m.renderAskUserModal(totalW)
	case m.btwModal != nil:
		body = m.renderBtwModal(totalW, vpH)
	case m.showTaskDrawer:
		body = m.renderTaskDrawer(totalW, vpH)
	case m.modelPicker.Open:
		body = m.renderModelPicker(totalW, vpH)
	case m.sessionPicker.Open:
		body = m.renderSessionPicker(totalW, vpH)
	case m.rewindPicker.Open:
		body = m.renderRewindPicker(totalW, vpH)
	case m.showThemePicker:
		body = m.renderThemePicker(totalW, vpH)
	case m.showHelp:
		body = m.renderHelp(totalW, totalH)
	case m.showSwarm:
		if splitHorizontal {
			chatPane := lipgloss.NewStyle().Width(chatW).Height(vpH).Render(vpContent)
			swarmPane := m.renderSwarmPane(swarmW, vpH)
			body = lipgloss.JoinHorizontal(lipgloss.Top, chatPane, " ", swarmPane)
		} else {
			swarmH := maxInt(5, vpH/2)
			chatPane := lipgloss.NewStyle().Width(totalW).Height(maxInt(4, vpH-swarmH)).Render(vpContent)
			swarmPane := m.renderSwarmPane(totalW, swarmH)
			body = lipgloss.JoinVertical(lipgloss.Left, chatPane, swarmPane)
		}
	default:
		body = vpContent
	}

	var sb strings.Builder
	sb.WriteString(header + "\n")
	sb.WriteString(body + "\n")
	sb.WriteString(statusBar + "\n")
	if planBanner != "" {
		sb.WriteString(planBanner + "\n")
	}
	if slashPopup != "" {
		sb.WriteString(slashPopup + "\n")
	}
	if atPopup != "" {
		sb.WriteString(atPopup + "\n")
	}
	if argHint != "" {
		sb.WriteString(argHint + "\n")
	}
	sb.WriteString(inputView + "\n")
	sb.WriteString(footerView)
	if errView != "" {
		sb.WriteString("\n" + errView)
	}

	return sb.String()
}

func (m *model) renderHeader(width int) string {
	left := lipStyle(ui.RolePrimary).Bold(true).Render("◆") + " " +
		lipStyle(ui.RoleBrand).Bold(true).Render("MICROGRAVITY") + " " +
		lipStyle(ui.RoleTextMuted).Render(studioAppVersion)

	metaParts := []string{m.displayModelName()}
	if backend := m.currentBackendTag(); backend != "" {
		metaParts = append(metaParts, backend)
	}
	if m.gitBranch != "" && width >= 92 {
		dirty := ""
		if m.gitDirty {
			dirty = "*"
		}
		metaParts = append(metaParts, m.gitBranch+dirty)
	}
	rightText := strings.Join(metaParts, " · ")
	right := lipStyle(ui.RoleTextMuted).Render(rightText)

	leftW := lipgloss.Width(left)
	rightW := lipgloss.Width(right)
	gap := width - leftW - rightW
	var topLine string
	if gap >= 2 {
		topLine = left + strings.Repeat(" ", gap) + right
	} else {
		maxRight := maxInt(10, width-leftW-2)
		topLine = left + "  " + lipStyle(ui.RoleTextMuted).Render(truncateRunes(rightText, maxRight))
	}

	rule := lipStyle(ui.RoleSeparator).Render(strings.Repeat("─", maxInt(20, width)))
	return topLine + "\n" + rule
}

func (m *model) effectiveWidth() int {
	if m.width <= 0 {
		return 100
	}
	return m.width
}

func (m *model) effectiveHeight() int {
	if m.height <= 0 {
		return 30
	}
	return m.height
}

func (m *model) swarmPaneWidth(totalW int) int {
	w := totalW / 3
	if w < 28 {
		w = 28
	}
	if w > 46 {
		w = 46
	}
	return w
}

func (m *model) viewportWidth() int {
	totalW := m.effectiveWidth()
	if m.showSwarm && totalW >= 60 {
		return totalW - m.swarmPaneWidth(totalW) - 1
	}
	return totalW
}

func (m *model) viewportHeight() int {
	return m.viewportHeightFor(m.effectiveWidth(), m.effectiveHeight())
}

func composerInnerWidth(totalW int) int {
	boxW := maxInt(32, totalW-2)
	return maxInt(16, boxW-6)
}

func (m *model) viewportHeightFor(totalW, totalH int) int {
	wrappedLines, _ := wrapComposerLines([]rune(m.input), m.cursor, composerInnerWidth(totalW), lipStyle(ui.RoleText), lipgloss.NewStyle().Reverse(true))
	inputLines := len(wrappedLines)
	if inputLines < 1 {
		inputLines = 1
	}
	if inputLines > 6 {
		inputLines = 6
	}
	if len(m.pendingImages) > 0 {
		inputLines++
	}
	composerHeight := inputLines + 2 // top & bottom rounded frame borders
	statusLines := strings.Count(m.renderStatusBar(totalW, 0, 0), "\n") + 1
	popupLines := 0
	if m.slashMenuActive() {
		popupLines = strings.Count(m.renderSlashPopup(totalW), "\n") + 1
	} else if m.atMenuActive() {
		popupLines = strings.Count(m.renderAtPopup(totalW), "\n") + 1
	} else if m.slashArgHint() != "" {
		popupLines = 1
	}
	if m.planPendingExec && m.status == engine.StateIdle {
		popupLines++
	}
	// Header (2) + status + popup + composer + keybind footer (1)
	reserved := 2 + statusLines + popupLines + composerHeight + 1
	if m.err != nil {
		reserved += 3
	}
	vpH := totalH - reserved
	if vpH < 4 {
		vpH = 4
	}
	return vpH
}

func (m *model) renderedViewportLines(chatW int) []string {
	rendered := m.renderMessages(chatW)
	if rendered == "" {
		return nil
	}
	return strings.Split(rendered, "\n")
}

func (m *model) syncScroll() {
	chatW := m.viewportWidth()
	lines := m.renderedViewportLines(chatW)
	vpH := m.viewportHeight()
	maxOff := maxInt(0, len(lines)-vpH)
	if m.autoScroll {
		m.scrollOffset = maxOff
	} else {
		if m.scrollOffset > maxOff {
			m.scrollOffset = maxOff
		}
		if m.scrollOffset < 0 {
			m.scrollOffset = 0
		}
	}
}

func (m *model) scrollBy(delta int) {
	chatW := m.viewportWidth()
	lines := m.renderedViewportLines(chatW)
	vpH := m.viewportHeight()
	maxOff := maxInt(0, len(lines)-vpH)

	next := m.scrollOffset + delta
	if next <= 0 {
		m.scrollOffset = 0
		m.autoScroll = maxOff == 0
		return
	}
	if next >= maxOff {
		m.scrollOffset = maxOff
		m.autoScroll = true
		return
	}
	m.scrollOffset = next
	m.autoScroll = false
}

func (m *model) renderViewport(chatW, vpH int) (string, int, int) {
	lines := m.renderedViewportLines(chatW)
	total := len(lines)
	if total == 0 {
		return "", 0, 0
	}

	maxOff := maxInt(0, total-vpH)
	off := m.scrollOffset
	if m.autoScroll {
		off = maxOff
	}
	if off > maxOff {
		off = maxOff
	}
	if off < 0 {
		off = 0
	}

	end := off + vpH
	if end > total {
		end = total
	}
	return strings.Join(lines[off:end], "\n"), end, total
}

func (m *model) renderMessages(width int) string {
	if len(m.messages) == 0 && m.streamingText == "" && m.streamingThought == "" && m.status == engine.StateIdle {
		return m.renderWelcome(width)
	}

	var sb strings.Builder
	for i, r := range m.messages {
		sb.WriteString(m.renderMessageAt(i, r, width))
		sb.WriteString("\n")
	}

	gutter := lipStyle(ui.RoleBorder).Render("│ ")
	elapsed, tokPerSec := m.liveStreamStats()

	if m.streamingText != "" || m.streamingThought != "" {
		wrapW := maxInt(20, width-4)
		meta := fmt.Sprintf("streaming · %.1fs · %.1f tok/s", elapsed.Seconds(), tokPerSec)
		sb.WriteString(gutter + lipStyle(ui.RolePrimary).Bold(true).Render("◆ Assistant") + "  " + lipStyle(ui.RoleTextMuted).Render(meta) + "\n")

		thinking, answer, inProgress := ui.SplitThinkingBlocks(m.streamingText)
		if m.streamingThought != "" {
			if thinking != "" {
				thinking = m.streamingThought + "\n" + thinking
			} else {
				thinking = m.streamingThought
				inProgress = m.streamingText == ""
			}
		}
		if thinking != "" {
			sb.WriteString(ui.RenderThinkingBlock(thinking, m.thinkingExpanded, inProgress, wrapW) + "\n")
		}
		if answer != "" {
			for _, line := range strings.Split(wrapText(answer, wrapW), "\n") {
				sb.WriteString(gutter + line + "\n")
			}
			sb.WriteString(gutter + lipStyle(ui.RolePrimary).Bold(true).Render("▌"))
		} else if thinking != "" {
			sb.WriteString(gutter + lipStyle(ui.RolePrimary).Bold(true).Render("▌"))
		}
	} else if m.status != engine.StateIdle {
		frame := tuiSpinnerFrames[m.spinnerFrame%len(tuiSpinnerFrames)]
		statusLine := fmt.Sprintf("%s %s · %.1fs", frame, m.status, elapsed.Seconds())
		sb.WriteString(gutter + lipStyle(ui.RolePrimary).Bold(true).Render(statusLine))
	}

	return strings.TrimRight(sb.String(), "\n")
}

func (m *model) renderWelcome(width int) string {
	boxW := minInt(maxInt(50, width-4), 84)
	innerW := maxInt(36, boxW-6)

	routingMode := "local-only"
	if m.sess != nil {
		if rm := string(m.sess.GetRoutingMode()); rm != "" {
			routingMode = rm
		}
	}

	modeColor := ui.RoleColor(ui.RoleSuccess)
	if routingMode == string(router.ModeCloudOnly) {
		modeColor = ui.RoleColor(ui.RolePrimary)
	} else if routingMode == string(router.ModeHybrid) {
		modeColor = ui.RoleColor(ui.RoleHighlight)
	}
	modeBadge := lipgloss.NewStyle().
		Foreground(modeColor).
		Bold(true).
		Render("● " + routingMode)

	titleLine := lipStyle(ui.RolePrimary).Bold(true).Render("◆") + " " +
		lipStyle(ui.RoleBrand).Bold(true).Render("MICROGRAVITY Studio") + "  " +
		lipStyle(ui.RoleTextMuted).Render(studioAppVersion) + "   " + modeBadge

	rule := lipStyle(ui.RoleSeparator).Render(strings.Repeat("─", innerW))

	keyStyle := lipStyle(ui.RoleTextMuted).Width(10)
	valStyle := lipStyle(ui.RoleText).Bold(true)
	mutedStyle := lipStyle(ui.RoleTextMuted)

	modelVal := valStyle.Render(truncateRunes(m.displayModelName(), maxInt(16, innerW-24)))
	if b := m.currentBackendTag(); b != "" {
		modelVal += "  " + lipStyle(ui.RolePrimary).Render("["+b+"]")
	}

	enginesVal := mutedStyle.Render("scanning local engines...")
	if m.localModelsLoaded || len(m.discoveredLocal.Models) > 0 {
		count := len(m.discoveredLocal.Models)
		label := fmt.Sprintf("%d local models ready", count)
		if count == 1 {
			label = "1 local model ready"
		}
		if breakdown := formatBackendBreakdown(m.discoveredLocal.BackendCounts); breakdown != "" {
			label += " (" + breakdown + ")"
		}
		enginesVal = lipStyle(ui.RoleText).Render(truncateRunes(label, maxInt(16, innerW-12)))
	}

	repoName := filepath.Base(m.cwd())
	if repoName == "" || repoName == "." || repoName == string(filepath.Separator) {
		repoName = "workspace"
	}
	workspaceVal := lipStyle(ui.RoleText).Render(repoName)
	if m.gitBranch != "" {
		dirty := ""
		branchRole := ui.RoleSuccess
		if m.gitDirty {
			dirty = "*"
			branchRole = ui.RoleHighlight
		}
		workspaceVal += "  " + mutedStyle.Render("─") + "  " + lipStyle(branchRole).Render(m.gitBranch+dirty)
	}

	var sb strings.Builder
	sb.WriteString(titleLine + "\n")
	sb.WriteString(rule + "\n")
	sb.WriteString(keyStyle.Render("Model") + " " + modelVal + "\n")
	sb.WriteString(keyStyle.Render("Engines") + " " + enginesVal + "\n")
	sb.WriteString(keyStyle.Render("Workspace") + " " + workspaceVal + "\n")
	if m.statusNotice != "" {
		sb.WriteString(keyStyle.Render("Status") + " " + lipStyle(ui.RoleSuccess).Render(truncateRunes(m.statusNotice, maxInt(16, innerW-12))) + "\n")
	}
	sb.WriteString("\n")
	sb.WriteString(mutedStyle.Render("Try asking (Alt+1..3):") + "\n")
	for idx, s := range studioWelcomeStarters {
		num := mutedStyle.Render(fmt.Sprintf("%d", idx+1))
		sb.WriteString("  " + num + " " + lipStyle(ui.RolePrimary).Render("›") + " " + lipStyle(ui.RoleText).Render(truncateRunes(s, innerW-6)) + "\n")
	}
	sb.WriteString("\n")
	sb.WriteString(mutedStyle.Render(truncateRunes("Alt+M / F2 / /model switch model · Shift+Tab mode · / commands · @ files · F1 help", innerW)))

	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(ui.RoleColor(ui.RoleBorder)).
		Padding(1, 2).
		Width(boxW).
		Render(sb.String())
}

func hashRenderContent(s string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(s))
	return h.Sum64()
}

func (m *model) renderMessage(r uiRenderable, width int) string {
	return m.renderMessageAt(0, r, width)
}

func (m *model) renderMessageAt(msgIdx int, r uiRenderable, width int) string {
	wrapW := maxInt(20, width-4)
	switch r.role {
	case engine.RoleUser:
		gutter := lipStyle(ui.RolePrimary).Render("│ ")
		var sb strings.Builder
		sb.WriteString(gutter + lipStyle(ui.RoleText).Bold(true).Render("› You") + "\n")
		for _, line := range strings.Split(wrapText(r.content, wrapW), "\n") {
			sb.WriteString(gutter + lipStyle(ui.RoleText).Render(line) + "\n")
		}
		return sb.String()

	case engine.RoleAssistant:
		gutter := lipStyle(ui.RoleBorder).Render("│ ")
		var sb strings.Builder
		header := lipStyle(ui.RolePrimary).Bold(true).Render("◆ Assistant")
		if r.duration > 0 && r.tokens > 0 {
			sec := r.duration.Seconds()
			if sec < 0.1 {
				sec = 0.1
			}
			header += "  " + lipStyle(ui.RoleTextMuted).Render(fmt.Sprintf("%.1fs · %.1f tok/s", r.duration.Seconds(), float64(r.tokens)/sec))
		}
		sb.WriteString(gutter + header + "\n")

		thinking, answer, _ := ui.SplitThinkingBlocks(r.content)
		if r.thought != "" {
			if thinking != "" {
				thinking = r.thought + "\n" + thinking
			} else {
				thinking = r.thought
			}
		}
		if thinking != "" {
			sb.WriteString(ui.RenderThinkingBlock(thinking, m.thinkingExpanded, false, wrapW) + "\n")
		}

		bodyText := answer
		if bodyText == "" && thinking == "" {
			bodyText = r.content
		}
		if bodyText != "" {
			key := mdCacheKey{
				msgIdx:      msgIdx,
				contentHash: hashRenderContent(bodyText),
				width:       wrapW,
				theme:       m.activeTheme,
			}
			rendered, ok := m.mdCache[key]
			if !ok {
				if m.renderer != nil {
					if out, err := m.renderer.Render(bodyText); err == nil {
						rendered = strings.TrimRight(out, "\n")
					}
				}
				if rendered == "" {
					rendered = wrapText(bodyText, wrapW)
				} else if !strings.Contains(rendered, "\x1b[") {
					rendered = wrapText(rendered, wrapW)
				}
				if m.mdCache == nil {
					m.mdCache = make(map[mdCacheKey]string)
				}
				if len(m.mdCache) > 512 {
					m.mdCache = make(map[mdCacheKey]string)
				}
				m.mdCache[key] = rendered
			}
			sb.WriteString(rendered + "\n")
		}
		return sb.String()

	case engine.RoleTool:
		toolName := r.name
		if toolName == "" {
			toolName = "tool"
		}
		return ui.RenderCollapsibleToolCardWidth(toolName, r.args, r.duration, r.success, r.content, m.toolsExpanded, width) + "\n"

	case engine.RoleSystem:
		name := r.name
		if name == "" {
			name = "System"
		}
		gutter := lipStyle(ui.RoleBorder).Render("│ ")
		var sb strings.Builder
		sb.WriteString(gutter + lipStyle(ui.RoleTextMuted).Bold(true).Render("● "+name) + "\n")
		for _, line := range strings.Split(wrapText(r.content, wrapW), "\n") {
			sb.WriteString(gutter + lipStyle(ui.RoleTextMuted).Render(line) + "\n")
		}
		return sb.String()

	default:
		return wrapText(r.content, wrapW)
	}
}

func (m *model) renderSlashPopup(width int) string {
	matches := m.slashSuggestions()
	if len(matches) == 0 {
		return ""
	}

	boxW := minInt(maxInt(44, width-2), 88)
	innerW := maxInt(30, boxW-4)
	maxVisible := 6
	if m.height >= 28 {
		maxVisible = 8
	}

	cursor := clampInt(m.slashCursor, 0, len(matches)-1)
	start := 0
	if cursor >= maxVisible {
		start = cursor - maxVisible + 1
	}
	end := minInt(len(matches), start+maxVisible)

	var sb strings.Builder
	title := lipStyle(ui.RolePrimary).Bold(true).Render(fmt.Sprintf("◆ Commands (%d)", len(matches)))
	hint := lipStyle(ui.RoleTextMuted).Render("↑/↓ select · Tab complete · Enter run · Esc close")
	if lipgloss.Width(title)+lipgloss.Width(hint)+2 <= innerW {
		sb.WriteString(title + "  " + hint + "\n")
	} else {
		sb.WriteString(title + "\n")
	}
	sb.WriteString(lipStyle(ui.RoleSeparator).Render(strings.Repeat("─", innerW)) + "\n")

	nameColW := 18
	descW := maxInt(10, innerW-nameColW-4)
	for i := start; i < end; i++ {
		spec := matches[i]
		marker := "  "
		nameStyle := lipStyle(ui.RoleText)
		descStyle := lipStyle(ui.RoleTextMuted)
		if i == cursor {
			marker = lipStyle(ui.RolePrimary).Bold(true).Render("› ")
			nameStyle = lipStyle(ui.RolePrimary).Bold(true)
			descStyle = lipStyle(ui.RoleText)
		}
		paddedName := fmt.Sprintf("%-*s", nameColW, truncateRunes(spec.Name, nameColW))
		desc := truncateRunes(spec.Description, descW)
		sb.WriteString(marker + nameStyle.Render(paddedName) + " " + descStyle.Render(desc))
		if i < end-1 {
			sb.WriteString("\n")
		}
	}

	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(ui.RoleColor(ui.RoleBorder)).
		Padding(0, 1).
		Width(boxW).
		Render(sb.String())
}

func (m *model) renderAtPopup(width int) string {
	matches := m.atSuggestions()
	if len(matches) == 0 {
		return ""
	}

	boxW := minInt(maxInt(44, width-2), 88)
	innerW := maxInt(30, boxW-4)
	maxVisible := 6
	if m.height >= 28 {
		maxVisible = 8
	}

	cursor := clampInt(m.atCursor, 0, len(matches)-1)
	start := 0
	if cursor >= maxVisible {
		start = cursor - maxVisible + 1
	}
	end := minInt(len(matches), start+maxVisible)

	var sb strings.Builder
	title := lipStyle(ui.RolePrimary).Bold(true).Render(fmt.Sprintf("◆ Files (%d)", len(matches)))
	hint := lipStyle(ui.RoleTextMuted).Render("↑/↓ select · Tab/Enter insert · Esc close")
	if lipgloss.Width(title)+lipgloss.Width(hint)+2 <= innerW {
		sb.WriteString(title + "  " + hint + "\n")
	} else {
		sb.WriteString(title + "\n")
	}
	sb.WriteString(lipStyle(ui.RoleSeparator).Render(strings.Repeat("─", innerW)) + "\n")

	for i := start; i < end; i++ {
		entry := matches[i]
		marker := "  "
		st := lipStyle(ui.RoleText)
		if i == cursor {
			marker = lipStyle(ui.RolePrimary).Bold(true).Render("› ")
			st = lipStyle(ui.RolePrimary).Bold(true)
		}
		kind := "file"
		if entry.IsDir {
			kind = "dir "
		}
		sb.WriteString(marker + lipStyle(ui.RoleTextMuted).Render("["+kind+"] ") + st.Render(truncateRunes(entry.Path, maxInt(12, innerW-10))))
		if i < end-1 {
			sb.WriteString("\n")
		}
	}

	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(ui.RoleColor(ui.RoleBorder)).
		Padding(0, 1).
		Width(boxW).
		Render(sb.String())
}

func (m *model) renderInput(width int) string {
	boxW := maxInt(32, width-2)
	innerW := maxInt(16, boxW-6)
	prompt := lipStyle(ui.RolePrimary).Bold(true).Render("› ")
	runes := []rune(m.input)
	cur := clampInt(m.cursor, 0, len(runes))

	textStyle := lipStyle(ui.RoleText)
	cursorStyle := lipgloss.NewStyle().Reverse(true)

	var chipRow string
	if len(m.pendingImages) > 0 {
		var chips []string
		for i := range m.pendingImages {
			chips = append(chips, lipStyle(ui.RolePrimary).Bold(true).Render(fmt.Sprintf("[img #%d]", i+1)))
		}
		chipRow = lipStyle(ui.RoleTextMuted).Render("Attachments: ") + strings.Join(chips, " ") + "\n"
	}

	var body string
	if len(runes) == 0 {
		placeholder := lipStyle(ui.RoleTextMuted).Render(truncateRunes("Ask anything, or type / for commands, @ for files...", innerW-2))
		body = chipRow + prompt + cursorStyle.Render(" ") + placeholder
	} else {
		body = chipRow + renderWrappedComposer(runes, cur, innerW, prompt, textStyle, cursorStyle)
	}

	borderColor := ui.RoleColor(ui.RoleBorder)
	if m.status == engine.StateIdle && (len(runes) > 0 || len(m.pendingImages) > 0) {
		borderColor = ui.RoleColor(ui.RolePrimary)
	}

	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(borderColor).
		Padding(0, 1).
		Width(boxW).
		Render(body)
}

func wrapComposerLines(runes []rune, cur, innerW int, textStyle, cursorStyle lipgloss.Style) ([]string, int) {
	if innerW < 8 {
		innerW = 8
	}
	var lines []string
	var lineBuf strings.Builder
	col := 0
	cursorLine := 0

	flushLine := func() {
		lines = append(lines, lineBuf.String())
		lineBuf.Reset()
		col = 0
	}

	for i, r := range runes {
		if r == '\n' {
			if i == cur {
				cursorLine = len(lines)
				lineBuf.WriteString(cursorStyle.Render(" "))
			}
			flushLine()
			continue
		}
		if col >= innerW {
			flushLine()
		}
		if i == cur {
			cursorLine = len(lines)
			lineBuf.WriteString(cursorStyle.Render(string(r)))
		} else {
			lineBuf.WriteString(textStyle.Render(string(r)))
		}
		col++
	}
	if cur >= len(runes) {
		if col >= innerW {
			flushLine()
		}
		cursorLine = len(lines)
		lineBuf.WriteString(cursorStyle.Render(" "))
	}
	lines = append(lines, lineBuf.String())
	return lines, cursorLine
}

func renderWrappedComposer(runes []rune, cur, innerW int, prompt string, textStyle, cursorStyle lipgloss.Style) string {
	lines, cursorLine := wrapComposerLines(runes, cur, innerW, textStyle, cursorStyle)
	const maxComposerLines = 6
	start := 0
	if len(lines) > maxComposerLines {
		if cursorLine >= maxComposerLines {
			start = cursorLine - maxComposerLines + 1
		}
		if start+maxComposerLines > len(lines) {
			start = len(lines) - maxComposerLines
		}
	}
	end := minInt(len(lines), start+maxComposerLines)

	var sb strings.Builder
	for idx := start; idx < end; idx++ {
		if idx == start {
			prefix := prompt
			if start > 0 {
				prefix = lipStyle(ui.RoleTextMuted).Render("↑ ")
			}
			sb.WriteString(prefix + lines[idx])
		} else {
			sb.WriteString("\n  " + lines[idx])
		}
	}
	return sb.String()
}

func (m *model) renderKeybindFooter(width int) string {
	bgTasks := tasks.GetManager().List()
	bgPill := ""
	if len(bgTasks) > 0 {
		bgPill = "  " + lipStyle(ui.RoleHighlight).Bold(true).Render(fmt.Sprintf("[%d bg tasks · Ctrl+B]", len(bgTasks)))
	}

	var hints string
	if m.status != engine.StateIdle {
		hints = "Esc cancel · Ctrl+O tools · Ctrl+T thinking · PgUp/PgDn scroll"
		if width < 76 {
			hints = truncateRunes("Esc cancel · Ctrl+O tools · Ctrl+T thinking", maxInt(20, width-2))
		}
		return " " + lipStyle(ui.RoleTextMuted).Render(hints) + bgPill
	}
	hints = "Enter send · Alt+Enter newline · Alt+M/F2 models · Shift+Tab mode · Ctrl+O tools · Ctrl+V img · / cmd · @ file"
	if width < 115 {
		hints = "Enter send · Alt+Enter newline · Alt+M models · Ctrl+O tools · Shift+Tab mode · / cmd · @ file"
	}
	if width < 76 {
		hints = truncateRunes("Enter send · Alt+M models · / cmd · @ file", maxInt(20, width-2))
	}
	return " " + lipStyle(ui.RoleTextMuted).Render(hints) + bgPill
}

func (m *model) contextUsage() (usedTokens, maxTokens, pct int) {
	var chars int
	for _, msg := range m.messages {
		chars += len(msg.content)
	}
	chars += len(m.streamingText)
	if chars > 0 {
		usedTokens = (chars + 3) / 4
	}

	modelName := m.activeModelName()
	maxTokens = pruner.MaxTokensForModel(modelName)
	if maxTokens <= 0 {
		maxTokens = 16000
	}
	pct = (usedTokens * 100) / maxTokens
	if pct > 100 {
		pct = 100
	}
	if pct < 0 {
		pct = 0
	}
	return usedTokens, maxTokens, pct
}

func renderContextUsageBar(pct, barWidth int) string {
	if barWidth <= 0 {
		barWidth = 6
	}
	filled := (pct * barWidth) / 100
	if pct > 0 && filled == 0 {
		filled = 1
	}
	if filled > barWidth {
		filled = barWidth
	}
	bar := strings.Repeat("█", filled) + strings.Repeat("░", barWidth-filled)

	role := ui.RoleSuccess
	if pct >= 85 {
		role = ui.RoleError
	} else if pct >= 60 {
		role = ui.RoleHighlight
	}
	return lipStyle(role).Bold(true).Render(fmt.Sprintf("%s %d%%", bar, pct))
}

func (m *model) renderStatusBar(width, scrollEnd, totalLines int) string {
	stateText := string(m.status)
	stateStyle := lipStyle(ui.RoleTextMuted)
	switch m.status {
	case engine.StateThinking:
		frame := tuiSpinnerFrames[m.spinnerFrame%len(tuiSpinnerFrames)]
		elapsed, tps := m.liveStreamStats()
		if m.streamingText != "" && tps > 0 {
			stateText = fmt.Sprintf("%s %.1fs %.1f tok/s", frame, elapsed.Seconds(), tps)
		} else if !m.turnStartedAt.IsZero() {
			stateText = fmt.Sprintf("%s %s %.1fs", frame, stateText, elapsed.Seconds())
		} else {
			stateText = frame + " " + stateText
		}
		stateStyle = lipStyle(ui.RolePrimary).Bold(true)
	case engine.StateExecutingTools:
		stateStyle = lipStyle(ui.RoleHighlight).Bold(true)
	case engine.StateVerifying:
		stateStyle = lipStyle(ui.RolePrimary).Bold(true)
	case engine.StateComplete:
		stateStyle = lipStyle(ui.RoleSuccess).Bold(true)
	case engine.StateError:
		stateStyle = lipStyle(ui.RoleError).Bold(true)
	}

	routeLabel := "[CLOUD]"
	routeColor := ui.RoleColor(ui.RolePrimary)
	if m.isLocalRoute() {
		routeLabel = "[LOCAL]"
		routeColor = ui.RoleColor(ui.RoleSuccess)
	}
	routePill := lipgloss.NewStyle().
		Foreground(routeColor).
		Bold(true).
		Render(routeLabel)

	_, _, pct := m.contextUsage()
	ctxBar := renderContextUsageBar(pct, 6)

	themeName := m.activeTheme
	if themeName == "" {
		themeName = ui.ActiveThemeName()
	}
	themeBadge := lipStyle(ui.RoleTextMuted).Render("theme:" + themeName)

	gitBadge := lipStyle(ui.RoleTextMuted).Render("git:none")
	if m.gitBranch != "" {
		dirtyMark := ""
		gitRole := ui.RoleSuccess
		if m.gitDirty {
			dirtyMark = "*"
			gitRole = ui.RoleHighlight
		}
		gitBadge = lipStyle(gitRole).Render("◆ " + m.gitBranch + dirtyMark)
	}

	scrollBadge := lipStyle(ui.RolePrimary).Render(fmt.Sprintf("[Line %d/%d]", scrollEnd, totalLines))

	toolsMode := "collapsed"
	if m.toolsExpanded {
		toolsMode = "expanded"
	}

	modelDisplay := lipStyle(ui.RoleText).Bold(true).Render(m.displayModelName())

	leftParts := []string{
		routePill + " " + modelDisplay,
		"Ctx:" + ctxBar,
		themeBadge,
		gitBadge,
	}
	if m.sessionMode != "" && m.sessionMode != "default" {
		modeRole := ui.RoleHighlight
		if m.sessionMode == "accept-edits" {
			modeRole = ui.RoleSuccess
		}
		leftParts = append(leftParts, lipStyle(modeRole).Bold(true).Render("["+strings.ToUpper(m.sessionMode)+"]"))
	}
	rightParts := []string{
		"State:" + stateStyle.Render(stateText),
		fmt.Sprintf("Turns:%d", m.turnCount()),
		"Tools:" + lipStyle(ui.RoleTextMuted).Render(toolsMode),
		scrollBadge,
	}

	sep := lipStyle(ui.RoleSeparator).Render(" │ ")
	leftRow := strings.Join(leftParts, sep)
	rightRow := strings.Join(rightParts, sep)
	singleLine := leftRow + sep + rightRow
	out := singleLine
	if width > 0 && (width < 115 || lipgloss.Width(singleLine) > width) {
		out = leftRow + "\n" + rightRow
	}
	if m.statusNotice != "" && len(m.messages) > 0 {
		out += "\n" + " " + lipStyle(ui.RoleSuccess).Render("● "+truncateRunes(m.statusNotice, maxInt(20, width-4)))
	}
	return out
}
