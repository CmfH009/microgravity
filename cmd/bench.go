package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/CmfH009/microgravity/internal/config"
	"github.com/CmfH009/microgravity/internal/ollama"
	"github.com/CmfH009/microgravity/internal/openai"
	"github.com/CmfH009/microgravity/internal/pruner"
	"github.com/CmfH009/microgravity/internal/router"
	"github.com/CmfH009/microgravity/internal/ui"
	"github.com/spf13/cobra"
)

const defaultBenchPrompt = "Write a concise 40-word explanation of how a B-tree index speeds up SQL queries."

var (
	benchPrompt  string
	benchBackend string
	benchAll     bool
	benchLimit   int
	benchTimeout time.Duration
	benchJSON    bool
)

// BenchResult captures empirical local inference telemetry for a single model.
type BenchResult struct {
	Model         string        `json:"model"`
	DisplayName   string        `json:"display_name"`
	Backend       string        `json:"backend"`
	TTFT          time.Duration `json:"ttft_ns"`
	TTFTSeconds   float64       `json:"ttft_sec"`
	TotalDuration time.Duration `json:"total_ns"`
	TotalSeconds  float64       `json:"total_sec"`
	OutputTokens  int           `json:"output_tokens"`
	TokPerSec     float64       `json:"tok_per_sec"`
	Error         string        `json:"error,omitempty"`
}

type benchStreamRecorder struct {
	start        time.Time
	firstTokenAt time.Time
	buf          strings.Builder
}

func (r *benchStreamRecorder) Write(p []byte) (int, error) {
	if len(p) > 0 {
		if r.firstTokenAt.IsZero() {
			r.firstTokenAt = time.Now()
		}
		r.buf.Write(p)
	}
	return len(p), nil
}

// SelectBenchmarkTargets picks which discovered local models to benchmark based on
// CLI filters, backend filter, --all flag, or active model default.
func SelectBenchmarkTargets(
	disc router.LocalDiscovery,
	activeModel, backendFilter string,
	filters []string,
	benchAll bool,
	limit int,
) []router.DiscoveredModel {
	if len(disc.Models) == 0 {
		return nil
	}

	bFilter := strings.ToLower(strings.TrimSpace(backendFilter))
	matchesBackend := func(dm router.DiscoveredModel) bool {
		if bFilter == "" {
			return true
		}
		tag := strings.ToLower(formatBackendTag(dm.Backend))
		raw := strings.ToLower(dm.Backend)
		return tag == bFilter || raw == bFilter || strings.Contains(raw, bFilter)
	}

	var candidates []router.DiscoveredModel
	for _, dm := range disc.Models {
		if matchesBackend(dm) {
			candidates = append(candidates, dm)
		}
	}
	if len(candidates) == 0 {
		return nil
	}

	if len(filters) > 0 {
		var matched []router.DiscoveredModel
		seen := make(map[string]bool)
		for _, f := range filters {
			q := strings.ToLower(strings.TrimSpace(f))
			if q == "" {
				continue
			}
			for _, dm := range candidates {
				if seen[dm.ID] {
					continue
				}
				hay := strings.ToLower(shortDisplayForDiscovered(dm) + " " + dm.Name + " " + dm.ID)
				if strings.Contains(hay, q) {
					matched = append(matched, dm)
					seen[dm.ID] = true
				}
			}
		}
		if limit > 0 && len(matched) > limit {
			matched = matched[:limit]
		}
		return matched
	}

	if benchAll {
		if limit > 0 && len(candidates) > limit {
			return candidates[:limit]
		}
		return candidates
	}

	if strings.TrimSpace(activeModel) != "" {
		for _, dm := range candidates {
			if strings.EqualFold(dm.ID, activeModel) {
				return []router.DiscoveredModel{dm}
			}
		}
	}
	return []router.DiscoveredModel{candidates[0]}
}

// RunModelBenchmark executes a streaming local inference probe against a single discovered model
// and records TTFT, generation tok/s, and total duration.
func RunModelBenchmark(ctx context.Context, dm router.DiscoveredModel, prompt string) BenchResult {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(prompt) == "" {
		prompt = defaultBenchPrompt
	}

	res := BenchResult{
		Model:       dm.ID,
		DisplayName: shortDisplayForDiscovered(dm),
		Backend:     formatBackendTag(dm.Backend),
	}

	start := time.Now()
	rec := &benchStreamRecorder{start: start}

	var text string
	var err error
	if dm.Provider == router.ProviderOpenAI && strings.TrimSpace(dm.BaseURL) != "" {
		client := openai.NewClient(dm.BaseURL, "")
		text, err = client.Generate(ctx, dm.ID, prompt, nil, rec)
	} else {
		client := ollama.NewClient(dm.BaseURL)
		text, err = client.Generate(ctx, dm.ID, prompt, nil, rec)
	}

	total := time.Since(start)
	res.TotalDuration = total
	res.TotalSeconds = total.Seconds()

	if err != nil {
		res.Error = err.Error()
		return res
	}

	if !rec.firstTokenAt.IsZero() {
		res.TTFT = rec.firstTokenAt.Sub(start)
	} else {
		res.TTFT = total
	}
	res.TTFTSeconds = res.TTFT.Seconds()

	output := rec.buf.String()
	if strings.TrimSpace(output) == "" {
		output = text
	}
	tokens := pruner.EstimateTokens(output)
	res.OutputTokens = tokens

	genDur := total - res.TTFT
	if genDur < 50*time.Millisecond {
		genDur = total
	}
	if genDur < 10*time.Millisecond {
		genDur = 10 * time.Millisecond
	}
	if tokens > 0 {
		res.TokPerSec = float64(tokens) / genDur.Seconds()
	}
	return res
}

// RenderBenchTable formats benchmark results into a Minimalist Studio report box.
func RenderBenchTable(results []BenchResult) string {
	titleStyle := lipgloss.NewStyle().Foreground(ui.RoleColor(ui.RoleBrand)).Bold(true)
	accentStyle := lipgloss.NewStyle().Foreground(ui.RoleColor(ui.RolePrimary)).Bold(true)
	mutedStyle := lipgloss.NewStyle().Foreground(ui.RoleColor(ui.RoleTextMuted))
	textStyle := lipgloss.NewStyle().Foreground(ui.RoleColor(ui.RoleText))
	okStyle := lipgloss.NewStyle().Foreground(ui.RoleColor(ui.RoleSuccess)).Bold(true)
	errStyle := lipgloss.NewStyle().Foreground(ui.RoleColor(ui.RoleError)).Bold(true)
	ruleStyle := lipgloss.NewStyle().Foreground(ui.RoleColor(ui.RoleSeparator))

	var sb strings.Builder
	sb.WriteString(accentStyle.Render("◆") + " " + titleStyle.Render("LOCAL MODEL BENCHMARK") + "\n")
	sb.WriteString(ruleStyle.Render(strings.Repeat("─", 87)) + "\n")

	header := fmt.Sprintf("%-28s  %-10s  %7s  %11s  %6s  %7s  %s",
		"MODEL", "BACKEND", "TTFT", "SPEED", "TOKENS", "TOTAL", "STATUS")
	sb.WriteString(mutedStyle.Bold(true).Render(header) + "\n")
	sb.WriteString(ruleStyle.Render(strings.Repeat("─", 87)) + "\n")

	for _, r := range results {
		name := truncateRunes(r.DisplayName, 28)
		if name == "" {
			name = truncateRunes(ui.FormatShortModelName(r.Model), 28)
		}
		backend := truncateRunes(r.Backend, 10)
		if r.Error != "" {
			row := fmt.Sprintf("%-28s  %-10s  %7s  %11s  %6s  %6.1fs  ",
				name, backend, "-", "-", "-", r.TotalDuration.Seconds())
			sb.WriteString(textStyle.Render(row) + errStyle.Render("× "+truncateRunes(r.Error, 24)) + "\n")
			continue
		}
		row := fmt.Sprintf("%-28s  %-10s  %6.2fs  %5.1f tok/s  %6d  %6.2fs  ",
			name, backend, r.TTFT.Seconds(), r.TokPerSec, r.OutputTokens, r.TotalDuration.Seconds())
		sb.WriteString(textStyle.Render(row) + okStyle.Render("● OK") + "\n")
	}

	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(ui.RoleColor(ui.RoleBorder)).
		Padding(1, 2).
		Render(strings.TrimRight(sb.String(), "\n"))
}

var benchCmd = &cobra.Command{
	Use:   "bench [model-filter...]",
	Short: "Benchmark local models (TTFT, tok/s, latency) across Ollama, Magnitude, NVMe, and LM Studio",
	Run: func(cmd *cobra.Command, args []string) {
		ctx := context.Background()
		eps := router.DefaultDiscoveryEndpoints("")
		eps.AutoStart = true
		disc := router.DiscoverLocalModels(ctx, eps)
		if len(disc.Models) == 0 {
			fmt.Println(ui.PrintError(fmt.Errorf("no running local model servers detected (start Ollama or Magnitude)")))
			return
		}

		cfgDisk, _ := config.LoadConfig()
		resolved := router.ResolveConfig(router.ConfigInput{Config: cfgDisk})
		resolved = router.ApplyLocalDiscovery(resolved, disc, false)

		targets := SelectBenchmarkTargets(disc, resolved.DisplayModel(), benchBackend, args, benchAll, benchLimit)
		if len(targets) == 0 {
			fmt.Println(ui.PrintError(fmt.Errorf("no discovered local models matched your filters")))
			return
		}

		results := make([]BenchResult, 0, len(targets))
		for _, dm := range targets {
			if !benchJSON {
				fmt.Printf("%s Benchmarking %s [%s]...\n",
					lipgloss.NewStyle().Foreground(ui.RoleColor(ui.RolePrimary)).Bold(true).Render("◆"),
					shortDisplayForDiscovered(dm),
					formatBackendTag(dm.Backend))
			}
			runCtx, cancel := context.WithTimeout(ctx, benchTimeout)
			res := RunModelBenchmark(runCtx, dm, benchPrompt)
			cancel()
			results = append(results, res)
		}

		if benchJSON {
			data, _ := json.MarshalIndent(results, "", "  ")
			fmt.Println(string(data))
			return
		}
		fmt.Println()
		fmt.Println(RenderBenchTable(results))
	},
}

func init() {
	benchCmd.Flags().StringVar(&benchPrompt, "prompt", defaultBenchPrompt, "Prompt used for benchmark generation")
	benchCmd.Flags().StringVar(&benchBackend, "backend", "", "Filter by backend (ollama, magnitude, nvme, lm-studio)")
	benchCmd.Flags().BoolVar(&benchAll, "all", false, "Benchmark multiple discovered models up to --limit")
	benchCmd.Flags().IntVar(&benchLimit, "limit", 5, "Maximum number of models to benchmark when using --all or filters")
	benchCmd.Flags().DurationVar(&benchTimeout, "timeout", 3*time.Minute, "Per-model benchmark timeout")
	benchCmd.Flags().BoolVar(&benchJSON, "json", false, "Emit machine-readable JSON results")
	rootCmd.AddCommand(benchCmd)
}
