package engine_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CmfH009/microgravity/internal/engine"
	"github.com/CmfH009/microgravity/internal/events"
	"github.com/CmfH009/microgravity/internal/hooks"
	"github.com/CmfH009/microgravity/internal/mcp"
	"github.com/CmfH009/microgravity/internal/router"
	"github.com/CmfH009/microgravity/internal/rules"
	"github.com/CmfH009/microgravity/internal/skills"
	"github.com/CmfH009/microgravity/internal/tools"
)

func TestNewSession_Defaults(t *testing.T) {
	cfg := engine.SessionConfig{
		SessionName: "test-session",
	}

	s, err := engine.NewSession(cfg)
	if err != nil {
		t.Fatalf("NewSession failed: %v", err)
	}
	defer s.Close()

	if s.Config.SessionName != "test-session" {
		t.Errorf("expected session name 'test-session', got '%s'", s.Config.SessionName)
	}
	if s.GetState() != engine.StateIdle {
		t.Errorf("expected initial state StateIdle, got '%s'", s.GetState())
	}
}

func TestSession_BuildSystemPrompt(t *testing.T) {
	r := tools.NewRegistry()
	r.Register(mcp.Tool{
		Name:        "sample_tool",
		Description: "A sample test tool",
	}, func(ctx context.Context, args map[string]interface{}) (string, error) {
		return "sample output", nil
	})

	eb := events.NewEventBus()
	loadedRules := &rules.Rules{
		GlobalContent: "Always be helpful and test thoroughly.",
	}

	testSkills := []*skills.Skill{
		{
			Name:        "test-skill",
			Description: "A skill for testing",
			Type:        "instruction",
		},
	}

	cfg := engine.SessionConfig{
		SessionName:  "prompt-test",
		Registry:     r,
		EventBus:     eb,
		LoadedRules:  loadedRules,
		LoadedSkills: testSkills,
		Mode:         "plan",
		CavemanLevel: "lite",
	}

	s, err := engine.NewSession(cfg)
	if err != nil {
		t.Fatalf("NewSession failed: %v", err)
	}
	defer s.Close()

	prompt := s.BuildSystemPrompt()

	if !strings.Contains(prompt, "Always be helpful and test thoroughly.") {
		t.Errorf("expected prompt to contain global rules, got: %s", prompt)
	}
	if !strings.Contains(prompt, "CAVEMAN MODE ACTIVE") {
		t.Errorf("expected prompt to contain caveman mode, got: %s", prompt)
	}
	if !strings.Contains(prompt, "PLAN MODE ENFORCED") {
		t.Errorf("expected prompt to contain plan mode, got: %s", prompt)
	}
	if !strings.Contains(prompt, "test-skill: A skill for testing") {
		t.Errorf("expected prompt to contain skills, got: %s", prompt)
	}
	if !strings.Contains(prompt, "sample_tool: A sample test tool") {
		t.Errorf("expected prompt to contain sample_tool, got: %s", prompt)
	}
	// Verify that Letta Core Memory block is present by default
	if !strings.Contains(prompt, "<core_memory>") || !strings.Contains(prompt, "</core_memory>") {
		t.Errorf("expected default Letta core memory in system prompt, got: %s", prompt)
	}
}

func TestSession_BuildSystemPrompt_WithLettaMemory(t *testing.T) {
	customMem := "<core_memory>\n  <human>Custom Human Operator</human>\n  <persona>Autonomous Agent</persona>\n  <scratchpad>Immediate Task</scratchpad>\n</core_memory>"
	cfg := engine.SessionConfig{
		SessionName: "custom-letta-test",
		CoreMemory:  customMem,
	}
	s, err := engine.NewSession(cfg)
	if err != nil {
		t.Fatalf("NewSession failed: %v", err)
	}
	defer s.Close()

	prompt := s.BuildSystemPrompt()
	if !strings.Contains(prompt, "<core_memory>") || !strings.Contains(prompt, "</core_memory>") {
		t.Errorf("expected <core_memory> tags in system prompt, got: %s", prompt)
	}
	if !strings.Contains(prompt, "Custom Human Operator") {
		t.Errorf("expected custom human operator in system prompt, got: %s", prompt)
	}
}

func TestSession_StateTransitions(t *testing.T) {
	eb := events.NewEventBus()
	stateCh, subID := eb.Subscribe("session:state")
	defer eb.Unsubscribe("session:state", subID)

	s, err := engine.NewSession(engine.SessionConfig{SessionName: "state-test", EventBus: eb})
	if err != nil {
		t.Fatalf("NewSession failed: %v", err)
	}
	defer s.Close()

	s.SetState(engine.StateThinking)
	if s.GetState() != engine.StateThinking {
		t.Errorf("expected StateThinking, got %s", s.GetState())
	}

	select {
	case msg := <-stateCh:
		if msg != string(engine.StateThinking) {
			t.Errorf("expected 'thinking' on eventbus, got %s", msg)
		}
	default:
		t.Errorf("expected state change event on eventbus")
	}

	s.SetState(engine.StateExecutingTools)
	if s.GetState() != engine.StateExecutingTools {
		t.Errorf("expected StateExecutingTools, got %s", s.GetState())
	}

	select {
	case msg := <-stateCh:
		if msg != string(engine.StateExecutingTools) {
			t.Errorf("expected 'executing_tools' on eventbus, got %s", msg)
		}
	default:
		t.Errorf("expected state change event on eventbus")
	}
}

func TestSession_HistoryManagement(t *testing.T) {
	s, err := engine.NewSession(engine.SessionConfig{SessionName: "history-test"})
	if err != nil {
		t.Fatalf("NewSession failed: %v", err)
	}
	defer s.Close()

	s.Conversation.WriteString("User: Hello\nAgent: Hi\n")
	_ = s.SaveHistory()

	s2, _ := engine.NewSession(engine.SessionConfig{SessionName: "history-test"})
	_ = s2.LoadSavedHistory()

	if !strings.Contains(s2.Conversation.String(), "User: Hello") {
		t.Errorf("expected loaded history to contain 'User: Hello', got: %s", s2.Conversation.String())
	}

	s2.ClearHistory()
	if s2.Conversation.Len() != 0 {
		t.Errorf("expected conversation to be empty after ClearHistory, got len %d", s2.Conversation.Len())
	}
}

func TestSession_CheckpointAndRewind(t *testing.T) {
	tempDir := t.TempDir()
	_ = exec.Command("git", "-C", tempDir, "init").Run()
	_ = exec.Command("git", "-C", tempDir, "config", "user.name", "Test").Run()
	_ = exec.Command("git", "-C", tempDir, "config", "user.email", "test@test.com").Run()
	_ = os.WriteFile(filepath.Join(tempDir, "file.txt"), []byte("initial"), 0644)
	_ = exec.Command("git", "-C", tempDir, "add", ".").Run()
	_ = exec.Command("git", "-C", tempDir, "commit", "-m", "init").Run()

	s, err := engine.NewSession(engine.SessionConfig{SessionName: "ckpt-test", Cwd: tempDir})
	if err != nil {
		t.Fatalf("NewSession failed: %v", err)
	}
	defer s.Close()

	cp, err := s.CreateCheckpoint(1, "test-ckpt")
	if err != nil {
		t.Fatalf("CreateCheckpoint failed: %v", err)
	}
	if cp == nil || cp.CommitSHA == "" {
		t.Fatalf("expected valid checkpoint")
	}

	// Modify file
	_ = os.WriteFile(filepath.Join(tempDir, "file.txt"), []byte("modified"), 0644)

	// Rewind
	rewound, err := s.Rewind()
	if err != nil {
		t.Fatalf("Rewind failed: %v", err)
	}
	if rewound == nil {
		t.Fatalf("expected non-nil rewound checkpoint")
	}

	content, _ := os.ReadFile(filepath.Join(tempDir, "file.txt"))
	if string(content) != "initial" {
		t.Errorf("expected 'initial', got '%s'", string(content))
	}
}

func TestSession_AsyncEventsUnifiedRouting(t *testing.T) {
	eb := events.NewEventBus()
	s, err := engine.NewSession(engine.SessionConfig{SessionName: "events-test", EventBus: eb})
	if err != nil {
		t.Fatalf("NewSession failed: %v", err)
	}
	defer s.Close()

	if s.AsyncEvents == nil {
		t.Fatal("expected AsyncEvents channel to be initialized")
	}

	// 1. Subagent response
	eb.Publish("subagent_responses", "subagent worker completed research")

	// 2. Background task completed
	eb.Publish("task_completed", "background build task finished with code 0")

	// 3. Scheduler alert
	eb.Publish("scheduler_alerts", "timer expired: run health check")

	received := make(map[string]string)
	timeout := time.After(300 * time.Millisecond)

	for len(received) < 3 {
		select {
		case ev := <-s.AsyncEvents:
			received[ev.Topic] = ev.Payload
		case <-timeout:
			t.Fatalf("timed out waiting for AsyncEvents. Received %d/3: %+v", len(received), received)
		}
	}

	if received["subagent_responses"] != "subagent worker completed research" {
		t.Errorf("unexpected subagent payload: %q", received["subagent_responses"])
	}
	if received["task_completed"] != "background build task finished with code 0" {
		t.Errorf("unexpected task payload: %q", received["task_completed"])
	}
	if received["scheduler_alerts"] != "timer expired: run health check" {
		t.Errorf("unexpected scheduler payload: %q", received["scheduler_alerts"])
	}
}

func TestSession_DefaultRoutingModeLocalOnly(t *testing.T) {
	t.Setenv("MG_ROUTING_MODE", "")
	s, err := engine.NewSession(engine.SessionConfig{SessionName: "routing-default-test"})
	if err != nil {
		t.Fatalf("NewSession failed: %v", err)
	}
	defer s.Close()

	if s.Config.RoutingMode != "local-only" {
		t.Fatalf("expected default RoutingMode 'local-only', got %q", s.Config.RoutingMode)
	}
}

func TestSession_LoadSavedHistoryResetsOnEmpty(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)

	s, err := engine.NewSession(engine.SessionConfig{SessionName: "empty-history-reset"})
	if err != nil {
		t.Fatalf("NewSession failed: %v", err)
	}
	defer s.Close()

	s.AddMessage(engine.NewUserMessage("stale message"))
	if s.Conversation.Len() == 0 || len(s.GetMessages()) == 0 {
		t.Fatal("expected stale message before LoadSavedHistory")
	}

	if err := s.LoadSavedHistory(); err != nil {
		t.Fatalf("LoadSavedHistory failed: %v", err)
	}
	if s.Conversation.Len() != 0 {
		t.Errorf("expected Conversation to be reset when saved history is empty, got %q", s.Conversation.String())
	}
	if len(s.GetMessages()) != 0 {
		t.Errorf("expected Messages to be nil/empty when saved history is empty, got %d", len(s.GetMessages()))
	}
}

func TestSession_InvalidateLettaCache(t *testing.T) {
	engine.InvalidateLettaCache()
}

func TestSession_ContextBreakdown(t *testing.T) {
	reg := tools.NewRegistry()
	reg.Register(mcp.Tool{Name: "read_file", Description: "Read a file from disk"}, nil)
	s, err := engine.NewSession(engine.SessionConfig{
		SessionName: "breakdown-test",
		CoreMemory:  "<core_memory><human>Dev</human></core_memory>",
		Registry:    reg,
		LoadedRules: &rules.Rules{GlobalContent: "Always write tests."},
		LoadedSkills: []*skills.Skill{
			{Name: "tdd", Description: "Test driven development"},
		},
	})
	if err != nil {
		t.Fatalf("NewSession failed: %v", err)
	}
	defer s.Close()

	s.AddMessage(engine.NewUserMessage("Explain the architecture"))
	bd := s.ContextBreakdown()
	if bd.SystemPrompt <= 0 || bd.Rules <= 0 || bd.Skills <= 0 || bd.ToolsAndMCP <= 0 || bd.Memory <= 0 || bd.Conversation <= 0 || bd.Limit <= 0 {
		t.Fatalf("expected all ContextBreakdown fields > 0, got %+v", bd)
	}
	wantTotal := bd.SystemPrompt + bd.Rules + bd.Skills + bd.ToolsAndMCP + bd.Memory + bd.Conversation
	if bd.Total != wantTotal {
		t.Fatalf("expected Total=%d, got %d", wantTotal, bd.Total)
	}
}

func TestSession_CompactHistory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)

	fakeLocal := router.ProviderFunc(func(ctx context.Context, model, prompt string, images []string, tools []mcp.Tool, out io.Writer) (*router.GenerateResult, error) {
		return &router.GenerateResult{Text: "Compacted summary of middle turns."}, nil
	})
	s, err := engine.NewSession(engine.SessionConfig{
		RoutePolicy: router.RoutePolicy{
			RoutingMode:    "local-only",
			LocalModel: "gemma4:e2b",
		},
		SessionName:    "compact-test",
		CoreMemory:     "<core_memory></core_memory>",
		Providers:      router.Providers{Ollama: fakeLocal},
	})
	if err != nil {
		t.Fatalf("NewSession failed: %v", err)
	}
	defer s.Close()

	s.AddMessage(engine.NewUserMessage("Turn 0 root goal: build microgravity"))
	s.AddMessage(engine.NewAssistantMessage(strings.Repeat("Detailed middle response A. ", 30)))
	s.AddMessage(engine.NewUserMessage(strings.Repeat("Middle follow-up B. ", 30)))
	s.AddMessage(engine.NewAssistantMessage(strings.Repeat("Detailed middle response C. ", 30)))
	s.AddMessage(engine.NewUserMessage("Recent question"))
	s.AddMessage(engine.NewAssistantMessage("Recent answer"))

	before, after, err := s.CompactHistory(context.Background(), "decisions")
	if err != nil {
		t.Fatalf("CompactHistory failed: %v", err)
	}
	if after >= before {
		t.Fatalf("expected afterTokens (%d) < beforeTokens (%d)", after, before)
	}
	msgs := s.GetMessages()
	if len(msgs) != 4 {
		t.Fatalf("expected 4 messages after compaction (Turn 0 + Summary + 2 recent), got %d", len(msgs))
	}
	if !strings.Contains(msgs[0].Content, "Turn 0 root goal") {
		t.Errorf("expected Turn 0 preserved, got %q", msgs[0].Content)
	}
	if !strings.Contains(msgs[1].Content, "Compacted summary of middle turns.") {
		t.Errorf("expected summary message, got %q", msgs[1].Content)
	}
}

func TestSession_AskEphemeralDoesNotMutateHistory(t *testing.T) {
	fakeLocal := router.ProviderFunc(func(ctx context.Context, model, prompt string, images []string, tools []mcp.Tool, out io.Writer) (*router.GenerateResult, error) {
		return &router.GenerateResult{Text: "Ephemeral answer"}, nil
	})
	s, err := engine.NewSession(engine.SessionConfig{
		RoutePolicy: router.RoutePolicy{
			RoutingMode:    "local-only",
			LocalModel: "gemma4:e2b",
		},
		SessionName:    "ephemeral-test",
		CoreMemory:     "<core_memory></core_memory>",
		Providers:      router.Providers{Ollama: fakeLocal},
	})
	if err != nil {
		t.Fatalf("NewSession failed: %v", err)
	}
	defer s.Close()

	s.AddMessage(engine.NewUserMessage("Existing turn"))
	beforeConvo := s.Conversation.String()
	beforeMsgs := len(s.GetMessages())

	ans, err := s.AskEphemeral(context.Background(), "Quick side question?")
	if err != nil {
		t.Fatalf("AskEphemeral failed: %v", err)
	}
	if ans != "Ephemeral answer" {
		t.Fatalf("expected 'Ephemeral answer', got %q", ans)
	}
	if s.Conversation.String() != beforeConvo || len(s.GetMessages()) != beforeMsgs {
		t.Fatalf("expected AskEphemeral not to mutate session history")
	}
}

func TestSession_HooksPreAndPostTurn(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)

	var seenEvents []hooks.EventType
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), `"pre_turn"`) {
			seenEvents = append(seenEvents, hooks.EventPreTurn)
			_, _ = w.Write([]byte(`{"decision":"allow","additionalContext":"injected-turn-ctx"}`))
			return
		}
		if strings.Contains(string(body), `"post_turn"`) {
			seenEvents = append(seenEvents, hooks.EventPostTurn)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	hm := hooks.NewManager()
	hm.RegisterHook(hooks.Hook{Event: hooks.EventPreTurn, URL: server.URL})
	hm.RegisterHook(hooks.Hook{Event: hooks.EventPostTurn, URL: server.URL})

	var seenPrompt string
	fakeLocal := router.ProviderFunc(func(ctx context.Context, model, prompt string, images []string, tools []mcp.Tool, out io.Writer) (*router.GenerateResult, error) {
		seenPrompt = prompt
		return &router.GenerateResult{Text: "done"}, nil
	})

	s, err := engine.NewSession(engine.SessionConfig{
		RoutePolicy: router.RoutePolicy{
			RoutingMode:    "local-only",
			LocalModel: "gemma4:e2b",
		},
		SessionName:    "hooks-turn-test",
		CoreMemory:     "<core_memory></core_memory>",
		HooksManager:   hm,
		Providers:      router.Providers{Ollama: fakeLocal},
	})
	if err != nil {
		t.Fatalf("NewSession failed: %v", err)
	}
	defer s.Close()

	resp, err := s.ExecuteTurn(context.Background(), "hello", nil, io.Discard)
	if err != nil || resp != "done" {
		t.Fatalf("ExecuteTurn failed: resp=%q err=%v", resp, err)
	}
	if !strings.Contains(seenPrompt, "injected-turn-ctx") {
		t.Errorf("expected pre_turn additionalContext in prompt")
	}
	if len(seenEvents) != 2 || seenEvents[0] != hooks.EventPreTurn || seenEvents[1] != hooks.EventPostTurn {
		t.Errorf("expected pre_turn and post_turn hooks, got %v", seenEvents)
	}
}

func TestSession_PinLocalToolsMonotonic(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)

	reg := tools.NewRegistry()
	for i := 0; i < 15; i++ {
		name := fmt.Sprintf("custom_tool_%02d", i)
		reg.Register(mcp.Tool{Name: name, Description: "Custom tool"}, nil)
	}
	reg.Register(mcp.Tool{Name: "get_current_time", Description: "Get current time"}, nil)

	var turnToolLists [][]string
	fakeLocal := router.ProviderFunc(func(ctx context.Context, model, prompt string, images []string, tls []mcp.Tool, out io.Writer) (*router.GenerateResult, error) {
		names := make([]string, len(tls))
		for i, tl := range tls {
			names[i] = tl.Name
		}
		turnToolLists = append(turnToolLists, names)
		return &router.GenerateResult{Text: "ok"}, nil
	})

	s, err := engine.NewSession(engine.SessionConfig{
		RoutePolicy: router.RoutePolicy{
			RoutingMode:    "local-only",
			LocalModel: "gemma4:e2b",
		},
		SessionName:    "pin-tools-test",
		CoreMemory:     "<core_memory></core_memory>",
		Registry:       reg,
		Providers:      router.Providers{Ollama: fakeLocal},
	})
	if err != nil {
		t.Fatalf("NewSession failed: %v", err)
	}
	defer s.Close()

	if _, err := s.ExecuteTurn(context.Background(), "check custom_tool_12", nil, io.Discard); err != nil {
		t.Fatalf("turn 1 failed: %v", err)
	}
	if _, err := s.ExecuteTurn(context.Background(), "check custom_tool_14", nil, io.Discard); err != nil {
		t.Fatalf("turn 2 failed: %v", err)
	}
	if len(turnToolLists) != 2 {
		t.Fatalf("expected 2 tool lists, got %d", len(turnToolLists))
	}
	if len(turnToolLists[1]) < len(turnToolLists[0]) {
		t.Fatalf("expected monotonic tool list growth, turn1=%d turn2=%d", len(turnToolLists[0]), len(turnToolLists[1]))
	}
	for i, name := range turnToolLists[0] {
		if turnToolLists[1][i] != name {
			t.Fatalf("expected prefix stability at index %d: %q != %q", i, turnToolLists[1][i], name)
		}
	}
}


