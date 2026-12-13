package cmd

import (
	"context"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/CmfH009/microgravity/internal/engine"
	"github.com/CmfH009/microgravity/internal/router"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSelectCopyPayload(t *testing.T) {
	raw := "<think>internal thoughts</think>\nIntro text.\n```go\nfmt.Println(1)\n```\n```python\nprint(2)\n```"

	payload, label, err := selectCopyPayload(raw, "")
	require.NoError(t, err)
	assert.Equal(t, "last response", label)
	assert.NotContains(t, payload, "internal thoughts")
	assert.Contains(t, payload, "Intro text.")

	payload, label, err = selectCopyPayload(raw, "code")
	require.NoError(t, err)
	assert.Equal(t, "last python code block", label)
	assert.Equal(t, "print(2)", payload)

	payload, label, err = selectCopyPayload(raw, "1")
	require.NoError(t, err)
	assert.Equal(t, "go code block #1", label)
	assert.Equal(t, "fmt.Println(1)", payload)

	_, _, err = selectCopyPayload(raw, "9")
	require.Error(t, err)

	_, _, err = selectCopyPayload("plain text only", "code")
	require.Error(t, err)
}

func TestRenderTranscriptMarkdown(t *testing.T) {
	ts := time.Date(2026, 12, 9, 2, 0, 0, 0, time.UTC)
	msgs := []uiRenderable{
		{role: engine.RoleUser, content: "Inspect router"},
		{role: engine.RoleTool, name: "read_file", success: true, content: "package router"},
		{role: engine.RoleTool, name: "run_command", success: false, content: "exit 1"},
		{role: engine.RoleAssistant, content: "<think>hidden reasoning</think>\nFinal answer."},
	}

	defaultMD := renderTranscriptMarkdown("sprint-1", "Qwen4", "magnitude", ts, msgs, false)
	assert.Contains(t, defaultMD, "# Microgravity Transcript")
	assert.Contains(t, defaultMD, "**Session**: sprint-1")
	assert.Contains(t, defaultMD, "**Model**: Qwen4 [magnitude]")
	assert.Contains(t, defaultMD, "### Tool: read_file (ok)")
	assert.Contains(t, defaultMD, "### Tool: run_command (error)")
	assert.Contains(t, defaultMD, "Final answer.")
	assert.NotContains(t, defaultMD, "hidden reasoning")

	withThinkMD := renderTranscriptMarkdown("sprint-1", "Qwen4", "magnitude", ts, msgs, true)
	assert.Contains(t, withThinkMD, "<details><summary>Reasoning</summary>")
	assert.Contains(t, withThinkMD, "hidden reasoning")
}

func TestApplyFilterListKey(t *testing.T) {
	filter := ""
	cursor := 0

	// Down clamps at count-1; Up clamps at 0.
	assert.True(t, applyFilterListKey("down", nil, &filter, &cursor, 2))
	assert.Equal(t, 1, cursor)
	assert.True(t, applyFilterListKey("down", nil, &filter, &cursor, 2))
	assert.Equal(t, 1, cursor)
	assert.True(t, applyFilterListKey("up", nil, &filter, &cursor, 2))
	assert.Equal(t, 0, cursor)
	assert.True(t, applyFilterListKey("up", nil, &filter, &cursor, 2))
	assert.Equal(t, 0, cursor)

	// Printable runes append to filter and reset cursor.
	cursor = 1
	assert.True(t, applyFilterListKey("a", []rune("a"), &filter, &cursor, 2))
	assert.True(t, applyFilterListKey("b", []rune("b"), &filter, &cursor, 2))
	assert.Equal(t, "ab", filter)
	assert.Equal(t, 0, cursor)

	// Backspace removes last rune.
	assert.True(t, applyFilterListKey("backspace", nil, &filter, &cursor, 2))
	assert.Equal(t, "a", filter)

	// Ctrl+U clears filter.
	assert.True(t, applyFilterListKey("ctrl+u", nil, &filter, &cursor, 2))
	assert.Equal(t, "", filter)

	// Unhandled key returns false.
	assert.False(t, applyFilterListKey("tab", nil, &filter, &cursor, 2))
}

func TestSessionOptions_ApplyResolvedConfig(t *testing.T) {
	resolved := router.ResolvedConfig{
		RoutingMode:      router.ModeLocalOnly,
		ExplicitProvider: router.ProviderOpenAI,
		ActiveModel:      "hf:Qwen/Qwen4.gguf",
		LocalModel:       "hf:Qwen/Qwen4.gguf",
		CloudModel:       "gemini-3.6-flash",
		LocalFastModel:   "gemma4:e2b",
		LocalHeavyModel:  "hf:Qwen/Qwen4.gguf",
		OpenAIBaseURL:    "http://127.0.0.1:10100/inference/v1",
		OpenAIAPIKey:     "local-key",
		OpenAIModel:      "hf:Qwen/Qwen4.gguf",
	}

	var opts SessionOptions
	opts.ApplyResolvedConfig(resolved)

	assert.Equal(t, router.ModeLocalOnly, opts.RoutingMode)
	assert.Equal(t, router.ProviderOpenAI, opts.ExplicitProvider)
	assert.Equal(t, "hf:Qwen/Qwen4.gguf", opts.ActiveModel)
	assert.Equal(t, "hf:Qwen/Qwen4.gguf", opts.LocalModel)
	assert.Equal(t, "gemini-3.6-flash", opts.CloudModel)
	assert.Equal(t, "gemma4:e2b", opts.LocalFastModel)
	assert.Equal(t, "hf:Qwen/Qwen4.gguf", opts.LocalHeavyModel)
	assert.Equal(t, "http://127.0.0.1:10100/inference/v1", opts.OpenAIBaseURL)
	assert.Equal(t, "local-key", opts.OpenAIAPIKey)
	assert.Equal(t, "hf:Qwen/Qwen4.gguf", opts.OpenAIModel)
}

func TestTUI_EscDuringLiveProgramDoesNotDeadlock(t *testing.T) {
	sess := newTestTUISession(t, "")
	m := newModel(sess, context.Background())
	m.discoverModelsFn = nil

	var cancelled atomic.Bool
	m.status = engine.StateThinking
	m.turnGen = 1
	m.turnStartedAt = time.Now().Add(-1 * time.Second)
	m.streamingText = "Streaming partial..."
	m.turnCancel = func() { cancelled.Store(true) }

	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()

	p := tea.NewProgram(
		m,
		tea.WithInput(pr),
		tea.WithOutput(io.Discard),
		tea.WithoutRenderer(),
	)
	m.dispatcher.Attach(p)
	defer m.dispatcher.Stop()

	sess.SetOnStateChange(func(st engine.ExecutionState) {
		m.dispatcher.Send(stateMsg{state: st})
	})
	defer sess.SetOnStateChange(nil)

	doneCh := make(chan error, 1)
	go func() {
		_, err := p.Run()
		doneCh <- err
	}()

	// Trigger Esc while StateThinking, then simulate session state unwind + stale chunk + quit.
	p.Send(tea.KeyMsg{Type: tea.KeyEsc})
	sess.SetState(engine.StateIdle)
	m.dispatcher.Send(streamChunkMsg{gen: 1, chunk: "late ghost chunk"})
	p.Send(tea.KeyMsg{Type: tea.KeyCtrlC})

	select {
	case err := <-doneCh:
		require.NoError(t, err)
	case <-time.After(3 * time.Second):
		p.Quit()
		t.Fatal("Bubble Tea program deadlocked after Esc cancellation")
	}

	assert.True(t, cancelled.Load(), "Esc must invoke turnCancel")
	assert.Empty(t, m.streamingText)
	for _, msg := range m.messages {
		assert.False(t, strings.Contains(msg.content, "late ghost chunk"), "stale chunk from cancelled generation must be ignored")
	}
}

func TestTUI_StaleGenerationChunkAndStateIgnored(t *testing.T) {
	sess := newTestTUISession(t, "")
	m := newModel(sess, context.Background())
	m.status = engine.StateThinking
	m.turnGen = 2

	// Stale chunk from gen 1 must be ignored.
	m.Update(streamChunkMsg{gen: 1, chunk: "stale chunk"})
	assert.Empty(t, m.streamingText)

	// Current chunk from gen 2 must be accepted.
	m.Update(streamChunkMsg{gen: 2, chunk: "live chunk"})
	assert.Equal(t, "live chunk", m.streamingText)

	// Stale StateIdle stateMsg while turnGen > 0 must not clobber active streaming status.
	m.Update(stateMsg{state: engine.StateIdle})
	assert.Equal(t, engine.StateThinking, m.status)
}
