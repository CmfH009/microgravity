package cmd

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/CmfH009/microgravity/internal/config"
	"github.com/CmfH009/microgravity/internal/engine"
	"github.com/CmfH009/microgravity/internal/executor"
	"github.com/CmfH009/microgravity/internal/history"
	"github.com/CmfH009/microgravity/internal/lock"
	"github.com/CmfH009/microgravity/internal/ollama"
	"github.com/CmfH009/microgravity/internal/router"
	"github.com/CmfH009/microgravity/internal/sessions"
	"github.com/CmfH009/microgravity/internal/slash"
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
	gen   uint64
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

// tuiDispatcher decouples external callers (onStateChange, tool events, stream
// chunks) from Bubble Tea's synchronous p.Send channel so calling sendTUIMsg
// from inside Update() never deadlocks the event loop.
type tuiDispatcher struct {
	program *tea.Program
	ch      chan tea.Msg
	done    chan struct{}
	once    sync.Once
}

func newTUIDispatcher(p *tea.Program) *tuiDispatcher {
	d := &tuiDispatcher{
		program: p,
		ch:      make(chan tea.Msg, 512),
		done:    make(chan struct{}),
	}
	go func() {
		for {
			select {
			case <-d.done:
				return
			case msg := <-d.ch:
				d.program.Send(msg)
			}
		}
	}()
	return d
}

func (d *tuiDispatcher) stop() {
	if d != nil {
		d.once.Do(func() {
			close(d.done)
		})
	}
}

func (d *tuiDispatcher) send(msg tea.Msg) {
	if d == nil {
		return
	}
	select {
	case <-d.done:
		return
	case d.ch <- msg:
		return
	default:
		go func() {
			select {
			case <-d.done:
			case d.ch <- msg:
			}
		}()
	}
}

// tuiProgram and tuiDisp are set by RunTUI so executeTurn and tuiStreamWriter can message the loop.
var (
	tuiProgram   *tea.Program
	tuiDisp      *tuiDispatcher
	tuiProgramMu sync.RWMutex
)

func setTUIProgram(p *tea.Program) {
	tuiProgramMu.Lock()
	if tuiDisp != nil {
		tuiDisp.stop()
		tuiDisp = nil
	}
	tuiProgram = p
	if p != nil {
		tuiDisp = newTUIDispatcher(p)
	}
	tuiProgramMu.Unlock()
}

func getTUIProgram() *tea.Program {
	tuiProgramMu.RLock()
	defer tuiProgramMu.RUnlock()
	return tuiProgram
}

func sendTUIMsg(msg tea.Msg) {
	tuiProgramMu.RLock()
	disp := tuiDisp
	tuiProgramMu.RUnlock()
	if disp != nil {
		disp.send(msg)
	}
}

// tuiStreamWriter bridges engine.ExecuteTurn streaming output into Bubble Tea streamChunkMsg events.
// When no Bubble Tea program is attached (e.g. unit tests), chunks are safely buffered without error.
type tuiStreamWriter struct {
	mu      sync.Mutex
	program *tea.Program
	gen     uint64
	buf     strings.Builder
}

func newTUIStreamWriter(p *tea.Program) *tuiStreamWriter {
	return &tuiStreamWriter{program: p}
}

func newTUIStreamWriterWithGen(p *tea.Program, gen uint64) *tuiStreamWriter {
	return &tuiStreamWriter{program: p, gen: gen}
}

func (w *tuiStreamWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	chunk := string(p)
	w.mu.Lock()
	w.buf.WriteString(chunk)
	prog := w.program
	gen := w.gen
	w.mu.Unlock()

	msg := streamChunkMsg{gen: gen, chunk: chunk}
	if prog != nil {
		prog.Send(msg)
	} else {
		sendTUIMsg(msg)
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
			router.EnsureMagnitude(dctx, "")
			return router.DiscoverLocalModels(dctx, router.DefaultDiscoveryEndpoints(ollamaURL))
		},
	}
	if sess != nil {
		m.status = sess.GetState()
		m.reloadSessionMessages()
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

func (m *model) reloadSessionMessages() {
	if m.sess == nil {
		return
	}
	m.messages = make([]uiRenderable, 0)
	sessMsgs := m.sess.GetMessages()
	for _, msg := range sessMsgs {
		m.messages = append(m.messages, messageToRenderable(msg))
	}
	m.turnStartMsgIdx = len(sessMsgs)
}

func (m *model) turnElapsed() time.Duration {
	if m.turnStartedAt.IsZero() {
		return 0
	}
	elapsed := m.now().Sub(m.turnStartedAt)
	if elapsed < 0 {
		return 0
	}
	return elapsed
}

func (m *model) resetTurnState() {
	m.streamingText = ""
	m.turnStartedAt = time.Time{}
	m.firstTokenAt = time.Time{}
	m.liveToolCount = 0
	m.status = engine.StateIdle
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
		if msg.gen != 0 && msg.gen != m.turnGen {
			return m, nil
		}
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
		elapsed := m.turnElapsed()
		if m.turnCancel != nil {
			m.turnCancel = nil
		}
		streamed := m.streamingText
		liveTools := m.liveToolCount
		m.resetTurnState()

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
		if m.turnGen > 0 {
			// Authoritative transitions back to idle are handled by generation-checked
			// turnResultMsg and cancelActiveTurn; ignore late/stale state callbacks.
			if m.status == engine.StateIdle || msg.state == engine.StateIdle {
				return m, nil
			}
		}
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

func (m *model) executeTurn(turnCtx context.Context, gen uint64, input string) {
	if m.sess == nil {
		sendTUIMsg(turnResultMsg{gen: gen, err: fmt.Errorf("session is nil")})
		return
	}

	sw := newTUIStreamWriterWithGen(nil, gen)
	resp, err := m.sess.ExecuteTurn(turnCtx, input, nil, sw)
	m.sess.SetState(engine.StateIdle)

	sendTUIMsg(turnResultMsg{gen: gen, response: resp, err: err})
}

func (m *model) cancelActiveTurn() {
	elapsed := m.turnElapsed()
	if m.turnCancel != nil {
		m.turnCancel()
		m.turnCancel = nil
	}
	m.turnGen++
	partial := strings.TrimSpace(m.streamingText)
	m.resetTurnState()
	m.err = nil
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
			SessionName:     activeSessionName,
			OllamaBaseURL:   tuiBaseURL,
			Mode:            rootMode,
			Effort:          rootEffort,
			AutoApprove:     rootDangerouslySkip,
			DisableSlash:    rootDisableSlash,
			MCPServers:      tuiMCPServers,
			NotifyChan:      notifyChan,
			AddDirs:         rootAddDirs,
			Sandbox:         rootSandbox,
			DryRun:          rootDryRun,
			ExplicitModel:   strings.TrimSpace(rootModel) != "" || strings.TrimSpace(tuiModelName) != "",
			ExplicitBaseURL: strings.TrimSpace(rootBaseURL) != "",
		}
		opts.ApplyResolvedConfig(resolved)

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
