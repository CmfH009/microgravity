package ui

import (
	"errors"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var forbiddenStudioEmojis = []string{
	"👤", "🤖", "🌿", "🐝", "⚡", "🌌", "🔐", "🌐", "📂", "⚙️",
	"🧪", "🛠️", "⏱", "💡", "❗", "⚠️", "🛑", "🎨", "⏪",
}

func assertNoStudioEmoji(t *testing.T, label, rendered string) {
	t.Helper()
	for _, emoji := range forbiddenStudioEmojis {
		assert.NotContains(t, rendered, emoji, "%s must not contain emoji %q", label, emoji)
	}
}

func TestFormatShortModelName(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "Magnitude HF GGUF Uncensored",
			raw:  "hf:AtomicChat/LFM3-1.7B-Uncensored-GGUF/LFM3-1.7B-Uncensored-AD-Q6_K.gguf",
			want: "LFM3 1.7B Uncensored",
		},
		{
			name: "Magnitude HF GGUF QAD",
			raw:  "hf:LiquidAI/LFM3-1.7B-GGUF/LFM3-1.7B-QAD-Q4_0.gguf",
			want: "LFM3 1.7B",
		},
		{
			name: "Magnitude HF GGUF Extract",
			raw:  "hf:LiquidAI/LFM2-350M-Extract-GGUF/LFM2-350M-Extract-Q8_0.gguf",
			want: "LFM2 350M Extract",
		},
		{
			name: "Magnitude HF GGUF MoE 8B-A1B",
			raw:  "hf:LiquidAI/LFM2.5-8B-A1B-GGUF/LFM2.5-8B-A1B-Q6_K.gguf",
			want: "LFM2.5 8B-A1B",
		},
		{
			name: "Magnitude HF Sharded MoE Qwen4 35B-A3B",
			raw:  "hf:ISTA-DASLab/Qwen4-35B-A3B-GSQ-RCO-GGUF/Qwen4-35B-A3B-GSQ-RCO-IQ2_S-00001-of-00002.gguf",
			want: "Qwen4 35B-A3B",
		},
		{
			name: "Magnitude HF Author Duplicate Stripped",
			raw:  "hf:HauhauCS/Gemma-4-E4B-Uncensored-HauhauCS-Aggressive/Gemma-4-E4B-Uncensored-HauhauCS-Aggressive-Q4_K_P.gguf",
			want: "Gemma 4 E4B Uncensored Aggressive",
		},
		{
			name: "Magnitude HF 24B-A2B Uncensored",
			raw:  "hf:AtomicChat/LFM2.5-24B-A2B-Uncensored-GGUF/LFM2.5-24B-A2B-Uncensored-AD-Q4_K_M.gguf",
			want: "LFM2.5 24B-A2B Uncensored",
		},
		{
			name: "Magnitude HF Artemis",
			raw:  "hf:turintech/Qwen3.5-0.8B-Artemis-GGUF/Qwen3.5-0.8B-Artemis-Q5_K_M.gguf",
			want: "Qwen3.5 0.8B Artemis",
		},
		{
			name: "Ollama hf.co reference",
			raw:  "hf.co/Qwen/Qwen2.5-Coder-7B-Instruct-GGUF:Q4_K_M",
			want: "Qwen2.5 Coder 7B Instruct",
		},
		{
			name: "Magnitude local hash ID",
			raw:  "local:gemma4-q4_k_m:dc6ea8400312",
			want: "gemma4",
		},
		{
			name: "Windows GGUF file path",
			raw:  `C:\AgyHut\models\Qwen3.5-4B-Q4_K_M.gguf`,
			want: "Qwen3.5 4B",
		},
		{
			name: "Short Ollama tag preserved",
			raw:  "gemma4:e2b",
			want: "gemma4:e2b",
		},
		{
			name: "Short legacy Ollama tag preserved",
			raw:  "gemma:2b",
			want: "gemma:2b",
		},
		{
			name: "Short cloud model ID preserved",
			raw:  "gemini-3.6-flash",
			want: "gemini-3.6-flash",
		},
		{
			name: "Empty string stays empty",
			raw:  "",
			want: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, FormatShortModelName(tc.raw))
		})
	}
}

func TestSplitThinkingBlocks(t *testing.T) {
	t.Run("plain response without thinking tags", func(t *testing.T) {
		thinking, answer, inProgress := SplitThinkingBlocks("Clean answer.")
		assert.Empty(t, thinking)
		assert.Equal(t, "Clean answer.", answer)
		assert.False(t, inProgress)
	})

	t.Run("complete think block followed by answer", func(t *testing.T) {
		raw := "<think>\nStep 1: inspect files.\nStep 2: verify diff.\n</think>\n\nHere is the fix."
		thinking, answer, inProgress := SplitThinkingBlocks(raw)
		assert.Equal(t, "Step 1: inspect files.\nStep 2: verify diff.", thinking)
		assert.Equal(t, "Here is the fix.", answer)
		assert.False(t, inProgress)
	})

	t.Run("unclosed streaming think block", func(t *testing.T) {
		raw := "<think>Checking build graph...\nReading cmd/tui.go"
		thinking, answer, inProgress := SplitThinkingBlocks(raw)
		assert.Equal(t, "Checking build graph...\nReading cmd/tui.go", thinking)
		assert.Empty(t, answer)
		assert.True(t, inProgress)
	})

	t.Run("multiple reasoning blocks and case-insensitive tags", func(t *testing.T) {
		raw := "<THINK>First thought</THINK>Part A\n<reasoning>Second thought</reasoning>\nPart B"
		thinking, answer, inProgress := SplitThinkingBlocks(raw)
		assert.Contains(t, thinking, "First thought")
		assert.Contains(t, thinking, "Second thought")
		assert.Contains(t, answer, "Part A")
		assert.Contains(t, answer, "Part B")
		assert.False(t, inProgress)
	})
}

func TestRenderThinkingBlock_CollapsedVsExpanded(t *testing.T) {
	thinking := "Analyze router policy\nVerify local-only fallback\nCheck memory limits"

	collapsed := RenderThinkingBlock(thinking, false, false, 80)
	assert.Contains(t, collapsed, "Reasoning")
	assert.Contains(t, collapsed, "3 lines")
	assert.Contains(t, collapsed, "Ctrl+T")
	assert.NotContains(t, collapsed, "Analyze router policy")
	assertNoStudioEmoji(t, "collapsed thinking block", collapsed)

	expanded := RenderThinkingBlock(thinking, true, false, 80)
	assert.Contains(t, expanded, "Reasoning")
	assert.Contains(t, expanded, "Analyze router policy")
	assert.Contains(t, expanded, "Verify local-only fallback")
	assert.Contains(t, expanded, "│")
	assertNoStudioEmoji(t, "expanded thinking block", expanded)

	streaming := RenderThinkingBlock("Tracing call stack...", false, true, 80)
	assert.Contains(t, streaming, "Thinking")
	assertNoStudioEmoji(t, "streaming thinking block", streaming)
}

func TestMinimalistStudioThemeAndZeroEmojiComponents(t *testing.T) {
	defer SetTheme("dark")
	SetTheme("dark")

	// Minimalist Studio dark palette surfaces & monochrome + single cool accent
	assert.Equal(t, lipgloss.Color("#111318"), DarkTheme.Background)
	assert.Equal(t, lipgloss.Color("#181b22"), DarkTheme.Surface)
	assert.Equal(t, DarkTheme.Background, RoleColor(RoleBackground))
	assert.Equal(t, DarkTheme.Surface, RoleColor(RoleSurface))
	assert.Equal(t, DarkTheme.Border, RoleColor(RoleBorder))

	toolCollapsed := RenderCollapsibleToolCard("read_file", map[string]interface{}{"path": "cmd/tui.go"}, 15*time.Millisecond, true, "ok", false)
	toolExpanded := RenderCollapsibleToolCard("search_web", map[string]interface{}{"q": "test"}, 250*time.Millisecond, true, "result", true)
	toolFailed := RenderCollapsibleToolCard("exec_cmd", nil, 5*time.Millisecond, false, "exit 1", true)
	diffModal := RenderDiffApprovalModal("edit_file", "cmd/root.go", "old\n", "new\n", 90)
	alerts := RenderAlerts("> [!NOTE]\n> Studio note\n\n> [!WARNING]\n> Studio warn\n")

	require.NotEmpty(t, toolCollapsed)
	assertNoStudioEmoji(t, "toolCollapsed", toolCollapsed)
	assertNoStudioEmoji(t, "toolExpanded", toolExpanded)
	assertNoStudioEmoji(t, "toolFailed", toolFailed)
	assertNoStudioEmoji(t, "diffModal", diffModal)
	assertNoStudioEmoji(t, "alerts", alerts)
	assertNoStudioEmoji(t, "PrintHeader", PrintHeader("MICROGRAVITY"))
	assertNoStudioEmoji(t, "PrintAgentPrefix", PrintAgentPrefix())
	assertNoStudioEmoji(t, "PrintUserPrefix", PrintUserPrefix())
	assertNoStudioEmoji(t, "PrintSystemInfo", PrintSystemInfo("ready"))
	assertNoStudioEmoji(t, "PrintToolTitle", PrintToolTitle("read_file"))
	assertNoStudioEmoji(t, "PrintError", PrintError(errors.New("boom")))
}

func TestExtractCodeBlocks(t *testing.T) {
	raw := "<think>\n```sh\necho secret_thought\n```\n</think>\nFirst block:\n```go\npackage main\nfunc main() {}\n```\nSecond block:\n```python\nprint('ok')\n```\n"
	blocks := ExtractCodeBlocks(raw)
	require.Len(t, blocks, 2)
	assert.Equal(t, "go", blocks[0].Language)
	assert.Equal(t, "package main\nfunc main() {}", blocks[0].Code)
	assert.Equal(t, "python", blocks[1].Language)
	assert.Equal(t, "print('ok')", blocks[1].Code)
}

