package cmd

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/CmfH009/microgravity/internal/config"
	mgctx "github.com/CmfH009/microgravity/internal/context"
	"github.com/CmfH009/microgravity/internal/engine"
	"github.com/CmfH009/microgravity/internal/executor"
	"github.com/CmfH009/microgravity/internal/history"
	"github.com/CmfH009/microgravity/internal/lock"
	"github.com/CmfH009/microgravity/internal/ollama"
	"github.com/CmfH009/microgravity/internal/router"
	"github.com/CmfH009/microgravity/internal/sessions"
	"github.com/CmfH009/microgravity/internal/slash"
	"github.com/CmfH009/microgravity/internal/tools"
	"github.com/CmfH009/microgravity/internal/tui"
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

// thoughtChunkMsg is sent when a live reasoning/thought chunk arrives.
type thoughtChunkMsg struct {
	gen   uint64
	chunk string
}

// fileIndexMsg delivers the workspace file index built asynchronously for @ completion.
type fileIndexMsg struct {
	index *mgctx.FileIndex
	err   error
}

// askUserRequestMsg triggers an interactive ask_user modal overlay.
type askUserRequestMsg struct {
	question    string
	options     []string
	multiSelect bool
	defaultVal  string
	replyCh     chan string
}

type btwModalState struct {
	question string
	answer   string
}

type mdCacheKey struct {
	msgIdx      int
	contentHash uint64
	width       int
	theme       string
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

// coalesceTUIMsg merges consecutive streamChunkMsg or thoughtChunkMsg events
// of the same turn generation inside the async tui.Dispatcher queue.
func coalesceTUIMsg(prev, next tea.Msg) (tea.Msg, bool) {
	if sc, ok := next.(streamChunkMsg); ok {
		if p, okPrev := prev.(streamChunkMsg); okPrev && p.gen == sc.gen {
			p.chunk += sc.chunk
			return p, true
		}
	}
	if tc, ok := next.(thoughtChunkMsg); ok {
		if p, okPrev := prev.(thoughtChunkMsg); okPrev && p.gen == tc.gen {
			p.chunk += tc.chunk
			return p, true
		}
	}
	return nil, false
}

// uiRenderable is a single rendered chat message.
type uiRenderable struct {
	role     engine.MessageRole
	content  string
	thought  string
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

	// Live /slash & @file autocomplete popups
	slashCursor    int
	slashDismissed bool
	fileIndex      *mgctx.FileIndex
	atCursor       int
	atDismissed    bool

	// Scrollable viewport
	scrollOffset int
	autoScroll   bool

	// Streaming & turn telemetry
	status           engine.ExecutionState
	streamingText    string
	streamingThought string
	pendingImages    []string
	turnStartMsgIdx  int
	turnStartedAt    time.Time
	firstTokenAt     time.Time
	turnGen          uint64
	turnCancel       context.CancelFunc
	liveToolCount    int
	spinnerFrame     int
	nowFn            func() time.Time
	copyClipboardFn  func(text string) error
	err              error
	quitting         bool

	// Layout & rendering
	width            int
	height           int
	renderer         *ui.ArtifactRenderer
	mdCache          map[mdCacheKey]string
	toolsExpanded    bool
	thinkingExpanded bool
	sessionMode      string
	planPendingExec  bool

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
	dispatcher      *tui.Dispatcher
	showHelp        bool
	showSwarm       bool
	modelPicker     tui.ModelPicker
	sessionPicker   tui.SessionPicker
	listSessionsFn  func() ([]sessions.SessionInfo, error)
	showThemePicker bool
	themeCursor     int
	rewindPicker    tui.RewindPicker
	pendingApproval *approvalRequestMsg
	approvalModal   tui.ApprovalModal
	pendingAskUser  *askUserRequestMsg
	askUserCursor   int
	askUserInput         string
	btwModal             *btwModalState
	showTaskDrawer       bool
	taskCursor           int
	helpScroll           int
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
	mode := "default"
	if sess != nil && strings.TrimSpace(sess.Config.Mode) != "" {
		mode = strings.ToLower(strings.TrimSpace(sess.Config.Mode))
	}
	sh := newSlashHandler(sess, nil, true)
	wireSlashSessionHooks(sh, sess)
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
		mdCache:          make(map[mdCacheKey]string),
		toolsExpanded:    false,
		thinkingExpanded: false,
		sessionMode:      mode,
		activeTheme:      ui.ActiveThemeName(),
		nowFn:            time.Now,
		copyClipboardFn:  copyToSystemClipboard,
		listSessionsFn:   func() ([]sessions.SessionInfo, error) { return sessions.NewManager().ListSessions() },
		alwaysAllowTools: make(map[string]bool),
		slashHandler:     sh,
		dispatcher:       tui.NewDispatcher(coalesceTUIMsg),
		discoverModelsFn: func(dctx context.Context) router.LocalDiscovery {
			eps := router.DefaultDiscoveryEndpoints(ollamaURL)
			eps.AutoStart = true
			return router.DiscoverLocalModels(dctx, eps)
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

func wireSlashSessionHooks(h *slash.Handler, sess *engine.Session) {
	if h == nil || sess == nil {
		return
	}
	h.Opts.ContextBreakdown = func() slash.ContextBreakdownInfo {
		b := sess.ContextBreakdown()
		return slash.ContextBreakdownInfo{
			SystemPrompt: b.SystemPrompt,
			Rules:        b.Rules,
			Skills:       b.Skills,
			ToolsAndMCP:  b.ToolsAndMCP,
			Memory:       b.Memory,
			Conversation: b.Conversation,
			Total:        b.Total,
			Limit:        b.Limit,
		}
	}
	h.Opts.CompactHistory = sess.CompactHistory
	h.Opts.AskEphemeral = sess.AskEphemeral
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
	m.streamingThought = ""
	m.turnStartedAt = time.Time{}
	m.firstTokenAt = time.Time{}
	m.liveToolCount = 0
	m.status = engine.StateIdle
}

func (m *model) Init() tea.Cmd {
	cmds := []tea.Cmd{
		tickCmd(),
		drainAsyncEvents(m.ctx, m.sess),
		refreshGitStatusCmd(m.cwd()),
		refreshFileIndexCmd(m.cwd()),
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
		wrapW := maxInt(20, m.viewportWidth()-4)
		if r, err := ui.NewArtifactRendererWithWidth(wrapW); err == nil && r != nil {
			m.renderer = r
		}
		m.syncScroll()
		return m, nil

	case fileIndexMsg:
		if msg.err == nil && msg.index != nil {
			m.fileIndex = msg.index
		}
		return m, nil

	case inputSubmittedMsg:
		return m.handleInput(msg.text)

	case localModelsMsg:
		m.discoveredLocal = msg.discovery
		m.localModelsLoaded = true
		m.activeBackend = m.currentBackendTag()
		filtered := m.filteredLocalModels()
		if len(filtered) == 0 {
			m.modelPicker.Cursor = 0
		} else if m.modelPicker.Filter == "" {
			activeID := m.activeModelName()
			for i, dm := range filtered {
				if strings.EqualFold(dm.ID, activeID) {
					m.modelPicker.Cursor = i
					break
				}
			}
			if m.modelPicker.Cursor >= len(filtered) {
				m.modelPicker.Cursor = len(filtered) - 1
			}
		} else if m.modelPicker.Cursor >= len(filtered) {
			m.modelPicker.Cursor = len(filtered) - 1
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

	case thoughtChunkMsg:
		if msg.gen != 0 && msg.gen != m.turnGen {
			return m, nil
		}
		if m.turnStartedAt.IsZero() {
			m.turnStartedAt = m.now()
		}
		m.streamingThought += msg.chunk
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
		thought := m.streamingThought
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
					thought:  thought,
					duration: elapsed,
					tokens:   estimateStreamTokens(finalResp),
					ts:       m.now(),
				})
				if m.sessionMode == "plan" {
					m.planPendingExec = true
				}
				if m.sess != nil {
					_ = m.sess.SaveHistory()
				}
			}
		}
		m.syncScroll()
		return m, tea.Batch(tickCmd(), drainAsyncEvents(m.ctx, m.sess), refreshGitStatusCmd(m.cwd()))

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
		return m, drainAsyncEvents(m.ctx, m.sess)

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
		m.approvalModal.Scroll = 0
		m.pendingApproval = &req
		return m, nil

	case askUserRequestMsg:
		req := msg
		m.askUserCursor = 0
		m.askUserInput = req.defaultVal
		m.pendingAskUser = &req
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

func (m *model) executeTurn(turnCtx context.Context, gen uint64, input string, images []string) {
	if m.sess == nil {
		m.dispatcher.Send(turnResultMsg{gen: gen, err: fmt.Errorf("session is nil")})
		return
	}

	sw := tui.NewStreamWriter(m.dispatcher, gen, func(g uint64, chunk string) tea.Msg {
		return streamChunkMsg{gen: g, chunk: chunk}
	})
	resp, err := m.sess.ExecuteTurn(turnCtx, input, images, sw)
	m.sess.SetState(engine.StateIdle)

	m.dispatcher.Send(turnResultMsg{gen: gen, response: resp, err: err})
}

func (m *model) cancelActiveTurn() {
	elapsed := m.turnElapsed()
	if m.turnCancel != nil {
		m.turnCancel()
		m.turnCancel = nil
	}
	m.turnGen++
	partial := strings.TrimSpace(m.streamingText)
	thought := m.streamingThought
	m.resetTurnState()
	m.err = nil
	if m.sess != nil {
		m.turnStartMsgIdx = len(m.sess.GetMessages())
	}
	if partial != "" {
		m.messages = append(m.messages, uiRenderable{
			role:     engine.RoleAssistant,
			content:  partial + "\n\n_(cancelled)_",
			thought:  thought,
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
	m.dispatcher.Attach(p)
	defer m.dispatcher.Stop()

	// Wire live tool events & state transitions into Bubble Tea and silence direct
	// stdout tool-card prints so the alternate screen buffer is never corrupted.
	if sess != nil {
		sess.SetOnStateChange(func(st engine.ExecutionState) {
			m.dispatcher.Send(stateMsg{state: st})
		})
		defer sess.SetOnStateChange(nil)

		if sess.Config.Executor != nil {
			sess.Config.Executor.SetSuppressStdout(true)
			sess.Config.Executor.SetOnToolEvent(func(ev executor.ToolExecutionResult) {
				m.dispatcher.Send(toolEventMsg{result: ev})
			})
			if !sess.Config.AutoApprove {
				sess.Config.Executor.SetApprovalFunc(func(toolName, filePath, oldContent, newContent string) (bool, bool, error) {
					replyCh := make(chan ApprovalDecision, 1)
					m.dispatcher.Send(approvalRequestMsg{
						toolName:   toolName,
						filePath:   filePath,
						oldContent: oldContent,
						newContent: newContent,
						replyCh:    replyCh,
					})
					select {
					case dec := <-replyCh:
						return dec == ApprovalApprove || dec == ApprovalAlwaysAllow, dec == ApprovalAlwaysAllow, nil
					case <-ctx.Done():
						return false, false, ctx.Err()
					}
				})
			}
			defer func() {
				sess.Config.Executor.SetOnToolEvent(nil)
				sess.Config.Executor.SetApprovalFunc(nil)
				sess.Config.Executor.SetSuppressStdout(false)
			}()
		}

		tools.SetAskUserFunc(func(actx context.Context, req tools.AskUserRequest) (string, error) {
			replyCh := make(chan string, 1)
			m.dispatcher.Send(askUserRequestMsg{
				question:    req.Question,
				options:     req.Options,
				multiSelect: req.MultiSelect,
				defaultVal:  req.Default,
				replyCh:     replyCh,
			})
			select {
			case ans := <-replyCh:
				return ans, nil
			case <-actx.Done():
				return "", actx.Err()
			}
		})
		defer tools.SetAskUserFunc(nil)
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
			RoutePolicy: router.RoutePolicy{
				RoutingMode:     router.RoutingMode(rootRoutingMode),
				LocalModel:      tuiModelName,
				CloudModel:      tuiCloudModel,
				LocalFastModel:  rootLocalFastModel,
				LocalHeavyModel: rootLocalHeavyModel,
				OpenAIBaseURL:   rootBaseURL,
			},
			Config:          cfgDisk,
			LocalFlag:       rootLocal,
			ModelFlag:       rootModel,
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
			daemon := updater.NewDaemon(ollamaClient, sess.Config.LocalModel)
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
