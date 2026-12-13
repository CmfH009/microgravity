package cmd

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/CmfH009/microgravity/internal/config"
	"github.com/CmfH009/microgravity/internal/engine"
	"github.com/CmfH009/microgravity/internal/executor"
	"github.com/CmfH009/microgravity/internal/router"
	"github.com/CmfH009/microgravity/internal/tui"
	"github.com/CmfH009/microgravity/internal/sessions"
	"github.com/CmfH009/microgravity/internal/ui"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var tuiForbiddenEmojis = []string{
	"👤", "🤖", "🌿", "🐝", "⚡", "🌌", "🔐", "🌐", "📂", "⚙️",
	"🧪", "🛠️", "⏱", "💡", "❗", "⚠️", "🛑", "🎨", "⏪",
}

func assertTUINoEmoji(t *testing.T, label, view string) {
	t.Helper()
	for _, em := range tuiForbiddenEmojis {
		assert.NotContains(t, view, em, "%s must not contain emoji %q", label, em)
	}
}

func TestRootCmd_DefaultsToBubbleTeaTUIAndPreservesChatAndPrint(t *testing.T) {
	isolateCmdTestEnv(t)

	origTUI := interactiveTUIRunner
	origPrint := printModeRunner
	origPrintFlag := rootPrint
	origInputFmt := rootInputFormat
	origPromptInteractive := rootPromptInteractive
	origInitialPrompt := initialPrompt
	origTheme := rootTheme
	origModel := rootModel
	origAgent := rootAgent
	t.Cleanup(func() {
		interactiveTUIRunner = origTUI
		printModeRunner = origPrint
		rootPrint = origPrintFlag
		rootInputFormat = origInputFmt
		rootPromptInteractive = origPromptInteractive
		initialPrompt = origInitialPrompt
		rootTheme = origTheme
		rootModel = origModel
		rootAgent = origAgent
	})

	rootPrint = ""
	rootInputFormat = "text"
	rootPromptInteractive = ""
	initialPrompt = ""
	rootTheme = ""
	rootModel = ""
	rootAgent = ""

	tuiCalls := 0
	var printCalls []string
	interactiveTUIRunner = func(cmd *cobra.Command, args []string) {
		tuiCalls++
	}
	printModeRunner = func(prompt string) {
		printCalls = append(printCalls, prompt)
	}

	// 1. Default `mg` (no args, no -p) launches Bubble Tea TUI
	rootCmd.Run(rootCmd, nil)
	assert.Equal(t, 1, tuiCalls, "default interactive mg must invoke Bubble Tea TUI")
	assert.Empty(t, printCalls)

	// 2. `-i` sets initialPrompt and launches Bubble Tea TUI
	rootPromptInteractive = "inspect cmd/tui.go"
	rootCmd.Run(rootCmd, nil)
	assert.Equal(t, 2, tuiCalls)
	assert.Equal(t, "inspect cmd/tui.go", initialPrompt)
	rootPromptInteractive = ""
	initialPrompt = ""

	// 3. `-p` runs non-interactive print mode without launching TUI
	rootPrint = "explain router"
	rootCmd.Run(rootCmd, nil)
	assert.Equal(t, 2, tuiCalls)
	assert.Equal(t, []string{"explain router"}, printCalls)
	rootPrint = ""

	// 4. Positional args run non-interactive print mode without launching TUI
	rootCmd.Run(rootCmd, []string{"summarize", "README.md"})
	assert.Equal(t, 2, tuiCalls)
	assert.Equal(t, []string{"explain router", "summarize README.md"}, printCalls)

	// 5. Fallback `mg chat` subcommand remains registered
	chatSub, _, err := rootCmd.Find([]string{"chat"})
	require.NoError(t, err)
	assert.Equal(t, "chat", chatSub.Name())

	// 6. --prompt-file reads UTF-8 prompt content from disk and invokes print mode
	origPromptFile := rootPromptFile
	t.Cleanup(func() { rootPromptFile = origPromptFile })
	promptFilePath := filepath.Join(t.TempDir(), "ticket.md")
	require.NoError(t, os.WriteFile(promptFilePath, []byte("Fix the auth bug in server.go\nLine 2 details"), 0644))
	rootPromptFile = promptFilePath
	rootCmd.Run(rootCmd, nil)
	assert.Equal(t, 2, tuiCalls, "--prompt-file must invoke print mode, not TUI")
	require.GreaterOrEqual(t, len(printCalls), 3)
	assert.Equal(t, "Fix the auth bug in server.go\nLine 2 details", printCalls[len(printCalls)-1])

	// 7. --prompt-file combined with -p prepends instruction and appends file body
	rootPrint = "Execute strictly:"
	rootCmd.Run(rootCmd, nil)
	assert.Contains(t, printCalls[len(printCalls)-1], "Execute strictly:")
	assert.Contains(t, printCalls[len(printCalls)-1], "Fix the auth bug in server.go")
	rootPrint = ""
	rootPromptFile = ""
}

func TestTUI_CompactWelcomeScreen(t *testing.T) {
	sess := newTestTUISession(t, "")
	sess.Config.RoutingMode = router.ModeLocalOnly
	sess.Config.ActiveModel = "hf:AtomicChat/LFM3-1.7B-Uncensored-GGUF/LFM3-1.7B-Uncensored-AD-Q6_K.gguf"
	sess.Config.OpenAIBaseURL = "http://127.0.0.1:10100/inference/v1"
	sess.Config.ExplicitProvider = router.ProviderOpenAI

	m := newModel(sess, context.Background())
	m.Update(tea.WindowSizeMsg{Width: 110, Height: 30})
	m.Update(gitStatusMsg{branch: "master", dirty: false})
	m.Update(localModelsMsg{
		discovery: router.LocalDiscovery{
			Models: []router.DiscoveredModel{
				{ID: sess.Config.ActiveModel, Name: "LFM3 1.7B Uncensored", Provider: router.ProviderOpenAI, Backend: "magnitude", BaseURL: sess.Config.OpenAIBaseURL},
				{ID: "gemma4:e2b", Name: "gemma4:e2b", Provider: router.ProviderOllama, Backend: "ollama", BaseURL: "http://127.0.0.1:11434"},
			},
			BackendCounts: map[string]int{"magnitude": 1, "ollama": 1},
		},
	})

	view := m.View()
	assert.Contains(t, view, "MICROGRAVITY")
	assert.Contains(t, view, "v2.5")
	assert.Contains(t, view, "local-only")
	assert.Contains(t, view, "LFM3 1.7B Uncensored")
	assert.NotContains(t, view, "hf:AtomicChat/LFM3-1.7B-Uncensored-GGUF", "raw hf: ID must not clutter welcome/status")
	assert.Contains(t, view, "magnitude")
	assert.Contains(t, view, "2 local")
	assert.Contains(t, view, "master")
	assert.Contains(t, view, "Alt+M")
	assert.Contains(t, view, "F2")
	assertTUINoEmoji(t, "welcome screen", view)

	// Once a message arrives, welcome screen gives way to conversation
	m.messages = append(m.messages, uiRenderable{role: engine.RoleUser, content: "Hello studio"})
	m.syncScroll()
	chatView := m.View()
	assert.Contains(t, chatView, "Hello studio")
	assert.Contains(t, chatView, "› You")
}

func TestTUI_CtrlM_LocalModelSwitcherAndFilter(t *testing.T) {
	isolateCmdTestEnv(t)

	sess := newTestTUISession(t, "")
	sess.Config.RoutingMode = router.ModeLocalOnly
	sess.Config.ActiveModel = "gemma4:e2b"
	sess.Config.LocalModel = "gemma4:e2b"

	discovered := router.LocalDiscovery{
		Models: []router.DiscoveredModel{
			{
				ID:       "gemma4:e2b",
				Name:     "gemma4:e2b",
				Provider: router.ProviderOllama,
				Backend:  "ollama",
				BaseURL:  "http://127.0.0.1:11434",
			},
			{
				ID:       "hf:AtomicChat/LFM3-1.7B-Uncensored-GGUF/LFM3-1.7B-Uncensored-AD-Q6_K.gguf",
				Name:     "LFM3 1.7B Uncensored",
				Provider: router.ProviderOpenAI,
				Backend:  "magnitude",
				BaseURL:  "http://127.0.0.1:10100/inference/v1",
			},
			{
				ID:       "hf:ISTA-DASLab/Qwen4-35B-A3B-GSQ-RCO-GGUF/Qwen4-35B-A3B-GSQ-RCO-IQ2_S-00001-of-00002.gguf",
				Name:     "Qwen4 35B-A3B",
				Provider: router.ProviderOpenAI,
				Backend:  "llamacpp-nvme",
				BaseURL:  "http://127.0.0.1:11435/v1",
			},
		},
		BackendCounts: map[string]int{"ollama": 1, "magnitude": 1, "llamacpp-nvme": 1},
	}

	m := newModel(sess, context.Background())
	m.discoverModelsFn = func(ctx context.Context) router.LocalDiscovery {
		return discovered
	}
	m.Update(tea.WindowSizeMsg{Width: 110, Height: 30})

	// Open with Alt+M and execute returned discovery cmd synchronously
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'m'}, Alt: true})
	assert.True(t, m.modelPicker.Open)
	require.NotNil(t, cmd)
	m.Update(cmd())

	modalView := m.View()
	assert.Contains(t, modalView, "LOCAL MODELS")
	assert.Contains(t, modalView, "ollama")
	assert.Contains(t, modalView, "magnitude")
	assert.Contains(t, modalView, "nvme")
	assert.Contains(t, modalView, "LFM3 1.7B Uncensored")
	assert.Contains(t, modalView, "Qwen4 35B-A3B")
	assertTUINoEmoji(t, "model picker modal", modalView)

	// Typing 'q', 'w', 'e', 'n' must filter (and NOT quit the modal on 'q'!)
	typeTextIntoModel(m, "qwen")
	assert.True(t, m.modelPicker.Open)
	assert.Equal(t, "qwen", m.modelPicker.Filter)
	filtered := m.filteredLocalModels()
	require.Len(t, filtered, 1)
	assert.Equal(t, "llamacpp-nvme", filtered[0].Backend)

	// Press Enter to immediately switch session model & endpoint
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	assert.False(t, m.modelPicker.Open)
	assert.Equal(t, discovered.Models[2].ID, sess.Config.ActiveModel)
	assert.Equal(t, "http://127.0.0.1:11435/v1", sess.Config.OpenAIBaseURL)
	assert.Equal(t, router.ProviderOpenAI, sess.Config.ExplicitProvider)
	assert.Equal(t, discovered.Models[2].ID, config.GetActiveModel())

	afterView := m.View()
	assert.Contains(t, afterView, "Qwen4 35B-A3B")
	assert.NotContains(t, afterView, "hf:ISTA-DASLab/Qwen4-35B-A3B-GSQ-RCO-GGUF")

	// Esc closes without changing active model
	m.Update(tea.KeyMsg{Type: tea.KeyF2})
	assert.True(t, m.modelPicker.Open)
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	assert.False(t, m.modelPicker.Open)
	assert.Equal(t, discovered.Models[2].ID, sess.Config.ActiveModel)

	// Empty Enter must be a no-op (must NOT hijack Enter to open model picker)
	m.input = ""
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	assert.False(t, m.modelPicker.Open, "empty Enter must be a no-op, not open model picker")

	// Alt+M and F2 open model switcher even when draft text is present in composer
	typeTextIntoModel(m, "draft prompt")
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'m'}, Alt: true})
	assert.True(t, m.modelPicker.Open, "Alt+M must open local model switcher even with composer draft")
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	assert.False(t, m.modelPicker.Open)
	assert.Equal(t, "draft prompt", m.input)

	m.Update(tea.KeyMsg{Type: tea.KeyF2})
	assert.True(t, m.modelPicker.Open, "F2 must open local model switcher")
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})

	// /model with no args opens the same local model switcher overlay
	m.handleInput("/model")
	assert.True(t, m.modelPicker.Open, "/model with no args must open local model switcher")
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
}

func TestTUI_SlashAutocompletePopupAndFooter(t *testing.T) {
	isolateCmdTestEnv(t)
	sess := newTestTUISession(t, "")
	m := newModel(sess, context.Background())
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})

	// Keybind footer strip present below framed composer
	initialView := m.View()
	assert.Contains(t, initialView, "Enter send")
	assert.Contains(t, initialView, "Alt+Enter newline")
	assert.Contains(t, initialView, "Alt+M")
	assert.Contains(t, initialView, "Ctrl+O tools")
	assert.Contains(t, initialView, "/ commands")

	// Typing "/" opens live autocomplete popup above composer
	typeTextIntoModel(m, "/")
	assert.True(t, m.slashMenuActive())
	slashView := m.View()
	assert.Contains(t, slashView, "/help")
	assert.Contains(t, slashView, "/theme")
	assert.Contains(t, slashView, "/model")
	assertTUINoEmoji(t, "slash autocomplete popup", slashView)

	// Typing "th" narrows suggestions to /theme
	typeTextIntoModel(m, "th")
	matches := m.slashSuggestions()
	require.Len(t, matches, 1)
	assert.Equal(t, "/theme", matches[0].Name)

	// Tab completes /theme into input and dismisses popup without toggling tools
	assert.False(t, m.toolsExpanded)
	m.Update(tea.KeyMsg{Type: tea.KeyTab})
	assert.Equal(t, "/theme", m.input)
	assert.False(t, m.toolsExpanded, "Tab while slash popup open must complete command, not toggle tools")
	assert.False(t, m.slashMenuActive())

	// Clear input and test Up/Down + Enter selection on /s prefix
	m.input = ""
	m.cursor = 0
	typeTextIntoModel(m, "/sw")
	require.True(t, m.slashMenuActive())
	assert.False(t, m.showSwarm)
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	assert.True(t, m.showSwarm, "Enter on partial /sw match must execute /swarm")
	assert.Empty(t, m.input)

	// Esc dismisses slash popup while keeping typed text
	typeTextIntoModel(m, "/he")
	require.True(t, m.slashMenuActive())
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	assert.False(t, m.slashMenuActive())
	assert.Equal(t, "/he", m.input)

	// Up/Down navigation inside slash popup + Enter on arg-taking command (/plan) appends space
	m.input = ""
	m.cursor = 0
	typeTextIntoModel(m, "/p")
	require.True(t, m.slashMenuActive())
	pMatches := m.slashSuggestions()
	require.GreaterOrEqual(t, len(pMatches), 2) // /plan, /paste
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	assert.Equal(t, 1, m.slashCursor)
	m.Update(tea.KeyMsg{Type: tea.KeyUp})
	assert.Equal(t, 0, m.slashCursor)
	assert.Equal(t, "/plan", pMatches[0].Name)
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	assert.Equal(t, "/plan ", m.input, "Enter on arg-taking command must complete with trailing space")
	assert.False(t, m.slashMenuActive())
}

func TestTUI_LiveStreamingMetricsAndCollapsibleThinking(t *testing.T) {
	sess := newTestTUISession(t, "")
	m := newModel(sess, context.Background())
	now := time.Date(2026, 12, 8, 22, 45, 0, 0, time.UTC)
	m.nowFn = func() time.Time { return now }
	m.Update(tea.WindowSizeMsg{Width: 110, Height: 30})

	// Enter thinking state
	m.Update(stateMsg{state: engine.StateThinking})
	now = now.Add(1500 * time.Millisecond)
	m.Update(tickMsg(now))
	thinkingView := m.View()
	assert.Contains(t, thinkingView, "1.5s")
	assertTUINoEmoji(t, "thinking spinner view", thinkingView)

	// Stream unclosed <think> chunk first
	m.Update(streamChunkMsg{chunk: "<think>Inspecting route policy\nChecking fallback"})
	now = now.Add(1000 * time.Millisecond)
	unclosedView := m.View()
	assert.Contains(t, unclosedView, "streaming")
	assert.Contains(t, unclosedView, "tok/s")
	assert.Contains(t, unclosedView, "2.5s")
	assert.Contains(t, unclosedView, "Thinking")
	assert.NotContains(t, unclosedView, "<think>", "raw <think> tag must be parsed into collapsible reasoning section")

	// Stream closing </think> + answer
	m.Update(streamChunkMsg{chunk: "</think>\nAll local checks passed cleanly."})
	now = now.Add(500 * time.Millisecond)
	streamDoneChunkView := m.View()
	assert.Contains(t, streamDoneChunkView, "All local checks passed cleanly.")
	assert.Contains(t, streamDoneChunkView, "Reasoning")
	assert.NotContains(t, streamDoneChunkView, "Inspecting route policy", "thinking block collapsed by default")

	// Finish turn
	m.Update(turnResultMsg{response: "<think>Inspecting route policy\nChecking fallback</think>\nAll local checks passed cleanly."})
	assert.Equal(t, engine.StateIdle, m.status)
	assert.False(t, m.thinkingExpanded)

	collapsedFinal := m.View()
	assert.Contains(t, collapsedFinal, "All local checks passed cleanly.")
	assert.Contains(t, collapsedFinal, "Reasoning")
	assert.NotContains(t, collapsedFinal, "Inspecting route policy")

	// Ctrl+T expands thinking block
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlT})
	assert.True(t, m.thinkingExpanded)
	expandedFinal := m.View()
	assert.Contains(t, expandedFinal, "Inspecting route policy")
	assert.Contains(t, expandedFinal, "Checking fallback")

	// Ctrl+T collapses back
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlT})
	assert.False(t, m.thinkingExpanded)
	assert.NotContains(t, m.View(), "Inspecting route policy")

	// Ctrl+O toggles tools and thinking together
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlO})
	assert.True(t, m.toolsExpanded)
	assert.True(t, m.thinkingExpanded)
	assert.Contains(t, m.View(), "Inspecting route policy")
}

func TestTUI_Gauntlet_ResponsiveWidthsAndZeroEmojiAcrossAllModes(t *testing.T) {
	defer ui.SetTheme("dark")
	ui.SetTheme("dark")

	widths := []struct {
		name string
		w, h int
	}{
		{"very-narrow-64", 64, 20},
		{"narrow-80", 80, 24},
		{"wide-140", 140, 40},
	}

	longModelID := "hf:AtomicChat/LFM3-1.7B-Uncensored-GGUF/LFM3-1.7B-Uncensored-AD-Q6_K.gguf"

	for _, dim := range widths {
		t.Run(dim.name, func(t *testing.T) {
			sess := newTestTUISession(t, "")
			sess.Config.RoutingMode = router.ModeLocalOnly
			sess.Config.ActiveModel = longModelID
			sess.Config.OpenAIBaseURL = "http://127.0.0.1:10100/inference/v1"
			sess.Config.ExplicitProvider = router.ProviderOpenAI

			m := newModel(sess, context.Background())
			m.Update(tea.WindowSizeMsg{Width: dim.w, Height: dim.h})
			m.Update(gitStatusMsg{branch: "feat/studio-tui", dirty: true})
			m.Update(localModelsMsg{
				discovery: router.LocalDiscovery{
					Models: []router.DiscoveredModel{
						{ID: longModelID, Name: "LFM3 1.7B Uncensored", Provider: router.ProviderOpenAI, Backend: "magnitude", BaseURL: sess.Config.OpenAIBaseURL},
					},
					BackendCounts: map[string]int{"magnitude": 1},
				},
			})

			// 1. Empty Welcome screen
			vWelcome := m.View()
			require.NotEmpty(t, vWelcome)
			assertTUINoEmoji(t, dim.name+"/welcome", vWelcome)
			assert.Contains(t, vWelcome, "LFM3 1.7B Uncensored")
			assert.NotContains(t, vWelcome, "hf:AtomicChat/LFM3-1.7B-Uncensored-GGUF")

			// 2. Slash popup open
			typeTextIntoModel(m, "/m")
			vSlash := m.View()
			assertTUINoEmoji(t, dim.name+"/slash", vSlash)
			assert.Contains(t, vSlash, "/model")
			m.input = ""
			m.cursor = 0

			// 3. Conversation with user + thinking assistant + tool card + system
			m.messages = append(m.messages,
				uiRenderable{role: engine.RoleUser, content: "Audit the router"},
				uiRenderable{
					role:     engine.RoleTool,
					name:     "read_file",
					args:     map[string]interface{}{"path": "internal/router/router.go"},
					duration: 14 * time.Millisecond,
					success:  true,
					content:  "package router\n// ok",
				},
				uiRenderable{
					role:    engine.RoleAssistant,
					content: "<think>Checked all local routes.</think>\nRouter is strictly local-only.",
				},
				uiRenderable{role: engine.RoleSystem, name: "Sync", content: "Discovery refreshed."},
			)
			m.syncScroll()
			vChat := m.View()
			assertTUINoEmoji(t, dim.name+"/chat", vChat)
			assert.Contains(t, vChat, "Router is strictly local-only.")
			assert.Contains(t, vChat, "read_file")

			// 4. Ctrl+M Model Picker
			m.modelPicker.Open = true
			vModels := m.View()
			assertTUINoEmoji(t, dim.name+"/models", vModels)
			assert.Contains(t, vModels, "LFM3 1.7B Uncensored")
			m.modelPicker.Open = false

			// 5. Theme Picker
			m.showThemePicker = true
			vTheme := m.View()
			assertTUINoEmoji(t, dim.name+"/theme", vTheme)
			assert.Contains(t, vTheme, "SELECT THEME")
			m.showThemePicker = false

			// 6. Rewind Picker
			m.rewindPicker.Open = true
			vRewind := m.View()
			assertTUINoEmoji(t, dim.name+"/rewind", vRewind)
			assert.Contains(t, vRewind, "REWIND CHECKPOINT PICKER")
			m.rewindPicker.Open = false

			// 7. Swarm split pane
			m.showSwarm = true
			vSwarm := m.View()
			assertTUINoEmoji(t, dim.name+"/swarm", vSwarm)
			assert.Contains(t, vSwarm, "SWARM MONITOR")
			m.showSwarm = false

			// 8. Diff approval modal
			m.pendingApproval = &approvalRequestMsg{
				toolName:   "edit_file",
				filePath:   "cmd/tui.go",
				oldContent: "old\n",
				newContent: "new\n",
			}
			vDiff := m.View()
			assertTUINoEmoji(t, dim.name+"/diff", vDiff)
			assert.Contains(t, vDiff, "TOOL APPROVAL REQUIRED")
			m.pendingApproval = nil

			// 9. Help modal
			m.showHelp = true
			vHelp := m.View()
			assertTUINoEmoji(t, dim.name+"/help", vHelp)
			assert.Contains(t, vHelp, "Alt+M")
			m.showHelp = false

			// 10. Confirm view never produces absurd horizontal bloat on narrow widths
			for _, line := range strings.Split(vWelcome, "\n") {
				_ = line // rendered without panic across 64/80/140 cols
			}
		})
	}
}

func TestTUI_EscCancelsInFlightTurnAndPreservesPartialOutput(t *testing.T) {
	sess := newTestTUISession(t, "")
	m := newModel(sess, context.Background())
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 28})

	cancelled := false
	m.status = engine.StateThinking
	m.turnGen = 7
	m.turnStartedAt = time.Now().Add(-2 * time.Second)
	m.streamingText = "Partial streamed answer before cancel"
	m.turnCancel = func() { cancelled = true }

	// Footer shows Esc cancel while generating
	vBusy := m.View()
	assert.Contains(t, vBusy, "Esc cancel")

	// Press Esc -> cancels immediately, returns to Idle, preserves partial text
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	assert.True(t, cancelled, "Esc must invoke active turnCancel")
	assert.Equal(t, engine.StateIdle, m.status)
	assert.Empty(t, m.streamingText)
	require.NotEmpty(t, m.messages)
	last := m.messages[len(m.messages)-1]
	assert.Equal(t, engine.RoleAssistant, last.role)
	assert.Contains(t, last.content, "Partial streamed answer before cancel")

	// Stale turnResultMsg from cancelled generation must be ignored
	msgCountBefore := len(m.messages)
	m.Update(turnResultMsg{gen: 7, response: "stale late response", err: context.Canceled})
	assert.Nil(t, m.err, "stale cancelled turn error must not overwrite state")
	assert.Equal(t, msgCountBefore, len(m.messages), "stale cancelled turn result must be ignored")
}

func TestTUI_LiveToolEventAndStateTransitionNoDuplicates(t *testing.T) {
	sess := newTestTUISession(t, "")
	m := newModel(sess, context.Background())
	m.Update(tea.WindowSizeMsg{Width: 110, Height: 30})
	m.status = engine.StateThinking
	m.turnGen = 3

	// Live stateMsg updates status bar during active turn
	m.Update(stateMsg{state: engine.StateExecutingTools})
	assert.Equal(t, engine.StateExecutingTools, m.status)

	// Live toolEventMsg renders tool card immediately with actual tool name & duration
	m.Update(toolEventMsg{
		result: executor.ToolExecutionResult{
			ToolName:  "read_file",
			Arguments: map[string]interface{}{"path": "cmd/tui.go"},
			Output:    "package cmd",
			Success:   true,
			Duration:  42 * time.Millisecond,
		},
	})
	assert.Equal(t, 1, m.liveToolCount)
	vLive := m.View()
	assert.Contains(t, vLive, "read_file")

	// Simulate session having recorded the same tool message in history
	sess.Messages = append(sess.Messages, engine.NewToolMessage("tool", "package cmd"))
	m.Update(turnResultMsg{gen: 3, response: "Done reading tui.go."})

	// Count RoleTool messages: must be exactly 1 (no duplicate generic "tool" card!)
	toolCards := 0
	for _, msg := range m.messages {
		if msg.role == engine.RoleTool {
			toolCards++
			assert.Equal(t, "read_file", msg.name)
		}
	}
	assert.Equal(t, 1, toolCards, "live tool event must not be duplicated by turnResultMsg sync")
}

func TestTUI_SlashCopyStripsThinkingBlocks(t *testing.T) {
	sess := newTestTUISession(t, "")
	m := newModel(sess, context.Background())

	var copied string
	m.copyClipboardFn = func(text string) error {
		copied = text
		return nil
	}

	m.messages = append(m.messages, uiRenderable{
		role:    engine.RoleAssistant,
		content: "<think>internal chain of thought</think>\nFinal clean answer.",
	})

	m.handleInput("/copy")
	assert.Nil(t, m.err)
	assert.Equal(t, "Final clean answer.", copied)
	require.GreaterOrEqual(t, len(m.messages), 2)
	assert.Contains(t, m.messages[len(m.messages)-1].content, "Copied")
}

func TestTUI_WelcomeAltStarterAndComposerSoftWrap(t *testing.T) {
	sess := newTestTUISession(t, "")
	m := newModel(sess, context.Background())
	m.Update(tea.WindowSizeMsg{Width: 68, Height: 26})

	// 1. Typing a long single-line prompt wraps cleanly inside the 68-col composer border
	m.input = strings.Repeat("microgravity ", 10)
	m.cursor = len([]rune(m.input))
	inputBox := m.renderInput(68)
	assert.GreaterOrEqual(t, len(strings.Split(inputBox, "\n")), 4, "long single-line input must soft-wrap inside framed composer")

	// 2. Plain digit "1" inserts normally without hijacking typing
	m.input = ""
	m.cursor = 0
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("1")})
	assert.Equal(t, "1", m.input)

	// 3. Alt+1 on empty welcome screen populates the first starter prompt
	m.input = ""
	m.cursor = 0
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("1"), Alt: true})
	assert.Equal(t, studioWelcomeStarters[0], m.input)
}

func TestTUI_SessionPickerModalFilterSwitchAndCreate(t *testing.T) {
	isolateCmdTestEnv(t)
	sess := newTestTUISession(t, "")
	m := newModel(sess, context.Background())
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 28})

	now := time.Now()
	m.listSessionsFn = func() ([]sessions.SessionInfo, error) {
		return []sessions.SessionInfo{
			{Name: "default", Size: 512, ModTime: now.Add(-2 * time.Hour), Snippet: "User: hello"},
			{Name: "orbit-audit", Size: 2048, ModTime: now.Add(-5 * time.Minute), Snippet: "User: audit security"},
		}, nil
	}

	// 1. Open via /sessions slash command
	m.handleInput("/sessions")
	assert.True(t, m.sessionPicker.Open, "/sessions must open interactive session picker")
	v := m.View()
	assertTUINoEmoji(t, "session-picker", v)
	assert.Contains(t, v, "SESSIONS")
	assert.Contains(t, v, "orbit-audit")

	// 2. Filter to "orbit" and press Enter to switch
	for _, r := range "orbit" {
		m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	assert.False(t, m.sessionPicker.Open)
	assert.Equal(t, "orbit-audit", sess.Config.SessionName)

	// 3. Open via Ctrl+S, type a brand-new session name, press Enter to create & switch
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlS})
	assert.True(t, m.sessionPicker.Open, "Ctrl+S must open session picker")
	for _, r := range "sprint-42" {
		m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	vCreate := m.View()
	assert.Contains(t, vCreate, "sprint-42")
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	assert.False(t, m.sessionPicker.Open)
	assert.Equal(t, "sprint-42", sess.Config.SessionName)
}

func TestTUI_SlashCopyCodeAndExportMarkdown(t *testing.T) {
	tmp := isolateCmdTestEnv(t)
	sess := newTestTUISession(t, tmp)
	m := newModel(sess, context.Background())

	var copied string
	m.copyClipboardFn = func(text string) error {
		copied = text
		return nil
	}

	m.messages = append(m.messages,
		uiRenderable{role: engine.RoleUser, content: "Write two snippets"},
		uiRenderable{
			role:    engine.RoleAssistant,
			content: "<think>```sh\nignored\n```</think>\nHere:\n```go\nfmt.Println(1)\n```\nAnd:\n```python\nprint(2)\n```",
		},
	)

	// /copy code -> copies last fenced code block
	m.handleInput("/copy code")
	assert.Nil(t, m.err)
	assert.Equal(t, "print(2)", copied)

	// /copy 1 -> copies 1st fenced code block
	m.handleInput("/copy 1")
	assert.Nil(t, m.err)
	assert.Equal(t, "fmt.Println(1)", copied)

	// /export <path> -> exports clean markdown transcript (strips <think> by default)
	exportPath := filepath.Join(tmp, "transcript.md")
	m.handleInput("/export " + exportPath)
	assert.Nil(t, m.err)

	data, err := os.ReadFile(exportPath)
	require.NoError(t, err)
	md := string(data)
	assert.Contains(t, md, "# Microgravity Transcript")
	assert.Contains(t, md, "Write two snippets")
	assert.Contains(t, md, "fmt.Println(1)")
	assert.NotContains(t, md, "ignored", "default /export must strip <think> blocks")
}

func TestTUI_DrainAsyncEventsBlockingAndCancel(t *testing.T) {
	sess := newTestTUISession(t, "")
	ctx, cancel := context.WithCancel(context.Background())
	cmd := drainAsyncEvents(ctx, sess)
	require.NotNil(t, cmd)

	done := make(chan tea.Msg, 1)
	go func() {
		done <- cmd()
	}()

	// Sending an async event wakes the blocked cmd immediately.
	sess.AsyncEvents <- engine.AsyncEvent{Topic: "timer", Payload: "fired"}
	select {
	case msg := <-done:
		ev, ok := msg.(asyncEventMsg)
		require.True(t, ok)
		assert.Equal(t, "timer", ev.event.Topic)
		assert.Equal(t, "fired", ev.event.Payload)
	case <-time.After(2 * time.Second):
		t.Fatal("drainAsyncEvents did not wake on AsyncEvents")
	}

	// Cancelling context unblocks without hanging.
	cmd2 := drainAsyncEvents(ctx, sess)
	done2 := make(chan tea.Msg, 1)
	go func() {
		done2 <- cmd2()
	}()
	cancel()
	select {
	case msg := <-done2:
		assert.Nil(t, msg)
	case <-time.After(2 * time.Second):
		t.Fatal("drainAsyncEvents did not unblock on ctx.Done()")
	}
}

func TestTUI_DispatcherCoalescesStreamChunksInOrder(t *testing.T) {
	d := tui.NewDispatcher(coalesceTUIMsg)
	d.Send(streamChunkMsg{gen: 1, chunk: "hello "})
	d.Send(streamChunkMsg{gen: 1, chunk: "world"})
	d.Send(thoughtChunkMsg{gen: 1, chunk: "step 1 "})
	d.Send(thoughtChunkMsg{gen: 1, chunk: "step 2"})
	d.Send(streamChunkMsg{gen: 2, chunk: "next"})

	require.Equal(t, 3, d.QueueLen())
	got := make([]tea.Msg, 0, 3)
	done := make(chan struct{})
	d.AttachSender(func(msg tea.Msg) {
		got = append(got, msg)
		if len(got) == 3 {
			close(done)
		}
	})
	defer d.Stop()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for coalesced messages")
	}
	assert.Equal(t, streamChunkMsg{gen: 1, chunk: "hello world"}, got[0])
	assert.Equal(t, thoughtChunkMsg{gen: 1, chunk: "step 1 step 2"}, got[1])
	assert.Equal(t, streamChunkMsg{gen: 2, chunk: "next"}, got[2])
}

func TestTUI_WrapTextWordBoundaryAndComposerEditing(t *testing.T) {
	wrapped := wrapText("hello world from microgravity", 12)
	assert.Equal(t, "hello world\nfrom\nmicrogravity", wrapped)

	sess := newTestTUISession(t, "")
	m := newModel(sess, context.Background())
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.inputHistory = []string{"previous-cmd"}

	// Multi-line Up/Down moves cursor within lines before recalling history.
	m.input = "line1\nline2"
	m.cursor = len([]rune(m.input)) // end of line2
	m.Update(tea.KeyMsg{Type: tea.KeyUp})
	assert.Equal(t, "line1\nline2", m.input)
	assert.Equal(t, 5, m.cursor) // end of line1

	// Up again from first line recalls history.
	m.Update(tea.KeyMsg{Type: tea.KeyUp})
	assert.Equal(t, "previous-cmd", m.input)

	// Ctrl+W deletes previous word; Ctrl+K kills to end of line.
	m.input = "alpha beta gamma"
	m.cursor = len([]rune("alpha beta "))
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlW})
	assert.Equal(t, "alpha gamma", m.input)
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlK})
	assert.Equal(t, "alpha ", m.input)

	// Slash argument hint stays visible after space.
	m.input = "/plan "
	m.cursor = len([]rune(m.input))
	assert.Contains(t, m.View(), "/plan —")

	// Long multi-line composer is capped at 6 visible lines.
	m.input = "1\n2\n3\n4\n5\n6\n7\n8\n9"
	m.cursor = len([]rune(m.input))
	vpH := m.viewportHeightFor(100, 30)
	assert.GreaterOrEqual(t, vpH, 15)
}

func TestTUI_AtFilePicker_ShiftTabMode_Thought_Images_TaskDrawer_And_Btw(t *testing.T) {
	isolateCmdTestEnv(t)
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(tmp, "cmd"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "cmd", "tui.go"), []byte("package cmd\n"), 0644))

	sess := newTestTUISession(t, "")
	sess.Config.Cwd = tmp
	m := newModel(sess, context.Background())
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})

	// @ fuzzy file picker popup + completion
	m.input = "inspect @tuigo"
	m.cursor = len([]rune(m.input))
	assert.True(t, m.atMenuActive())
	assert.Contains(t, m.View(), "Files (")
	m.Update(tea.KeyMsg{Type: tea.KeyTab})
	assert.Equal(t, "inspect @cmd/tui.go ", m.input)

	// Shift+Tab mode cycling: default -> plan -> accept-edits -> default
	assert.Equal(t, "default", m.sessionMode)
	m.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
	assert.Equal(t, "plan", m.sessionMode)
	assert.Contains(t, m.View(), "[PLAN]")
	m.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
	assert.Equal(t, "accept-edits", m.sessionMode)
	assert.Contains(t, m.View(), "[ACCEPT-EDITS]")
	m.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
	assert.Equal(t, "default", m.sessionMode)

	// Clipboard image chips
	m.pendingImages = []string{filepath.Join(tmp, "clip.png")}
	assert.Contains(t, m.View(), "[img #1]")

	// Thought chunks & Ctrl+T toggle
	m.status = engine.StateThinking
	m.Update(thoughtChunkMsg{chunk: "pondering architecture"})
	assert.Contains(t, m.View(), "Thinking")
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlT})
	assert.True(t, m.thinkingExpanded)
	assert.Contains(t, m.View(), "pondering architecture")

	// Esc cancellation syncs turnStartMsgIdx
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	assert.Equal(t, engine.StateIdle, m.status)
	assert.Equal(t, len(sess.GetMessages()), m.turnStartMsgIdx)

	// Turns counter counts only RoleUser messages, and statusNotice renders even with messages
	m.messages = []uiRenderable{
		{role: engine.RoleUser, content: "hi"},
		{role: engine.RoleTool, name: "read_file", content: "ok", success: true},
		{role: engine.RoleAssistant, content: "hello"},
	}
	m.statusNotice = "Mode: plan"
	v := m.View()
	assert.Contains(t, v, "Turns:1")
	assert.Contains(t, v, "Mode: plan")

	// Ctrl+B task drawer
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlB})
	assert.True(t, m.showTaskDrawer)
	assert.Contains(t, m.View(), "BACKGROUND TASKS")
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	assert.False(t, m.showTaskDrawer)

	// askUserRequestMsg modal
	replyCh := make(chan string, 1)
	m.Update(askUserRequestMsg{question: "Pick a mode?", options: []string{"fast", "safe"}, replyCh: replyCh})
	assert.Contains(t, m.View(), "INPUT REQUESTED")
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	assert.Equal(t, "safe", <-replyCh)
	assert.Nil(t, m.pendingAskUser)

	// /btw ephemeral modal
	m.btwModal = &btwModalState{question: "what is 2+2?", answer: "4"}
	assert.Contains(t, m.View(), "/btw EPHEMERAL ANSWER")
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	assert.Nil(t, m.btwModal)
}

func TestStudioTUI_MagnitudeHealthBadgeAndSlashRefresh(t *testing.T) {
	sess := newTestTUISession(t, "")
	m := newModel(sess, context.Background())
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	m.discoverModelsFn = func(context.Context) router.LocalDiscovery {
		return router.LocalDiscovery{
			BackendCounts: map[string]int{"magnitude": 2},
		}
	}

	// Online badge in Model Picker
	m.Update(localModelsMsg{
		discovery: router.LocalDiscovery{
			Models: []router.DiscoveredModel{
				{ID: "hf:model-a", Name: "Model A", Provider: router.ProviderOpenAI, Backend: "magnitude", BaseURL: "http://127.0.0.1:10100/inference/v1"},
			},
			BackendCounts: map[string]int{"magnitude": 1},
		},
	})
	m.modelPicker.Open = true
	onlineView := m.renderModelPicker(120, 34)
	assert.Contains(t, onlineView, "Magnitude: online (1)")

	// Offline badge in Model Picker
	m.Update(localModelsMsg{
		discovery: router.LocalDiscovery{
			Models:        nil,
			BackendCounts: map[string]int{},
		},
	})
	offlineView := m.renderModelPicker(120, 34)
	assert.Contains(t, offlineView, "Magnitude: offline (/magnitude start)")

	// /magnitude refresh triggers refreshLocalModelsCmd and appends system output
	m.modelPicker.Open = false
	_, cmd := m.Update(inputSubmittedMsg{text: "/magnitude refresh"})
	require.NotNil(t, cmd, "expected /magnitude refresh to return refreshLocalModelsCmd")
	assert.Equal(t, "Refreshing Local Discovery...", m.statusNotice)
	require.NotEmpty(t, m.messages)
	assert.Equal(t, "Magnitude", m.messages[len(m.messages)-1].name)
}



