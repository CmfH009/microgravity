package cmd

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	mgctx "github.com/CmfH009/microgravity/internal/context"
	"github.com/CmfH009/microgravity/internal/engine"
	"github.com/CmfH009/microgravity/internal/router"
	"github.com/CmfH009/microgravity/internal/subagent"
	"github.com/CmfH009/microgravity/internal/ui"
)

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
		probeCtx, cancel := context.WithTimeout(ctx, 16*time.Second)
		defer cancel()
		return localModelsMsg{discovery: fn(probeCtx)}
	}
}

func (m *model) activeSessionName() string {
	if m.sess != nil && strings.TrimSpace(m.sess.Config.SessionName) != "" {
		return m.sess.Config.SessionName
	}
	return "default"
}

func (m *model) activeModelName() string {
	if m.sess == nil {
		return "local"
	}
	if m.sess.Config.ActiveModel != "" {
		return m.sess.Config.ActiveModel
	}
	if m.sess.Config.CloudModel != "" {
		return m.sess.Config.CloudModel
	}
	if m.sess.Config.LocalModel != "" {
		return m.sess.Config.LocalModel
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

func drainAsyncEvents(ctx context.Context, sess *engine.Session) tea.Cmd {
	if sess == nil || sess.AsyncEvents == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return func() tea.Msg {
		select {
		case <-ctx.Done():
			return nil
		case ev, ok := <-sess.AsyncEvents:
			if !ok {
				return nil
			}
			return asyncEventMsg{event: ev}
		}
	}
}

func refreshFileIndexCmd(root string) tea.Cmd {
	return func() tea.Msg {
		idx, err := mgctx.BuildFileIndex(root, 5000)
		return fileIndexMsg{index: idx, err: err}
	}
}

func (m *model) turnCount() int {
	count := 0
	for _, msg := range m.messages {
		if msg.role == engine.RoleUser {
			count++
		}
	}
	return count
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
		if para == "" {
			lines = append(lines, "")
			continue
		}
		runes := []rune(para)
		for len(runes) > width {
			splitAt := -1
			for i := width; i > 0; i-- {
				if runes[i-1] == ' ' || runes[i-1] == '\t' {
					splitAt = i
					break
				}
			}
			if splitAt > 0 {
				line := strings.TrimRight(string(runes[:splitAt]), " \t")
				lines = append(lines, line)
				rest := runes[splitAt:]
				for len(rest) > 0 && (rest[0] == ' ' || rest[0] == '\t') {
					rest = rest[1:]
				}
				runes = rest
			} else {
				lines = append(lines, string(runes[:width]))
				runes = runes[width:]
			}
		}
		if len(runes) > 0 {
			lines = append(lines, string(runes))
		}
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
