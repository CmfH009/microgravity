package engine

import (
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/CmfH009/microgravity/internal/cloud"
	"github.com/CmfH009/microgravity/internal/config"
	"github.com/CmfH009/microgravity/internal/events"
	"github.com/CmfH009/microgravity/internal/executor"
	"github.com/CmfH009/microgravity/internal/git"
	"github.com/CmfH009/microgravity/internal/history"
	"github.com/CmfH009/microgravity/internal/mcp"
	"github.com/CmfH009/microgravity/internal/memory"
	"github.com/CmfH009/microgravity/internal/ollama"
	"github.com/CmfH009/microgravity/internal/openai"
	"github.com/CmfH009/microgravity/internal/plan"
	"github.com/CmfH009/microgravity/internal/router"
	"github.com/CmfH009/microgravity/internal/rules"
	"github.com/CmfH009/microgravity/internal/scheduler"
	"github.com/CmfH009/microgravity/internal/skills"
	"github.com/CmfH009/microgravity/internal/tools"
	"github.com/CmfH009/microgravity/internal/trajectory"
	"github.com/CmfH009/microgravity/internal/verifier"
)

type ExecutionState string

const (
	StateIdle           ExecutionState = "idle"
	StateThinking       ExecutionState = "thinking"
	StateExecutingTools ExecutionState = "executing_tools"
	StateVerifying      ExecutionState = "verifying"
	StateComplete       ExecutionState = "complete"
	StateError          ExecutionState = "error"
)

// SessionConfig provides the initial configuration for an agent runtime session.
type SessionConfig struct {
	SessionName      string
	ActiveModel      string
	LocalModelName   string
	CloudModelName   string
	OllamaBaseURL    string
	Cwd              string
	Effort           string
	Mode             string
	AutoApprove      bool
	DisableSlash     bool
	CavemanLevel     string
	MaxTurns         int
	Registry         *tools.Registry
	MCPClients       []*mcp.Client
	MCPRouter        map[string]*mcp.Client
	EventBus         *events.EventBus
	Scheduler        *scheduler.Scheduler
	NotifyChan       chan string
	LoadedSkills     []*skills.Skill
	LoadedRules      *rules.Rules
	Executor         *executor.Executor
	ExplicitProvider string
	RoutingMode      string
	LocalFastModel   string
	LocalHeavyModel  string
	OpenAIBaseURL    string
	OpenAIAPIKey     string
	OpenAIModel      string
	CoreMemory       string
	MemoryStore      *memory.MemoryStore
	Router           *router.Router
	Providers        router.Providers
}

// AsyncEvent represents an asynchronous alert from subagents, background tasks, or schedulers.
type AsyncEvent struct {
	Topic   string
	Payload string
}

// Session coordinates the multi-turn agent loop, context assembly, and tool dispatching.
type Session struct {
	mu            sync.RWMutex
	ckptMu        sync.Mutex
	Config        SessionConfig
	State         ExecutionState
	Conversation  strings.Builder
	Messages      []Message
	ActivePlan    *plan.Plan
	TrajLogger    *trajectory.Logger
	OllamaClient  *ollama.Client
	onStateChange func(ExecutionState)
	OpenAIClient  *openai.Client
	CloudClient   *cloud.Client
	Router        *router.Router
	SubCh         <-chan string
	SubID         int
	AsyncEvents   chan AsyncEvent
	subIDs        map[string]int
	closeCh       chan struct{}
	closed        bool
	subWg         sync.WaitGroup
	CheckpointMgr *git.CheckpointManager
	Verifier      *verifier.Verifier
}

// NewSession constructs a fully initialized agent execution session.
func NewSession(cfg SessionConfig) (*Session, error) {
	if cfg.SessionName == "" {
		cfg.SessionName = "default"
	}
	if cfg.Cwd == "" {
		cwd, err := os.Getwd()
		if err != nil {
			cwd = "."
		}
		cfg.Cwd = cwd
	}
	if cfg.LocalModelName == "" {
		if cfg.LocalFastModel != "" {
			cfg.LocalModelName = cfg.LocalFastModel
		} else {
			cfg.LocalModelName = "gemma:2b"
		}
	}
	if cfg.RoutingMode == "" {
		if envMode, ok := router.RoutingModeFromEnv(); ok {
			cfg.RoutingMode = string(envMode)
		} else {
			cfg.RoutingMode = string(router.ModeHybrid)
		}
	} else {
		cfg.RoutingMode = string(router.NormalizeRoutingMode(cfg.RoutingMode))
	}
	if cfg.CloudModelName == "" {
		cfg.CloudModelName = "gemini-3.6-flash"
	}
	if cfg.ActiveModel == "" {
		cfg.ActiveModel = config.GetActiveModel()
		if cfg.ActiveModel == "" {
			cfg.ActiveModel = cfg.CloudModelName
		}
	}
	if cfg.Registry == nil {
		cfg.Registry = tools.NewRegistry()
	}
	if cfg.MCPRouter == nil {
		cfg.MCPRouter = make(map[string]*mcp.Client)
	}
	if cfg.Executor == nil {
		cfg.Executor = executor.New(cfg.Registry, cfg.MCPRouter)
	}
	if cfg.OllamaBaseURL == "" {
		cfg.OllamaBaseURL = "http://localhost:11434"
	}

	trajLogger, _ := trajectory.NewLogger(cfg.SessionName)

	ollamaClient := ollama.NewClient(cfg.OllamaBaseURL)
	openAIClient := openai.NewClient(cfg.OpenAIBaseURL, cfg.OpenAIAPIKey)
	cloudClient := cloud.NewClient()

	providers := cfg.Providers
	if providers.Ollama == nil {
		providers.Ollama = ollamaClient
	}
	if providers.OpenAI == nil {
		providers.OpenAI = openAIClient
	}
	if providers.Cloud == nil {
		providers.Cloud = cloudClient
	}

	routerInst := cfg.Router
	if routerInst == nil {
		routerInst = router.NewWithProviders(providers)
	} else if routerInst.GetProviders() == (router.Providers{}) {
		routerInst.SetProviders(providers)
	}

	s := &Session{
		Config:        cfg,
		State:         StateIdle,
		TrajLogger:    trajLogger,
		OllamaClient:  ollamaClient,
		OpenAIClient:  openAIClient,
		CloudClient:   cloudClient,
		Router:        routerInst,
		closeCh:       make(chan struct{}),
		CheckpointMgr: git.NewCheckpointManager(cfg.Cwd, cfg.SessionName),
		Verifier:      verifier.New(),
	}

	s.AsyncEvents = make(chan AsyncEvent, 100)
	if cfg.EventBus != nil {
		s.subIDs = make(map[string]int)
		for _, topic := range []string{"subagent_responses", "task_completed", "scheduler_alerts"} {
			t := topic
			ch, id := cfg.EventBus.Subscribe(t)
			s.subIDs[t] = id
			s.subWg.Add(1)
			go func(c <-chan string, top string) {
				defer s.subWg.Done()
				for {
					select {
					case msg, ok := <-c:
						if !ok {
							return
						}
						select {
						case s.AsyncEvents <- AsyncEvent{Topic: top, Payload: msg}:
						case <-s.closeCh:
							return
						}
					case <-s.closeCh:
						return
					}
				}
			}(ch, t)
		}
		s.SubCh, s.SubID = cfg.EventBus.Subscribe("subagent_responses")
	}

	return s, nil
}

// CreateCheckpoint captures a shadow git snapshot of the current working tree.
func (s *Session) CreateCheckpoint(turn int, message string) (*git.Checkpoint, error) {
	if s == nil || s.CheckpointMgr == nil {
		return nil, nil
	}
	s.ckptMu.Lock()
	defer s.ckptMu.Unlock()
	return s.CheckpointMgr.CreateCheckpoint(turn, message)
}

// Rewind restores the working tree to the most recent checkpoint.
func (s *Session) Rewind() (*git.Checkpoint, error) {
	if s == nil || s.CheckpointMgr == nil {
		return nil, fmt.Errorf("checkpoint manager not initialized")
	}
	s.ckptMu.Lock()
	defer s.ckptMu.Unlock()
	return s.CheckpointMgr.Rewind()
}

// Close cleans up event bus subscriptions and resources idempotently.
func (s *Session) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	if s.closeCh != nil {
		close(s.closeCh)
	}
	eb := s.Config.EventBus
	subCh := s.SubCh
	subID := s.SubID
	subIDs := s.subIDs
	s.SubCh = nil
	s.subIDs = nil
	s.mu.Unlock()

	if eb != nil {
		if subCh != nil {
			eb.Unsubscribe("subagent_responses", subID)
		}
		for topic, id := range subIDs {
			eb.Unsubscribe(topic, id)
		}
	}
	s.subWg.Wait()
}

// GetState returns the current execution state thread-safely.
func (s *Session) GetState() ExecutionState {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.State
}

// SetOnStateChange registers a callback fired whenever the session execution state changes.
func (s *Session) SetOnStateChange(fn func(ExecutionState)) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.onStateChange = fn
	s.mu.Unlock()
}

// SetState updates the execution state thread-safely and publishes state transitions.
func (s *Session) SetState(st ExecutionState) {
	s.mu.Lock()
	s.State = st
	eb := s.Config.EventBus
	cb := s.onStateChange
	s.mu.Unlock()
	if eb != nil {
		eb.Publish("session:state", string(st))
	}
	if cb != nil {
		cb(st)
	}
}

func cloneMessage(m Message) Message {
	out := m
	if len(m.Images) > 0 {
		out.Images = append([]string(nil), m.Images...)
	}
	if len(m.ToolCalls) > 0 {
		out.ToolCalls = make([]ToolCall, len(m.ToolCalls))
		for i, tc := range m.ToolCalls {
			out.ToolCalls[i] = tc
			if tc.Arguments != nil {
				args := make(map[string]interface{}, len(tc.Arguments))
				for k, v := range tc.Arguments {
					args[k] = v
				}
				out.ToolCalls[i].Arguments = args
			}
		}
	}
	if m.Metadata != nil {
		meta := make(map[string]string, len(m.Metadata))
		for k, v := range m.Metadata {
			meta[k] = v
		}
		out.Metadata = meta
	}
	return out
}

// AddMessage appends a message to the structured message list and synchronizes the conversation buffer.
func (s *Session) AddMessage(msg Message) {
	cloned := cloneMessage(msg)
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.Messages) == 0 && cloned.Role == RoleAssistant {
		s.Conversation.WriteString("\nAgent: ")
	} else if len(s.Messages) > 0 && s.Messages[len(s.Messages)-1].Role == RoleAssistant && cloned.Role == RoleAssistant {
		s.Conversation.WriteString("\nAgent: ")
	}
	s.Messages = append(s.Messages, cloned)
	s.Conversation.WriteString(cloned.FormatText())
}

// GetMessages returns a safe copy of the structured message history.
// If Messages is empty but Conversation has content, it parses messages from the text.
func (s *Session) GetMessages() []Message {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.Messages) == 0 && s.Conversation.Len() > 0 {
		return ParseMessagesFromText(s.Conversation.String())
	}
	res := make([]Message, len(s.Messages))
	for i, m := range s.Messages {
		res[i] = cloneMessage(m)
	}
	return res
}

// SetMessages overwrites the structured messages and synchronizes the conversation buffer.
func (s *Session) SetMessages(msgs []Message) {
	cloned := make([]Message, len(msgs))
	for i, m := range msgs {
		cloned[i] = cloneMessage(m)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Messages = cloned
	s.Conversation.Reset()
	s.Conversation.WriteString(FormatMessages(s.Messages))
}

// SyncConversation updates Conversation to mirror s.Messages.
func (s *Session) SyncConversation() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Conversation.Reset()
	s.Conversation.WriteString(FormatMessages(s.Messages))
}

// LoadSavedHistory loads persistent history into the session.
func (s *Session) LoadSavedHistory() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	saved, err := history.LoadHistory()
	if err == nil && saved != "" {
		s.Conversation.Reset()
		s.Conversation.WriteString(saved)
		s.Messages = ParseMessagesFromText(saved)
	}
	return err
}

// SaveHistory persists the current conversation to history.
func (s *Session) SaveHistory() error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return history.SaveHistory(s.Conversation.String())
}

// ClearHistory resets the conversation buffer and clears disk history.
func (s *Session) ClearHistory() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Conversation.Reset()
	s.Messages = nil
	history.ClearHistory()
}
