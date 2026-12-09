package cmd

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/CmfH009/microgravity/internal/config"
	"github.com/CmfH009/microgravity/internal/engine"
	"github.com/CmfH009/microgravity/internal/executor"
	"github.com/CmfH009/microgravity/internal/history"
	"github.com/CmfH009/microgravity/internal/lock"
	"github.com/CmfH009/microgravity/internal/ollama"
	"github.com/CmfH009/microgravity/internal/pruner"
	"github.com/CmfH009/microgravity/internal/router"
	"github.com/CmfH009/microgravity/internal/sessions"
	"github.com/CmfH009/microgravity/internal/slash"
	"github.com/CmfH009/microgravity/internal/subagent"
	"github.com/CmfH009/microgravity/internal/ui"
	"github.com/CmfH009/microgravity/internal/updater"
	"github.com/spf13/cobra"
)

const studioAppVersion = "v2.5"

// ApprovalDecision represents the user's decision on a diff approval modal.
type ApprovalDecision int

const (
	ApprovalApprove ApprovalDecision = iota
	ApprovalReject
	ApprovalAlwaysAllow
)

// turnResultMsg is sent when an agent turn completes.
type turnResultMsg struct {
	gen      uint64
	response string
	err      error
}

// toolEventMsg delivers a live tool execution result straight into the TUI viewport.
type toolEventMsg struct {
	result executor.ToolExecutionResult
}

// streamChunkMsg is sent when a live token chunk arrives from the streaming writer.
type streamChunkMsg struct {
	chunk string
}

// stateMsg is sent when the session execution state changes.
type stateMsg struct {
	state engine.ExecutionState
}

// asyncEventMsg is sent when an asynchronous event arrives from the session.
type asyncEventMsg struct {
	event engine.AsyncEvent
}

// inputSubmittedMsg is sent when the user submits input from the input line.
type inputSubmittedMsg struct {
	text string
}

// gitStatusMsg delivers cached git branch/dirty status asynchronously.
type gitStatusMsg struct {
	branch string
	dirty  bool
	err    error
}

// localModelsMsg delivers discovered local models from Ollama, Magnitude, llama.cpp NVMe, and LM Studio.
type localModelsMsg struct {
	discovery router.LocalDiscovery
}

// approvalRequestMsg triggers the inline diff approval modal overlay.
type approvalRequestMsg struct {
	toolName   string
	filePath   string
	oldContent string
	newContent string
	replyCh    chan ApprovalDecision
}

// tickMsg drives animations and live streaming / swarm elapsed updates.
type tickMsg time.Time

var tuiSpinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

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

// tuiProgram is set by RunTUI so executeTurn and tuiStreamWriter can message the loop.
var (
	tuiProgram   *tea.Program
	tuiProgramMu sync.RWMutex
)

func setTUIProgram(p *tea.Program) {
	tuiProgramMu.Lock()
	tuiProgram = p
	tuiProgramMu.Unlock()
}

func getTUIProgram() *tea.Program {
	tuiProgramMu.RLock()
	defer tuiProgramMu.RUnlock()
	return tuiProgram
}

func sendTUIMsg(msg tea.Msg) {
	if p := getTUIProgram(); p != nil {
		p.Send(msg)
	}
}

// tuiStreamWriter bridges engine.ExecuteTurn streaming output into Bubble Tea streamChunkMsg events.
// When no Bubble Tea program is attached (e.g. unit tests), chunks are safely buffered without error.
type tuiStreamWriter struct {
	mu      sync.Mutex
	program *tea.Program
	buf     strings.Builder
}

func newTUIStreamWriter(p *tea.Program) *tuiStreamWriter {
	return &tuiStreamWriter{program: p}
}

func (w *tuiStreamWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	chunk := string(p)
	w.mu.Lock()
	w.buf.WriteString(chunk)
	prog := w.program
	if prog == nil {
		prog = getTUIProgram()
	}
	w.mu.Unlock()

	if prog != nil {
		prog.Send(streamChunkMsg{chunk: chunk})
	}
	return len(p), nil
}

func (w *tuiStreamWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// uiRenderable is a single rendered chat message.
type uiRenderable struct {
	role     engine.MessageRole
	content  string
	name     string
	args     map[string]interface{}
	duration time.Duration
	tokens   int
	success  bool
	ts       time.Time
}

// model is the Bubble Tea model for the interactive Minimalist Studio TUI.
type model struct {
	sess     *engine.Session
	ctx      context.Context
	messages []uiRenderable

	// Input editing & history
	input        string
	cursor       int // rune index within input
	inputHistory []string
	historyIdx   int
	historyDraft string

	// Live /slash autocomplete popup
	slashCursor    int
	slashDismissed bool

	// Scrollable viewport
	scrollOffset int
	autoScroll   bool

	// Streaming & turn telemetry
	status          engine.ExecutionState
	streamingText   string
	turnStartMsgIdx int
	turnStartedAt   time.Time
	firstTokenAt    time.Time
	turnGen         uint64
	turnCancel      context.CancelFunc
	liveToolCount   int
	spinnerFrame    int
	nowFn           func() time.Time
	copyClipboardFn func(text string) error
	err             error
	quitting        bool

	// Layout & rendering
	width            int
	height           int
	renderer         *ui.ArtifactRenderer
	toolsExpanded    bool
	thinkingExpanded bool

	// Theme, git & local discovery cache
	activeTheme       string
	gitBranch         string
	gitDirty          bool
	discoverModelsFn  func(ctx context.Context) router.LocalDiscovery
	discoveredLocal   router.LocalDiscovery
	localModelsLoaded bool
	activeBackend     string
	statusNotice      string

	// Optional initial interactive prompt (-i)
	pendingInitialPrompt string

	// Overlays & split-pane views
	showHelp             bool
	showSwarm            bool
	showModelPicker      bool
	modelFilter          string
	modelCursor          int
	showSessionPicker    bool
	sessionList          []sessions.SessionInfo
	sessionFilter        string
	sessionCursor        int
	listSessionsFn       func() ([]sessions.SessionInfo, error)
	showThemePicker      bool
	themeCursor          int
	showRewindPicker     bool
	checkpoints          []slash.CheckpointItem
	rewindCursor         int
	pendingApproval      *approvalRequestMsg
	alwaysAllowTools     map[string]bool
	lastApprovalDecision ApprovalDecision
	slashHandler         *slash.Handler
}

// newModel creates a Minimalist Studio TUI model wrapping an engine session.
func newModel(sess *engine.Session, ctx context.Context) *model {
	if ctx == nil {
		ctx = context.Background()
	}
	renderer, _ := ui.NewArtifactRenderer()
	ollamaURL := ""
	if sess != nil {
		ollamaURL = sess.Config.OllamaBaseURL
	}
	m := &model{
		sess:             sess,
		ctx:              ctx,
		messages:         make([]uiRenderable, 0),
		historyIdx:       -1,
		autoScroll:       true,
		status:           engine.StateIdle,
		width:            100,
		height:           30,
		renderer:         renderer,
		toolsExpanded:    false,
		thinkingExpanded: false,
		activeTheme:      ui.ActiveThemeName(),
		nowFn:            time.Now,
		copyClipboardFn:  copyToSystemClipboard,
		listSessionsFn:   func() ([]sessions.SessionInfo, error) { return sessions.NewManager().ListSessions() },
		alwaysAllowTools: make(map[string]bool),
		slashHandler:     newSlashHandler(sess, nil, true),
		discoverModelsFn: func(dctx context.Context) router.LocalDiscovery {
			return router.DiscoverLocalModels(dctx, router.DefaultDiscoveryEndpoints(ollamaURL))
		},
	}
	if sess != nil {
		m.status = sess.GetState()
		for _, msg := range sess.GetMessages() {
			m.messages = append(m.messages, messageToRenderable(msg))
		}
		m.turnStartMsgIdx = len(sess.GetMessages())
	}
	m.activeBackend = m.currentBackendTag()
	m.syncScroll()
	return m
}

func messageToRenderable(msg engine.Message) uiRenderable {
	var args map[string]interface{}
	if len(msg.ToolCalls) > 0 {
		args = msg.ToolCalls[0].Arguments
	}
	success := true
	if msg.Role == engine.RoleTool && strings.HasPrefix(strings.TrimSpace(msg.Content), "Error") {
		success = false
	}
	return uiRenderable{
		role:    msg.Role,
		content: msg.Content,
		name:    msg.Name,
		args:    args,
		success: success,
		ts:      msg.Timestamp,
	}
}

func (m *model) Init() tea.Cmd {
	cmds := []tea.Cmd{
		tickCmd(),
		drainAsyncEvents(m.sess),
		refreshGitStatusCmd(m.cwd()),
		m.refreshLocalModelsCmd(),
	}
	if p := strings.TrimSpace(m.pendingInitialPrompt); p != "" {
		m.pendingInitialPrompt = ""
		cmds = append(cmds, func() tea.Msg {
			return inputSubmittedMsg{text: p}
		})
	}
	return tea.Batch(cmds...)
}

func (m *model) now() time.Time {
	if m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

func (m *model) refreshLocalModelsCmd() tea.Cmd {
	fn := m.discoverModelsFn
	if fn == nil {
		return nil
	}
	ctx := m.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return func() tea.Msg {
		probeCtx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
		defer cancel()
		return localModelsMsg{discovery: fn(probeCtx)}
	}
}

func (m *model) openModelPicker() (tea.Model, tea.Cmd) {
	m.showModelPicker = true
	m.showSessionPicker = false
	m.modelFilter = ""
	m.modelCursor = 0
	activeID := m.activeModelName()
	for i, dm := range m.discoveredLocal.Models {
		if strings.EqualFold(dm.ID, activeID) {
			m.modelCursor = i
			break
		}
	}
	return m, m.refreshLocalModelsCmd()
}

func (m *model) activeSessionName() string {
	if m.sess != nil && strings.TrimSpace(m.sess.Config.SessionName) != "" {
		return m.sess.Config.SessionName
	}
	return "default"
}

func (m *model) openSessionPicker() (tea.Model, tea.Cmd) {
	m.showSessionPicker = true
	m.showModelPicker = false
	m.sessionFilter = ""
	m.sessionCursor = 0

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
	m.sessionList = list
	for i, s := range m.sessionList {
		if strings.EqualFold(s.Name, active) {
			m.sessionCursor = i
			break
		}
	}
	return m, nil
}

func (m *model) filteredSessions() []sessions.SessionInfo {
	q := strings.ToLower(strings.TrimSpace(m.sessionFilter))
	if q == "" {
		return m.sessionList
	}
	out := make([]sessions.SessionInfo, 0, len(m.sessionList))
	for _, s := range m.sessionList {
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
	rawFilter := strings.TrimSpace(m.sessionFilter)
	m.showSessionPicker = false
	m.sessionFilter = ""

	target := ""
	if len(filtered) > 0 {
		idx := clampInt(m.sessionCursor, 0, len(filtered)-1)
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
		m.messages = make([]uiRenderable, 0)
		sessMsgs := m.sess.GetMessages()
		for _, msg := range sessMsgs {
			m.messages = append(m.messages, messageToRenderable(msg))
		}
		m.turnStartMsgIdx = len(sessMsgs)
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

	all := m.sessionList
	filtered := m.filteredSessions()
	active := m.activeSessionName()

	var sb strings.Builder
	title := lipStyle(ui.RolePrimary).Bold(true).Render("◆ SESSIONS")
	countBadge := lipStyle(ui.RoleTextMuted).Render(fmt.Sprintf("(%d/%d)", len(filtered), len(all)))
	sb.WriteString(title + "  " + countBadge + "\n")

	filterDisplay := lipStyle(ui.RoleText).Render(m.sessionFilter) + lipgloss.NewStyle().Reverse(true).Render(" ")
	if m.sessionFilter == "" {
		filterDisplay = lipgloss.NewStyle().Reverse(true).Render(" ") + lipStyle(ui.RoleTextMuted).Render("filter sessions or type a new name to create...")
	}
	sb.WriteString(lipStyle(ui.RolePrimary).Bold(true).Render("› ") + filterDisplay + "\n")
	sb.WriteString(lipStyle(ui.RoleSeparator).Render(strings.Repeat("─", innerW)) + "\n")

	if len(filtered) == 0 {
		if newName := sanitizeSessionNameInput(m.sessionFilter); newName != "" {
			sb.WriteString(lipStyle(ui.RolePrimary).Bold(true).Render("› + ") +
				lipStyle(ui.RoleText).Bold(true).Render("Create & switch to "+newName) + "\n")
		} else {
			sb.WriteString(lipStyle(ui.RoleTextMuted).Render("No matching sessions. Type a name to create one.") + "\n")
		}
	} else {
		maxVisible := maxInt(4, minInt(12, height-9))
		cursor := clampInt(m.sessionCursor, 0, len(filtered)-1)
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

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {

	case tea.KeyMsg:
		return m.updateKey(msg)

	case tea.MouseMsg:
		switch msg.Button {
		case tea.MouseButtonWheelUp:
			m.scrollBy(-3)
		case tea.MouseButtonWheelDown:
			m.scrollBy(3)
		}
		return m, nil

	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.syncScroll()
		return m, nil

	case inputSubmittedMsg:
		return m.handleInput(msg.text)

	case localModelsMsg:
		m.discoveredLocal = msg.discovery
		m.localModelsLoaded = true
		m.activeBackend = m.currentBackendTag()
		filtered := m.filteredLocalModels()
		if len(filtered) == 0 {
			m.modelCursor = 0
		} else if m.modelFilter == "" {
			activeID := m.activeModelName()
			for i, dm := range filtered {
				if strings.EqualFold(dm.ID, activeID) {
					m.modelCursor = i
					break
				}
			}
			if m.modelCursor >= len(filtered) {
				m.modelCursor = len(filtered) - 1
			}
		} else if m.modelCursor >= len(filtered) {
			m.modelCursor = len(filtered) - 1
		}
		return m, nil

	case streamChunkMsg:
		if m.turnStartedAt.IsZero() {
			m.turnStartedAt = m.now()
		}
		if m.firstTokenAt.IsZero() && msg.chunk != "" {
			m.firstTokenAt = m.now()
		}
		m.streamingText += msg.chunk
		m.syncScroll()
		return m, nil

	case toolEventMsg:
		ev := msg.result
		m.liveToolCount++
		m.messages = append(m.messages, uiRenderable{
			role:     engine.RoleTool,
			name:     ev.ToolName,
			args:     ev.Arguments,
			duration: ev.Duration,
			success:  ev.Success,
			content:  ev.Output,
			ts:       m.now(),
		})
		m.syncScroll()
		return m, nil

	case turnResultMsg:
		if msg.gen != 0 && m.turnGen != 0 && msg.gen != m.turnGen {
			return m, nil
		}
		elapsed := time.Duration(0)
		if !m.turnStartedAt.IsZero() {
			elapsed = m.now().Sub(m.turnStartedAt)
			if elapsed < 0 {
				elapsed = 0
			}
		}
		m.status = engine.StateIdle
		if m.turnCancel != nil {
			m.turnCancel = nil
		}
		streamed := m.streamingText
		m.streamingText = ""
		m.turnStartedAt = time.Time{}
		m.firstTokenAt = time.Time{}
		liveTools := m.liveToolCount
		m.liveToolCount = 0

		if m.sess != nil {
			sessMsgs := m.sess.GetMessages()
			if m.turnStartMsgIdx < len(sessMsgs) {
				for _, sm := range sessMsgs[m.turnStartMsgIdx:] {
					if sm.Role == engine.RoleTool && liveTools > 0 {
						continue
					}
					if sm.Role == engine.RoleTool || sm.Role == engine.RoleSystem {
						m.messages = append(m.messages, messageToRenderable(sm))
					}
				}
			}
			m.turnStartMsgIdx = len(sessMsgs)
		}

		if msg.err != nil {
			m.err = msg.err
		} else {
			finalResp := msg.response
			if finalResp == "" && streamed != "" {
				finalResp = streamed
			}
			if finalResp != "" {
				m.messages = append(m.messages, uiRenderable{
					role:     engine.RoleAssistant,
					content:  finalResp,
					duration: elapsed,
					tokens:   estimateStreamTokens(finalResp),
					ts:       m.now(),
				})
				if m.sess != nil {
					_ = m.sess.SaveHistory()
				}
			}
		}
		m.syncScroll()
		return m, tea.Batch(tickCmd(), drainAsyncEvents(m.sess), refreshGitStatusCmd(m.cwd()))

	case stateMsg:
		if m.status != engine.StateIdle || msg.state != engine.StateIdle {
			m.status = msg.state
		}
		if msg.state != engine.StateIdle && m.turnStartedAt.IsZero() {
			m.turnStartedAt = m.now()
		} else if msg.state == engine.StateIdle {
			m.turnStartedAt = time.Time{}
			m.firstTokenAt = time.Time{}
		}
		return m, nil

	case asyncEventMsg:
		m.messages = append(m.messages, uiRenderable{
			role:    engine.RoleSystem,
			name:    msg.event.Topic,
			content: msg.event.Payload,
			ts:      m.now(),
		})
		m.syncScroll()
		return m, drainAsyncEvents(m.sess)

	case gitStatusMsg:
		if msg.err == nil {
			m.gitBranch = msg.branch
			m.gitDirty = msg.dirty
		}
		return m, nil

	case approvalRequestMsg:
		req := msg
		if m.alwaysAllowTools == nil {
			m.alwaysAllowTools = make(map[string]bool)
		}
		if m.alwaysAllowTools[req.toolName] || m.alwaysAllowTools["*"] {
			m.lastApprovalDecision = ApprovalAlwaysAllow
			if req.replyCh != nil {
				select {
				case req.replyCh <- ApprovalAlwaysAllow:
				default:
				}
			}
			m.messages = append(m.messages, uiRenderable{
				role:    engine.RoleSystem,
				name:    "Approval",
				content: fmt.Sprintf("Auto-approved %s on %s (session allow rule).", req.toolName, req.filePath),
				ts:      m.now(),
			})
			m.syncScroll()
			return m, nil
		}
		m.pendingApproval = &req
		return m, nil

	case tickMsg:
		m.spinnerFrame++
		if m.status != engine.StateIdle || (m.showSwarm && hasRunningSubagents()) {
			return m, tickCmd()
		}
		return m, nil
	}

	return m, nil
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

	// 1. Inline diff approval modal takes precedence.
	if m.pendingApproval != nil {
		switch key {
		case "a":
			m.resolveApproval(ApprovalApprove)
			return m, nil
		case "r", "esc":
			m.resolveApproval(ApprovalReject)
			return m, nil
		case "A":
			if m.alwaysAllowTools == nil {
				m.alwaysAllowTools = make(map[string]bool)
			}
			m.alwaysAllowTools[m.pendingApproval.toolName] = true
			m.resolveApproval(ApprovalAlwaysAllow)
			return m, nil
		default:
			return m, nil
		}
	}

	// 2. Instant Ctrl+M local model & engine switcher overlay.
	if m.showModelPicker {
		filtered := m.filteredLocalModels()
		switch key {
		case "esc":
			m.showModelPicker = false
			m.modelFilter = ""
			return m, nil
		case "up", "ctrl+p":
			if m.modelCursor > 0 {
				m.modelCursor--
			}
			return m, nil
		case "down", "ctrl+n":
			if m.modelCursor < len(filtered)-1 {
				m.modelCursor++
			}
			return m, nil
		case "backspace":
			runes := []rune(m.modelFilter)
			if len(runes) > 0 {
				m.modelFilter = string(runes[:len(runes)-1])
				m.modelCursor = 0
			}
			return m, nil
		case "ctrl+u":
			m.modelFilter = ""
			m.modelCursor = 0
			return m, nil
		case "ctrl+r":
			return m, m.refreshLocalModelsCmd()
		case "enter":
			return m.applySelectedLocalModel()
		default:
			if len(msg.Runes) > 0 {
				m.modelFilter += string(msg.Runes)
				m.modelCursor = 0
			}
			return m, nil
		}
	}

	// 2b. Interactive Ctrl+S / /sessions switcher overlay.
	if m.showSessionPicker {
		filtered := m.filteredSessions()
		switch key {
		case "esc":
			m.showSessionPicker = false
			m.sessionFilter = ""
			return m, nil
		case "up", "ctrl+p":
			if m.sessionCursor > 0 {
				m.sessionCursor--
			}
			return m, nil
		case "down", "ctrl+n":
			if m.sessionCursor < len(filtered)-1 {
				m.sessionCursor++
			}
			return m, nil
		case "backspace":
			runes := []rune(m.sessionFilter)
			if len(runes) > 0 {
				m.sessionFilter = string(runes[:len(runes)-1])
				m.sessionCursor = 0
			}
			return m, nil
		case "ctrl+u":
			m.sessionFilter = ""
			m.sessionCursor = 0
			return m, nil
		case "enter":
			return m.applySelectedSession()
		default:
			if len(msg.Runes) > 0 {
				m.sessionFilter += string(msg.Runes)
				m.sessionCursor = 0
			}
			return m, nil
		}
	}

	// 3. Interactive rewind checkpoint picker overlay.
	if m.showRewindPicker {
		switch key {
		case "esc", "q":
			m.showRewindPicker = false
			return m, nil
		case "up", "k":
			if m.rewindCursor > 0 {
				m.rewindCursor--
			}
			return m, nil
		case "down", "j":
			if m.rewindCursor < len(m.checkpoints)-1 {
				m.rewindCursor++
			}
			return m, nil
		case "enter":
			return m.applySelectedCheckpoint()
		default:
			return m, nil
		}
	}

	// 4. Interactive theme picker overlay.
	if m.showThemePicker {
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

	// 5. Help overlay.
	if m.showHelp {
		switch key {
		case "esc", "q", "enter", "f1":
			m.showHelp = false
			return m, nil
		default:
			return m, nil
		}
	}

	// 6. Global viewport scrolling & studio toggles (active in both idle and streaming states).
	switch key {
	case "ctrl+m", "alt+m", "f2":
		return m.openModelPicker()
	case "ctrl+s":
		return m.openSessionPicker()
	case "ctrl+t":
		m.thinkingExpanded = !m.thinkingExpanded
		m.syncScroll()
		return m, nil
	case "ctrl+o":
		next := !m.toolsExpanded
		m.toolsExpanded = next
		m.thinkingExpanded = next
		m.syncScroll()
		return m, nil
	case "pgup":
		m.scrollBy(-maxInt(1, m.viewportHeight()-1))
		return m, nil
	case "pgdown":
		m.scrollBy(maxInt(1, m.viewportHeight()-1))
		return m, nil
	case "ctrl+u":
		m.scrollBy(-maxInt(1, m.viewportHeight()/2))
		return m, nil
	case "ctrl+d":
		m.scrollBy(maxInt(1, m.viewportHeight()/2))
		return m, nil
	case "f1":
		m.showHelp = true
		return m, nil
	case "tab":
		if m.status == engine.StateIdle && m.slashMenuActive() {
			m.acceptSlashCompletion(false)
			return m, nil
		}
		m.toolsExpanded = !m.toolsExpanded
		m.syncScroll()
		return m, nil
	}

	// Only accept prompt editing when idle; allow Esc to cancel an active turn cleanly.
	if m.status != engine.StateIdle {
		if key == "esc" {
			m.cancelActiveTurn()
		}
		return m, nil
	}

	// Alt+1 / Alt+2 / Alt+3 fills welcome starter prompts when input is empty on the welcome screen.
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

	// 7. Live /slash autocomplete popup navigation while typing a slash command.
	if m.slashMenuActive() {
		matches := m.slashSuggestions()
		switch key {
		case "esc":
			m.slashDismissed = true
			return m, nil
		case "up":
			if m.slashCursor > 0 {
				m.slashCursor--
			} else if len(matches) > 0 {
				m.slashCursor = len(matches) - 1
			}
			return m, nil
		case "down":
			if m.slashCursor < len(matches)-1 {
				m.slashCursor++
			} else {
				m.slashCursor = 0
			}
			return m, nil
		case "enter":
			if len(matches) > 0 {
				idx := clampInt(m.slashCursor, 0, len(matches)-1)
				chosen := matches[idx]
				if !strings.EqualFold(strings.TrimSpace(m.input), chosen.Name) {
					if slashCommandsWithRequiredArg[chosen.Name] {
						m.acceptSlashCompletion(true)
						return m, nil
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
					return m.handleInput(chosen.Name)
				}
			}
		}
	}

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

func (m *model) applySelectedLocalModel() (tea.Model, tea.Cmd) {
	filtered := m.filteredLocalModels()
	m.showModelPicker = false
	m.modelFilter = ""
	if len(filtered) == 0 {
		return m, nil
	}
	idx := clampInt(m.modelCursor, 0, len(filtered)-1)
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

func (m *model) filteredLocalModels() []router.DiscoveredModel {
	all := m.discoveredLocal.Models
	if len(all) == 0 {
		return nil
	}
	query := strings.ToLower(strings.TrimSpace(m.modelFilter))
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
				m.messages = make([]uiRenderable, 0)
				sessMsgs := m.sess.GetMessages()
				for _, msg := range sessMsgs {
					m.messages = append(m.messages, messageToRenderable(msg))
				}
				m.turnStartMsgIdx = len(sessMsgs)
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

func (m *model) cancelActiveTurn() {
	elapsed := time.Duration(0)
	if !m.turnStartedAt.IsZero() {
		elapsed = m.now().Sub(m.turnStartedAt)
		if elapsed < 0 {
			elapsed = 0
		}
	}
	if m.turnCancel != nil {
		m.turnCancel()
		m.turnCancel = nil
	}
	m.turnGen++
	partial := strings.TrimSpace(m.streamingText)
	m.streamingText = ""
	m.turnStartedAt = time.Time{}
	m.firstTokenAt = time.Time{}
	m.liveToolCount = 0
	m.status = engine.StateIdle
	m.err = nil
	if m.sess != nil {
		m.sess.SetState(engine.StateIdle)
	}
	if partial != "" {
		m.messages = append(m.messages, uiRenderable{
			role:     engine.RoleAssistant,
			content:  partial + "\n\n_(cancelled)_",
			duration: elapsed,
			tokens:   estimateStreamTokens(partial),
			ts:       m.now(),
		})
	} else {
		m.messages = append(m.messages, uiRenderable{
			role:    engine.RoleSystem,
			name:    "Cancelled",
			content: "Generation cancelled.",
			ts:      m.now(),
		})
	}
	m.syncScroll()
}

func (m *model) copyLastAssistantResponse(arg string) {
	var raw string
	for i := len(m.messages) - 1; i >= 0; i-- {
		if m.messages[i].role == engine.RoleAssistant && strings.TrimSpace(m.messages[i].content) != "" {
			raw = m.messages[i].content
			break
		}
	}
	if raw == "" {
		m.err = fmt.Errorf("no assistant response to copy yet")
		return
	}

	mode := strings.ToLower(strings.TrimSpace(arg))
	var payload string
	var label string

	if mode == "" {
		_, answer, _ := ui.SplitThinkingBlocks(raw)
		payload = strings.TrimSpace(answer)
		if payload == "" {
			payload = strings.TrimSpace(raw)
		}
		label = "last response"
	} else {
		blocks := ui.ExtractCodeBlocks(raw)
		if len(blocks) == 0 {
			m.err = fmt.Errorf("no fenced code blocks found in the last assistant response")
			return
		}
		if mode == "code" || mode == "last" {
			chosen := blocks[len(blocks)-1]
			payload = chosen.Code
			label = "last code block"
			if chosen.Language != "" {
				label = fmt.Sprintf("last %s code block", chosen.Language)
			}
		} else if idx, err := strconv.Atoi(mode); err == nil && idx >= 1 && idx <= len(blocks) {
			chosen := blocks[idx-1]
			payload = chosen.Code
			label = fmt.Sprintf("code block #%d", idx)
			if chosen.Language != "" {
				label = fmt.Sprintf("%s code block #%d", chosen.Language, idx)
			}
		} else {
			m.err = fmt.Errorf("invalid /copy argument %q (use /copy, /copy code, or /copy 1..%d)", arg, len(blocks))
			return
		}
	}

	copyFn := m.copyClipboardFn
	if copyFn == nil {
		copyFn = copyToSystemClipboard
	}
	if err := copyFn(payload); err != nil {
		m.err = fmt.Errorf("clipboard copy failed: %w", err)
		return
	}
	m.err = nil
	m.messages = append(m.messages, uiRenderable{
		role:    engine.RoleSystem,
		name:    "Clipboard",
		content: fmt.Sprintf("Copied %s (%d chars) to clipboard.", label, len([]rune(payload))),
		ts:      m.now(),
	})
	m.syncScroll()
}

func (m *model) exportTranscript(arg string) {
	if len(m.messages) == 0 {
		m.err = fmt.Errorf("nothing to export yet")
		return
	}

	includeThinking := false
	var pathParts []string
	for _, tok := range strings.Fields(arg) {
		if tok == "--thinking" || tok == "--include-thinking" {
			includeThinking = true
			continue
		}
		pathParts = append(pathParts, tok)
	}

	outPath := strings.TrimSpace(strings.Join(pathParts, " "))
	if outPath == "" {
		stamp := m.now().Format("20060102-150405")
		outPath = filepath.Join(m.cwd(), fmt.Sprintf("microgravity-%s-%s.md", sanitizeSessionNameInput(m.activeSessionName()), stamp))
	} else if !filepath.IsAbs(outPath) {
		outPath = filepath.Join(m.cwd(), outPath)
	}

	if dir := filepath.Dir(outPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			m.err = fmt.Errorf("export mkdir failed: %w", err)
			return
		}
	}

	var sb strings.Builder
	sb.WriteString("# Microgravity Transcript\n\n")
	sb.WriteString(fmt.Sprintf("- **Session**: %s\n", m.activeSessionName()))
	sb.WriteString(fmt.Sprintf("- **Model**: %s [%s]\n", m.displayModelName(), m.currentBackendTag()))
	sb.WriteString(fmt.Sprintf("- **Exported**: %s\n\n---\n\n", m.now().Format(time.RFC3339)))

	for _, msg := range m.messages {
		switch msg.role {
		case engine.RoleUser:
			sb.WriteString("## User\n\n")
			sb.WriteString(strings.TrimSpace(msg.content) + "\n\n")
		case engine.RoleAssistant:
			sb.WriteString("## Assistant\n\n")
			thinking, answer, _ := ui.SplitThinkingBlocks(msg.content)
			if includeThinking && strings.TrimSpace(thinking) != "" {
				sb.WriteString("<details><summary>Reasoning</summary>\n\n")
				sb.WriteString(strings.TrimSpace(thinking) + "\n\n</details>\n\n")
			}
			body := strings.TrimSpace(answer)
			if body == "" && thinking == "" {
				body = strings.TrimSpace(msg.content)
			}
			if body != "" {
				sb.WriteString(body + "\n\n")
			}
		case engine.RoleTool:
			status := "ok"
			if !msg.success {
				status = "error"
			}
			sb.WriteString(fmt.Sprintf("### Tool: %s (%s)\n\n```\n%s\n```\n\n", msg.name, status, strings.TrimSpace(msg.content)))
		}
	}

	if err := os.WriteFile(outPath, []byte(sb.String()), 0644); err != nil {
		m.err = fmt.Errorf("export write failed: %w", err)
		return
	}
	m.err = nil
	m.messages = append(m.messages, uiRenderable{
		role:    engine.RoleSystem,
		name:    "Export",
		content: fmt.Sprintf("Exported transcript (%d messages) to %s", len(m.messages), outPath),
		ts:      m.now(),
	})
	m.syncScroll()
}

func copyToSystemClipboard(text string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("clip")
	case "darwin":
		cmd = exec.Command("pbcopy")
	default:
		if _, err := exec.LookPath("wl-copy"); err == nil {
			cmd = exec.Command("wl-copy")
		} else if _, err := exec.LookPath("xclip"); err == nil {
			cmd = exec.Command("xclip", "-selection", "clipboard")
		} else if _, err := exec.LookPath("xsel"); err == nil {
			cmd = exec.Command("xsel", "--clipboard", "--input")
		} else {
			return fmt.Errorf("no clipboard utility found (clip, pbcopy, wl-copy, xclip, or xsel)")
		}
	}
	cmd.Stdin = strings.NewReader(text)
	return cmd.Run()
}

func (m *model) executeTurn(turnCtx context.Context, gen uint64, input string) {
	if m.sess == nil {
		sendTUIMsg(turnResultMsg{gen: gen, err: fmt.Errorf("session is nil")})
		return
	}

	sw := newTUIStreamWriter(getTUIProgram())
	resp, err := m.sess.ExecuteTurn(turnCtx, input, nil, sw)
	m.sess.SetState(engine.StateIdle)

	sendTUIMsg(turnResultMsg{gen: gen, response: resp, err: err})
}

func (m *model) applySelectedCheckpoint() (tea.Model, tea.Cmd) {
	m.showRewindPicker = false
	if len(m.checkpoints) == 0 || m.rewindCursor < 0 || m.rewindCursor >= len(m.checkpoints) {
		return m, nil
	}

	selected := m.checkpoints[m.rewindCursor]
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
		body = ui.RenderDiffApprovalModal(req.toolName, req.filePath, req.oldContent, req.newContent, totalW)
	case m.showModelPicker:
		body = m.renderModelPicker(totalW, vpH)
	case m.showSessionPicker:
		body = m.renderSessionPicker(totalW, vpH)
	case m.showRewindPicker:
		body = m.renderRewindPicker(totalW, vpH)
	case m.showThemePicker:
		body = m.renderThemePicker(totalW, vpH)
	case m.showHelp:
		body = m.renderHelp(totalW)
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
	if slashPopup != "" {
		sb.WriteString(slashPopup + "\n")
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

func (m *model) viewportHeightFor(totalW, totalH int) int {
	inputLines := strings.Count(m.input, "\n") + 1
	if inputLines > 6 {
		inputLines = 6
	}
	composerHeight := inputLines + 2 // top & bottom rounded frame borders
	statusLines := strings.Count(m.renderStatusBar(totalW, 0, 0), "\n") + 1
	popupLines := 0
	if m.slashMenuActive() {
		popupLines = strings.Count(m.renderSlashPopup(totalW), "\n") + 1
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
	if len(m.messages) == 0 && m.streamingText == "" && m.status == engine.StateIdle {
		return m.renderWelcome(width)
	}

	var sb strings.Builder
	for _, r := range m.messages {
		sb.WriteString(m.renderMessage(r, width))
		sb.WriteString("\n")
	}

	gutter := lipStyle(ui.RoleBorder).Render("│ ")
	elapsed, tokPerSec := m.liveStreamStats()

	if m.streamingText != "" {
		wrapW := maxInt(20, width-4)
		meta := fmt.Sprintf("streaming · %.1fs · %.1f tok/s", elapsed.Seconds(), tokPerSec)
		sb.WriteString(gutter + lipStyle(ui.RolePrimary).Bold(true).Render("◆ Assistant") + "  " + lipStyle(ui.RoleTextMuted).Render(meta) + "\n")

		thinking, answer, inProgress := ui.SplitThinkingBlocks(m.streamingText)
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
	sb.WriteString(mutedStyle.Render(truncateRunes("Ctrl+M switch model · / commands · F1 shortcuts", innerW)))

	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(ui.RoleColor(ui.RoleBorder)).
		Padding(1, 2).
		Width(boxW).
		Render(sb.String())
}

func (m *model) renderMessage(r uiRenderable, width int) string {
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
		if thinking != "" {
			sb.WriteString(ui.RenderThinkingBlock(thinking, m.thinkingExpanded, false, wrapW) + "\n")
		}

		bodyText := answer
		if bodyText == "" && thinking == "" {
			bodyText = r.content
		}
		if bodyText != "" {
			rendered := ""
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
			sb.WriteString(rendered + "\n")
		}
		return sb.String()

	case engine.RoleTool:
		toolName := r.name
		if toolName == "" {
			toolName = "tool"
		}
		return ui.RenderCollapsibleToolCard(toolName, r.args, r.duration, r.success, r.content, m.toolsExpanded) + "\n"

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

func (m *model) renderInput(width int) string {
	boxW := maxInt(32, width-2)
	innerW := maxInt(16, boxW-6)
	prompt := lipStyle(ui.RolePrimary).Bold(true).Render("› ")
	runes := []rune(m.input)
	cur := clampInt(m.cursor, 0, len(runes))

	textStyle := lipStyle(ui.RoleText)
	cursorStyle := lipgloss.NewStyle().Reverse(true)

	var body string
	if len(runes) == 0 {
		placeholder := lipStyle(ui.RoleTextMuted).Render(truncateRunes("Ask anything, or type / for commands...", innerW-2))
		body = prompt + cursorStyle.Render(" ") + placeholder
	} else {
		body = renderWrappedComposer(runes, cur, innerW, prompt, textStyle, cursorStyle)
	}

	borderColor := ui.RoleColor(ui.RoleBorder)
	if m.status == engine.StateIdle && len(runes) > 0 {
		borderColor = ui.RoleColor(ui.RolePrimary)
	}

	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(borderColor).
		Padding(0, 1).
		Width(boxW).
		Render(body)
}

func renderWrappedComposer(runes []rune, cur, innerW int, prompt string, textStyle, cursorStyle lipgloss.Style) string {
	if innerW < 8 {
		innerW = 8
	}
	var lines []string
	var lineBuf strings.Builder
	col := 0

	flushLine := func() {
		lines = append(lines, lineBuf.String())
		lineBuf.Reset()
		col = 0
	}

	for i, r := range runes {
		if r == '\n' {
			if i == cur {
				lineBuf.WriteString(cursorStyle.Render(" "))
			}
			flushLine()
			continue
		}
		if col >= innerW {
			flushLine()
		}
		if i == cur {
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
		lineBuf.WriteString(cursorStyle.Render(" "))
	}
	lines = append(lines, lineBuf.String())

	var sb strings.Builder
	sb.WriteString(prompt + lines[0])
	for _, l := range lines[1:] {
		sb.WriteString("\n  " + l)
	}
	return sb.String()
}

func (m *model) renderKeybindFooter(width int) string {
	var hints string
	if m.status != engine.StateIdle {
		hints = "Esc cancel · Ctrl+O tools · Ctrl+T thinking · PgUp/PgDn scroll"
		if width < 76 {
			hints = truncateRunes("Esc cancel · Ctrl+O tools · Ctrl+T thinking", maxInt(20, width-2))
		}
		return " " + lipStyle(ui.RoleTextMuted).Render(hints)
	}
	hints = "Enter send · Alt+Enter newline · Ctrl+M models · Ctrl+O tools · Ctrl+T thinking · / commands"
	if width < 96 {
		hints = "Enter send · Alt+Enter newline · Ctrl+M models · Ctrl+O tools · / commands"
	}
	if width < 76 {
		hints = truncateRunes("Enter send · Ctrl+M models · Ctrl+O tools · / commands", maxInt(20, width-2))
	}
	return " " + lipStyle(ui.RoleTextMuted).Render(hints)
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

func (m *model) activeModelName() string {
	if m.sess == nil {
		return "local"
	}
	if m.sess.Config.ActiveModel != "" {
		return m.sess.Config.ActiveModel
	}
	if m.sess.Config.CloudModelName != "" {
		return m.sess.Config.CloudModelName
	}
	if m.sess.Config.LocalModelName != "" {
		return m.sess.Config.LocalModelName
	}
	return "default"
}

func (m *model) displayModelName() string {
	raw := m.activeModelName()
	for _, dm := range m.discoveredLocal.Models {
		if strings.EqualFold(dm.ID, raw) {
			return shortDisplayForDiscovered(dm)
		}
	}
	return ui.FormatShortModelName(raw)
}

func (m *model) currentBackendTag() string {
	if m.sess == nil {
		return "local"
	}
	activeID := m.activeModelName()
	for _, dm := range m.discoveredLocal.Models {
		if strings.EqualFold(dm.ID, activeID) && dm.Backend != "" {
			return formatBackendTag(dm.Backend)
		}
	}
	if m.activeBackend != "" && m.sess.IsLocalRoute() {
		// Verify cached backend still agrees with OpenAIBaseURL presence.
		if (m.sess.Config.OpenAIBaseURL == "" && m.activeBackend == "ollama") ||
			(m.sess.Config.OpenAIBaseURL != "" && m.activeBackend != "ollama") {
			return m.activeBackend
		}
	}
	if url := strings.ToLower(strings.TrimSpace(m.sess.Config.OpenAIBaseURL)); url != "" {
		switch {
		case strings.Contains(url, ":10100") || strings.Contains(url, "/inference/v1"):
			return "magnitude"
		case strings.Contains(url, ":11435"):
			return "nvme"
		case strings.Contains(url, ":1234"):
			return "lm-studio"
		default:
			return "openai-local"
		}
	}
	if m.sess.IsLocalRoute() {
		return "ollama"
	}
	return "cloud"
}

func (m *model) isLocalRoute() bool {
	if m.sess == nil {
		return false
	}
	return m.sess.IsLocalRoute()
}

func (m *model) liveStreamStats() (elapsed time.Duration, tokPerSec float64) {
	if m.turnStartedAt.IsZero() {
		return 0, 0
	}
	now := m.now()
	elapsed = now.Sub(m.turnStartedAt)
	if elapsed < 0 {
		elapsed = 0
	}
	if m.streamingText != "" {
		ref := m.firstTokenAt
		if ref.IsZero() {
			ref = m.turnStartedAt
		}
		genSec := now.Sub(ref).Seconds()
		if genSec < 0.1 {
			genSec = elapsed.Seconds()
		}
		if genSec < 0.1 {
			genSec = 0.1
		}
		tokPerSec = float64(estimateStreamTokens(m.streamingText)) / genSec
	}
	return elapsed, tokPerSec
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
	rightParts := []string{
		"State:" + stateStyle.Render(stateText),
		fmt.Sprintf("Turns:%d", len(m.messages)),
		"Tools:" + lipStyle(ui.RoleTextMuted).Render(toolsMode),
		scrollBadge,
	}

	sep := lipStyle(ui.RoleSeparator).Render(" │ ")
	leftRow := strings.Join(leftParts, sep)
	rightRow := strings.Join(rightParts, sep)
	singleLine := leftRow + sep + rightRow
	if width > 0 && (width < 115 || lipgloss.Width(singleLine) > width) {
		return leftRow + "\n" + rightRow
	}
	return singleLine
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
	sb.WriteString(title + "  " + countBadge + "\n")

	filterDisplay := lipStyle(ui.RoleText).Render(m.modelFilter) + lipgloss.NewStyle().Reverse(true).Render(" ")
	if m.modelFilter == "" {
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
			sb.WriteString(lipStyle(ui.RoleTextMuted).Render(fmt.Sprintf("No local models match %q.", m.modelFilter)) + "\n")
		}
	} else {
		maxVisible := maxInt(4, minInt(12, height-9))
		cursor := clampInt(m.modelCursor, 0, len(filtered)-1)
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

func (m *model) renderRewindPicker(width, height int) string {
	boxW := minInt(maxInt(48, width-4), 100)
	innerW := boxW - 6

	var sb strings.Builder
	sb.WriteString(lipStyle(ui.RoleHighlight).Bold(true).Render("◆ REWIND CHECKPOINT PICKER") + "\n")
	sb.WriteString(lipStyle(ui.RoleSeparator).Render(strings.Repeat("─", maxInt(20, innerW))) + "\n")

	if len(m.checkpoints) == 0 {
		sb.WriteString(lipStyle(ui.RoleTextMuted).Render("No git checkpoints found for this session.") + "\n")
	} else {
		for i, cp := range m.checkpoints {
			prefix := "  "
			lineStyle := lipStyle(ui.RoleText)
			if i == m.rewindCursor {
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

func (m *model) renderHelp(width int) string {
	help := slash.HelpText() + `

Studio shortcuts:
  Ctrl+M / Alt+M / F2                   - Open local model & engine switcher
  Ctrl+S / /sessions                    - Open session switcher & create sessions
  /                                     - Open live slash command autocomplete
  Esc (while streaming)                 - Cancel in-flight generation cleanly
  Alt+1 / Alt+2 / Alt+3                 - Fill welcome starter prompt
  Ctrl+T                                - Expand/collapse <think> reasoning blocks
  Ctrl+O / Tab                          - Expand/collapse tool cards & reasoning
  F1                                    - Show/hide this help
  PgUp/PgDn, Ctrl+U/Ctrl+D, Mouse Wheel - Scroll message viewport
  Alt+Enter / Ctrl+J                    - Insert newline in composer
  Up / Down                             - Recall previous prompts
  Ctrl+C                                - Quit`

	boxW := minInt(maxInt(52, width-4), 96)
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(ui.RoleColor(ui.RolePrimary)).
		Padding(1, 2).
		Width(boxW).
		Foreground(ui.RoleColor(ui.RoleTextMuted)).
		Render(help)
}

func (m *model) cwd() string {
	if m.sess != nil && m.sess.Config.Cwd != "" {
		return m.sess.Config.Cwd
	}
	wd, _ := os.Getwd()
	return wd
}

func formatBackendTag(backend string) string {
	switch strings.ToLower(strings.TrimSpace(backend)) {
	case "llamacpp-nvme", "nvme":
		return "nvme"
	case "ollama":
		return "ollama"
	case "magnitude":
		return "magnitude"
	case "lm-studio", "lmstudio":
		return "lm-studio"
	case "":
		return "local"
	default:
		return strings.ToLower(strings.TrimSpace(backend))
	}
}

func formatBackendBreakdown(counts map[string]int) string {
	if len(counts) == 0 {
		return ""
	}
	order := []string{"ollama", "magnitude", "llamacpp-nvme", "lm-studio"}
	parts := make([]string, 0, len(counts))
	seen := make(map[string]bool)
	for _, b := range order {
		if n := counts[b]; n > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", formatBackendTag(b), n))
			seen[b] = true
		}
	}
	for b, n := range counts {
		if !seen[b] && n > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", formatBackendTag(b), n))
		}
	}
	return strings.Join(parts, " · ")
}

func shortDisplayForDiscovered(dm router.DiscoveredModel) string {
	name := strings.TrimSpace(dm.Name)
	lower := strings.ToLower(name)
	if name != "" && name != dm.ID &&
		!strings.HasPrefix(lower, "hf:") &&
		!strings.HasPrefix(lower, "local:") &&
		!strings.HasSuffix(lower, ".gguf") &&
		!strings.Contains(name, "/") {
		return name
	}
	return ui.FormatShortModelName(dm.ID)
}

func estimateStreamTokens(text string) int {
	if len(text) == 0 {
		return 0
	}
	return maxInt(1, (len([]rune(text))+3)/4)
}

func refreshGitStatusCmd(repoDir string) tea.Cmd {
	return func() tea.Msg {
		if repoDir == "" {
			return gitStatusMsg{err: fmt.Errorf("no repo dir")}
		}
		branchCmd := exec.Command("git", "rev-parse", "--abbrev-ref", "HEAD")
		branchCmd.Dir = repoDir
		var out bytes.Buffer
		branchCmd.Stdout = &out
		if err := branchCmd.Run(); err != nil {
			return gitStatusMsg{err: err}
		}
		branch := strings.TrimSpace(out.String())

		dirtyCmd := exec.Command("git", "status", "--porcelain")
		dirtyCmd.Dir = repoDir
		var dirtyOut bytes.Buffer
		dirtyCmd.Stdout = &dirtyOut
		dirty := false
		if err := dirtyCmd.Run(); err == nil {
			dirty = strings.TrimSpace(dirtyOut.String()) != ""
		}
		return gitStatusMsg{branch: branch, dirty: dirty}
	}
}

func hasRunningSubagents() bool {
	for _, s := range subagent.GetManager().List() {
		if s.State == subagent.StateRunning || s.Status == "RUNNING" {
			return true
		}
	}
	return false
}

// tickCmd drives spinner animation and live streaming/swarm elapsed updates.
func tickCmd() tea.Cmd {
	return tea.Tick(120*time.Millisecond, func(t time.Time) tea.Msg {
		return tickMsg(t)
	})
}

func drainAsyncEvents(sess *engine.Session) tea.Cmd {
	if sess == nil || sess.AsyncEvents == nil {
		return nil
	}
	return func() tea.Msg {
		select {
		case ev := <-sess.AsyncEvents:
			return asyncEventMsg{event: ev}
		default:
			return nil
		}
	}
}

func lipStyle(role ui.ThemeRole) lipgloss.Style {
	return lipgloss.NewStyle().Foreground(ui.RoleColor(role))
}

func wrapText(text string, width int) string {
	if width <= 0 {
		width = 80
	}
	var lines []string
	for _, para := range strings.Split(text, "\n") {
		runes := []rune(para)
		for len(runes) > width {
			lines = append(lines, string(runes[:width]))
			runes = runes[width:]
		}
		lines = append(lines, string(runes))
	}
	return strings.Join(lines, "\n")
}

func truncateRunes(s string, maxLen int) string {
	if maxLen <= 3 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	return string(runes[:maxLen-3]) + "..."
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// RunTUI starts the Minimalist Studio Bubble Tea program with the given engine session.
func RunTUI(sess *engine.Session, ctx context.Context) error {
	return runTUIWithInitialPrompt(sess, ctx, "")
}

func runTUIWithInitialPrompt(sess *engine.Session, ctx context.Context, firstPrompt string) error {
	m := newModel(sess, ctx)
	m.pendingInitialPrompt = strings.TrimSpace(firstPrompt)
	p := tea.NewProgram(
		m,
		tea.WithAltScreen(),
		tea.WithMouseCellMotion(),
	)
	setTUIProgram(p)
	defer setTUIProgram(nil)

	// Wire live tool events & state transitions into Bubble Tea and silence direct
	// stdout tool-card prints so the alternate screen buffer is never corrupted.
	if sess != nil {
		sess.SetOnStateChange(func(st engine.ExecutionState) {
			sendTUIMsg(stateMsg{state: st})
		})
		defer sess.SetOnStateChange(nil)

		if sess.Config.Executor != nil {
			sess.Config.Executor.SetSuppressStdout(true)
			sess.Config.Executor.SetOnToolEvent(func(ev executor.ToolExecutionResult) {
				sendTUIMsg(toolEventMsg{result: ev})
			})
			defer func() {
				sess.Config.Executor.SetOnToolEvent(nil)
				sess.Config.Executor.SetSuppressStdout(false)
			}()
		}
	}

	// Handle SIGINT/SIGTERM for graceful shutdown without leaking goroutines.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	done := make(chan struct{})
	defer func() {
		signal.Stop(sigCh)
		close(done)
	}()
	go func() {
		select {
		case <-sigCh:
			p.Quit()
		case <-done:
		}
	}()

	finalModel, err := p.Run()
	if err != nil {
		return fmt.Errorf("TUI error: %w", err)
	}
	if fm, ok := finalModel.(*model); ok && fm.quitting {
		ui.PrintGoodbye()
	}
	return nil
}

var (
	tuiModelName   string
	tuiBaseURL     string
	tuiCloudModel  string
	tuiMCPServers  []string
	tuiSessionName string
)

var tuiCmd = &cobra.Command{
	Use:   "tui",
	Short: "Start the interactive Minimalist Studio Bubble Tea TUI (default for 'mg')",
	Run: func(cmd *cobra.Command, args []string) {
		ctx := context.Background()
		activeSessionName := tuiSessionName
		if sessionName != "" && sessionName != "default" && (activeSessionName == "" || activeSessionName == "default") {
			activeSessionName = sessionName
		}
		if activeSessionName == "" {
			activeSessionName = "default"
		}
		history.CurrentSession = activeSessionName

		// Prevent multiple CLI instances blocking Ollama
		sessionLock, err := lock.Acquire("session")
		if err == nil {
			defer sessionLock.Release()
		}

		notifyChan := make(chan string, 10)

		cfgDisk, _ := config.LoadConfig()
		resolved := router.ResolveConfig(router.ConfigInput{
			Config:          cfgDisk,
			LocalFlag:       rootLocal,
			RoutingMode:     rootRoutingMode,
			ModelFlag:       rootModel,
			LocalModel:      tuiModelName,
			CloudModel:      tuiCloudModel,
			LocalFastModel:  rootLocalFastModel,
			LocalHeavyModel: rootLocalHeavyModel,
			OpenAIBaseURL:   rootBaseURL,
		})

		opts := SessionOptions{
			SessionName:      activeSessionName,
			ActiveModel:      resolved.ActiveModel,
			LocalModelName:   resolved.LocalModel,
			CloudModelName:   resolved.CloudModel,
			OllamaBaseURL:    tuiBaseURL,
			Mode:             rootMode,
			Effort:           rootEffort,
			AutoApprove:      rootDangerouslySkip,
			DisableSlash:     rootDisableSlash,
			ExplicitProvider: resolved.ExplicitProvider,
			RoutingMode:      string(resolved.RoutingMode),
			LocalFastModel:   resolved.LocalFastModel,
			LocalHeavyModel:  resolved.LocalHeavyModel,
			OpenAIBaseURL:    resolved.OpenAIBaseURL,
			OpenAIAPIKey:     resolved.OpenAIAPIKey,
			OpenAIModel:      resolved.OpenAIModel,
			MCPServers:       tuiMCPServers,
			NotifyChan:       notifyChan,
			AddDirs:          rootAddDirs,
			Sandbox:          rootSandbox,
			DryRun:           rootDryRun,
			ExplicitModel:    strings.TrimSpace(rootModel) != "" || strings.TrimSpace(tuiModelName) != "",
			ExplicitBaseURL:  strings.TrimSpace(rootBaseURL) != "",
		}

		sess, cleanup, err := BuildEngineSession(ctx, opts)
		if err != nil {
			fmt.Println(ui.PrintError(err))
			return
		}
		defer cleanup()

		_ = sess.LoadSavedHistory()

		if sess.Config.OpenAIBaseURL == "" {
			ollama.EnsureOllama()
			ollamaClient := ollama.NewClient(sess.Config.OllamaBaseURL)
			daemon := updater.NewDaemon(ollamaClient, sess.Config.LocalModelName)
			daemon.Start()
			defer daemon.Stop()
		}

		firstPrompt := initialPrompt
		initialPrompt = ""

		if err := runTUIWithInitialPrompt(sess, ctx, firstPrompt); err != nil {
			fmt.Fprintf(os.Stderr, "%s\n", ui.PrintError(err))
		}
	},
}

func init() {
	tuiCmd.Flags().StringVarP(&tuiModelName, "model", "m", "", "Local model name to use (auto-discovers installed user models when empty)")
	tuiCmd.Flags().StringVarP(&tuiBaseURL, "url", "u", "http://localhost:11434", "Ollama API base URL")
	tuiCmd.Flags().StringVarP(&tuiCloudModel, "cloud-model", "c", "gemini-3.6-flash", "Cloud Gemini model to use")
	tuiCmd.Flags().StringArrayVarP(&tuiMCPServers, "mcp-server", "s", []string{}, "Command to start an MCP stdio server (can be used multiple times)")
	tuiCmd.Flags().StringVar(&tuiSessionName, "session", "default", "Chat session name to resume")
	rootCmd.AddCommand(tuiCmd)
}
