package slash

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/CmfH009/microgravity/internal/audit"
	"github.com/CmfH009/microgravity/internal/budget"
	"github.com/CmfH009/microgravity/internal/changelog"
	"github.com/CmfH009/microgravity/internal/config"
	"github.com/CmfH009/microgravity/internal/git"
	"github.com/CmfH009/microgravity/internal/memory"
	"github.com/CmfH009/microgravity/internal/pruner"
	"github.com/CmfH009/microgravity/internal/router"
	"github.com/CmfH009/microgravity/internal/rules"
	"github.com/CmfH009/microgravity/internal/skills"
	"github.com/CmfH009/microgravity/internal/subagent"
	"github.com/CmfH009/microgravity/internal/ui"
)

// Action identifies a shell/UI transition requested by a slash command.
type Action string

const (
	ActionNone             Action = ""
	ActionExit             Action = "exit"
	ActionClear            Action = "clear"
	ActionHelp             Action = "help"
	ActionOpenThemePicker  Action = "open_theme_picker"
	ActionOpenRewindPicker Action = "open_rewind_picker"
	ActionToggleSwarm      Action = "toggle_swarm"
	ActionReloadSession    Action = "reload_session"
	ActionPickSession      Action = "pick_session"
	ActionPickModel        Action = "pick_model"
	ActionPickSkill        Action = "pick_skill"
	ActionPaste            Action = "paste"
	ActionCopy             Action = "copy"
	ActionExport           Action = "export"
	ActionRefreshGit         Action = "refresh_git"
	ActionRefreshLocalModels Action = "refresh_local_models"
	ActionShowBtwModal       Action = "show_btw_modal"
)

// Routing mode constants shared across interactive shells.
const (
	RoutingModeLocalOnly = "local-only"
	RoutingModeHybrid    = "hybrid"
	RoutingModeCloudOnly = "cloud-only"
)

// Result is the structured outcome of evaluating raw input through Handler.
type Result struct {
	Handled   bool
	Title     string
	Output    string
	Prompt    string
	Action    Action
	ActionArg string
	Err       error
}

// SessionInfo is a point-in-time snapshot of interactive session state.
type SessionInfo struct {
	SessionName      string
	Cwd              string
	ActiveModel      string
	CloudModelName   string
	LocalModelName   string
	LocalFastModel   string
	LocalHeavyModel  string
	OpenAIBaseURL    string
	RoutingMode      string
	ConversationText string
	MessageChars     int
	MessageCount     int
	MCPCount         int
	LoadedSkills     []*skills.Skill
}

// Session is the seam connecting slash commands to an engine session (or an
// in-memory test fake).
type Session interface {
	Snapshot() SessionInfo
	ClearHistory()
	SetRoutingMode(mode string)
	SetModel(modelID, provider string)
	SetMode(mode string)
	SetCavemanLevel(level string)
	SwitchSession(name string) error
	Rewind() (*git.Checkpoint, error)
	RestoreCheckpoint(commitSHA string) error
	LatestCheckpoint() (*git.Checkpoint, bool)
	ScheduleTimer(dur time.Duration, msg string) (int, error)
}

// ModelOption describes an entry from the model catalog.
type ModelOption struct {
	ID       string
	Name     string
	Provider string // "cloud", "ollama", "gguf", etc.
	Badge    string
}

// ConfigStore is the persistence and UI theme seam used by Handler.
type ConfigStore interface {
	GetRoutingMode() string
	SetRoutingMode(mode string) error
	GetTheme() string
	SetTheme(theme string) error
	ApplyUITheme(theme string) string
	ActiveUITheme() string
	GetActiveModel() string
	SetActiveModel(modelID string) error
	GetMCPServers() []string
}

type defaultConfigStore struct{}

func (defaultConfigStore) GetRoutingMode() string           { return config.GetRoutingMode() }
func (defaultConfigStore) SetRoutingMode(mode string) error { return config.SetRoutingMode(mode) }
func (defaultConfigStore) GetTheme() string                 { return config.GetTheme() }
func (defaultConfigStore) SetTheme(theme string) error      { return config.SetTheme(theme) }
func (defaultConfigStore) ApplyUITheme(theme string) string {
	ui.SetTheme(theme)
	return ui.ActiveThemeName()
}
func (defaultConfigStore) ActiveUITheme() string             { return ui.ActiveThemeName() }
func (defaultConfigStore) GetActiveModel() string            { return config.GetActiveModel() }
func (defaultConfigStore) SetActiveModel(modelID string) error { return config.SetActiveModel(modelID) }
func (defaultConfigStore) GetMCPServers() []string           { return config.GetMCPServers() }

// DefaultConfigStore returns the production ConfigStore backed by
// internal/config and internal/ui.
func DefaultConfigStore() ConfigStore {
	return defaultConfigStore{}
}

// SubagentController is the seam for listing, killing, and spawning subagents.
type SubagentController interface {
	List() []*subagent.SubagentInfo
	KillAll() int
	Spawn(ctx context.Context, promptTask string) (*subagent.SubagentInfo, error)
}

// MagnitudeController is the seam for inspecting and starting the local Magnitude server.
type MagnitudeController interface {
	Inspect(ctx context.Context) router.MagnitudeStatus
	Start(ctx context.Context) bool
}

type defaultMagnitudeController struct{}

func (defaultMagnitudeController) Inspect(ctx context.Context) router.MagnitudeStatus {
	return router.InspectMagnitude(ctx, "")
}

func (defaultMagnitudeController) Start(ctx context.Context) bool {
	return router.EnsureMagnitude(ctx, "")
}

type defaultSubagentController struct{}

func (defaultSubagentController) List() []*subagent.SubagentInfo {
	return subagent.GetManager().List()
}

func (defaultSubagentController) KillAll() int {
	return subagent.GetManager().KillAll()
}

func (defaultSubagentController) Spawn(ctx context.Context, promptTask string) (*subagent.SubagentInfo, error) {
	id := fmt.Sprintf("sub-%d", time.Now().UnixNano()%1000000)
	return subagent.GetManager().Spawn(ctx, id, "Subagent Worker", subagent.ProfileGeneral, promptTask, "", subagent.WorkspaceInherit, nil)
}

// ContextBreakdownInfo reports itemized token estimates for /context.
type ContextBreakdownInfo struct {
	SystemPrompt int
	Rules        int
	Skills       int
	ToolsAndMCP  int
	Memory       int
	Conversation int
	Total        int
	Limit        int
}

// Options configures optional seams and shell capabilities on Handler.
type Options struct {
	Config            ConfigStore
	Subagents         SubagentController
	Magnitude         MagnitudeController
	ScanModels        func(ctx context.Context) ([]ModelOption, error)
	EnsureLocalModel  func(ctx context.Context, modelID string) (downloading bool)
	GitDiff           func(cwd string) (string, error)
	AuditWorkspace    func(cwd string) (string, error)
	LoadRules         func(cwd string) (string, error)
	RenderChangelog   func() string
	ContextBreakdown  func() ContextBreakdownInfo
	CompactHistory    func(ctx context.Context, focus string) (beforeTokens, afterTokens int, err error)
	AskEphemeral      func(ctx context.Context, prompt string) (string, error)
	GetBudgetStatus   func() budget.Status
	SearchMemory      func(query string) ([]string, error)
	DefaultLocalModel string
	SupportsOverlays  bool
}

type commandFunc func(ctx context.Context, cmdWord, arg string) Result

// Handler executes interactive slash commands against a Session seam and
// injectable ConfigStore/service seams.
type Handler struct {
	Sess     Session
	Opts     Options
	commands map[string]commandFunc
}

// NewHandler creates a Handler for sess with production defaults filled in for
// any unset Option fields.
func NewHandler(sess Session, opts Options) *Handler {
	if opts.Config == nil {
		opts.Config = DefaultConfigStore()
	}
	if opts.Subagents == nil {
		opts.Subagents = defaultSubagentController{}
	}
	if opts.Magnitude == nil {
		opts.Magnitude = defaultMagnitudeController{}
	}
	if opts.GitDiff == nil {
		opts.GitDiff = func(cwd string) (string, error) {
			return git.GitDiff(cwd, false)
		}
	}
	if opts.AuditWorkspace == nil {
		opts.AuditWorkspace = func(cwd string) (string, error) {
			pa, err := audit.AuditWorkspace(cwd)
			if err != nil {
				return "", err
			}
			return pa.RenderScorecard(), nil
		}
	}
	if opts.LoadRules == nil {
		opts.LoadRules = func(cwd string) (string, error) {
			r, err := rules.LoadDefaultRules(cwd)
			if r == nil {
				return "", err
			}
			return r.FormatForSystemPrompt(), err
		}
	}
	if opts.RenderChangelog == nil {
		opts.RenderChangelog = changelog.Render
	}
	if opts.GetBudgetStatus == nil {
		opts.GetBudgetStatus = budget.GetStatus
	}
	if opts.SearchMemory == nil {
		opts.SearchMemory = defaultSearchMemory
	}
	h := &Handler{
		Sess: sess,
		Opts: opts,
	}
	h.commands = h.buildCommandTable()
	return h
}

func (h *Handler) buildCommandTable() map[string]commandFunc {
	exitFn := func(context.Context, string, string) Result {
		return Result{Handled: true, Action: ActionExit}
	}
	teamworkFn := func(context.Context, string, string) Result {
		return h.handleTeamwork()
	}
	sessionFn := func(_ context.Context, cmdWord, arg string) Result {
		return h.handleSession(cmdWord, arg)
	}
	usageFn := func(context.Context, string, string) Result {
		return h.handleUsage()
	}

	return map[string]commandFunc{
		"/exit":  exitFn,
		"/quit":  exitFn,
		"/copy":  func(_ context.Context, _, arg string) Result { return Result{Handled: true, Action: ActionCopy, ActionArg: arg} },
		"/export": func(_ context.Context, _, arg string) Result {
			return Result{Handled: true, Action: ActionExport, ActionArg: arg}
		},
		"/clear": func(context.Context, string, string) Result {
			if h.Sess != nil {
				h.Sess.ClearHistory()
			}
			return Result{Handled: true, Title: "Clear", Output: "🧹 Chat history cleared.", Action: ActionClear}
		},
		"/help": func(context.Context, string, string) Result {
			return Result{Handled: true, Title: "Help", Output: HelpText(), Action: ActionHelp}
		},
		"/theme":   func(_ context.Context, _, arg string) Result { return h.handleTheme(arg) },
		"/local":     func(_ context.Context, _, arg string) Result { return h.handleLocal(arg) },
		"/magnitude": func(ctx context.Context, _, arg string) Result { return h.handleMagnitude(ctx, arg) },
		"/model":   func(ctx context.Context, _, arg string) Result { return h.handleModel(ctx, arg) },
		"/caveman": func(_ context.Context, _, arg string) Result { return h.handleCaveman(arg) },
		"/plan": func(_ context.Context, _, arg string) Result {
			return h.handlePromptMode("Plan", "Usage: /plan <task description>", "[PLAN MODE ACTIVATED] Formulate a clear, step-by-step Markdown execution plan with task checkboxes before taking implementation action: ", arg, "plan")
		},
		"/grill-me": func(_ context.Context, _, arg string) Result {
			return h.handlePromptMode("Interview", "Usage: /grill-me <project or feature idea>", "[INTERVIEW MODE ACTIVATED] Conduct a 1-question-at-a-time interactive interview to clarify requirements and constraints: ", arg, "")
		},
		"/goal": func(_ context.Context, _, arg string) Result {
			return h.handlePromptMode("Goal", "Usage: /goal <long-running goal>", "[GOAL MODE ACTIVATED] Relentlessly pursue this objective, self-correcting and executing until verified complete: ", arg, "")
		},
		"/diff":             func(context.Context, string, string) Result { return h.handleDiff() },
		"/undo":             func(context.Context, string, string) Result { return h.handleImmediateRewind() },
		"/rewind":           func(_ context.Context, _, arg string) Result { return h.handleRewind(arg) },
		"/swarm":            func(_ context.Context, _, arg string) Result { return h.handleSwarm(arg) },
		"/teamwork":         teamworkFn,
		"/teamwork-preview": teamworkFn,
		"/session":          sessionFn,
		"/sessions":         sessionFn,
		"/usage":            usageFn,
		"/quota":            usageFn,
		"/credits":          usageFn,
		"/context":          func(context.Context, string, string) Result { return h.handleContext() },
		"/compact":          func(ctx context.Context, _, arg string) Result { return h.handleCompact(ctx, arg) },
		"/btw":              func(ctx context.Context, _, arg string) Result { return h.handleBtw(ctx, arg) },
		"/audit":            func(context.Context, string, string) Result { return h.handleAudit() },
		"/subagents":        func(ctx context.Context, _, arg string) Result { return h.handleSubagents(ctx, arg) },
		"/schedule":         func(_ context.Context, _, arg string) Result { return h.handleSchedule(arg) },
		"/paste": func(context.Context, string, string) Result {
			return Result{Handled: true, Title: "Paste", Output: "Multi-line input: use Alt+Enter or Ctrl+J in TUI, or paste buffer in CLI.", Action: ActionPaste}
		},
		"/skills": func(_ context.Context, _, arg string) Result { return h.handleSkills(arg) },
		"/memory": func(_ context.Context, _, arg string) Result { return h.handleMemory(arg) },
		"/learn":  func(_ context.Context, _, arg string) Result { return h.handleLearn(arg) },
		"/changelog": func(context.Context, string, string) Result {
			return Result{Handled: true, Title: "Changelog", Output: h.Opts.RenderChangelog()}
		},
		"/statusline": func(context.Context, string, string) Result { return h.handleStatusline() },
		"/rules":      func(context.Context, string, string) Result { return h.handleRules() },
		"/mcp":        func(context.Context, string, string) Result { return h.handleMCP() },
		"/dashboard": func(context.Context, string, string) Result {
			return Result{Handled: true, Title: "Dashboard", Output: "Launching Telemetry Control Center (mg dashboard)... Run in separate terminal or use 'mg dashboard -w'."}
		},
		"/fix": func(context.Context, string, string) Result {
			return Result{Handled: true, Title: "Fix", Output: "Running autonomous test healing verifier (mg fix)..."}
		},
		"/ci": func(context.Context, string, string) Result {
			return Result{Handled: true, Title: "CI", Output: "Generate CI workflow with: mg ci -o .github/workflows"}
		},
	}
}

// Execute parses and executes a slash command if raw begins with "/".
// When raw is not a recognized slash command, Execute returns Result{Handled: false}.
func (h *Handler) Execute(ctx context.Context, raw string) Result {
	if ctx == nil {
		ctx = context.Background()
	}
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "/") {
		return Result{Handled: false}
	}

	cmdWord, arg := splitCommand(trimmed)
	if h.commands == nil {
		h.commands = h.buildCommandTable()
	}
	if fn, ok := h.commands[cmdWord]; ok {
		return fn(ctx, cmdWord, arg)
	}
	return Result{Handled: false}
}

// ContextUsage computes estimated token usage, model token ceiling, percentage,
// and total character/message counts for the session.
func (h *Handler) ContextUsage() (usedTokens, maxTokens, pct, charCount, msgCount int) {
	info := h.snapshot()
	msgCount = info.MessageCount
	charCount = info.MessageChars
	if charCount == 0 {
		charCount = len(info.ConversationText)
	}
	if charCount > 0 {
		usedTokens = (charCount + 3) / 4
	}
	modelID := h.activeModelName(info)
	maxTokens = pruner.MaxTokensForModel(modelID)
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
	return usedTokens, maxTokens, pct, charCount, msgCount
}

func (h *Handler) snapshot() SessionInfo {
	if h.Sess == nil {
		return SessionInfo{}
	}
	return h.Sess.Snapshot()
}

func (h *Handler) cwd() string {
	if dir := h.snapshot().Cwd; dir != "" {
		return dir
	}
	wd, _ := os.Getwd()
	return wd
}

func (h *Handler) activeModelName(info SessionInfo) string {
	if info.ActiveModel != "" {
		return info.ActiveModel
	}
	if info.CloudModelName != "" {
		return info.CloudModelName
	}
	if info.LocalModelName != "" {
		return info.LocalModelName
	}
	if m := h.Opts.Config.GetActiveModel(); m != "" {
		return m
	}
	return "default"
}

func splitCommand(trimmed string) (cmdWord, arg string) {
	idx := strings.IndexAny(trimmed, " \t\r\n")
	if idx == -1 {
		return strings.ToLower(trimmed), ""
	}
	return strings.ToLower(trimmed[:idx]), strings.TrimSpace(trimmed[idx+1:])
}

func defaultSearchMemory(query string) ([]string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	dbPath := filepath.Join(home, ".microgravity", "memory.db")
	if _, err := os.Stat(dbPath); err != nil {
		return nil, nil
	}
	store, err := memory.NewMemoryStore(dbPath)
	if err != nil {
		return nil, err
	}
	defer store.Close()

	results, err := store.RetrieveRelevant(query, 8)
	if err != nil {
		return nil, err
	}
	filtered := memory.FilterRelevant(results, 0.15)
	if len(filtered) == 0 {
		filtered = results
	}
	memory.SortResults(filtered)
	var out []string
	for _, r := range filtered {
		out = append(out, memory.FormatResult(r))
	}
	return out, nil
}
