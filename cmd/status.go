package cmd

import (
	"context"
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/CmfH009/microgravity/internal/config"
	"github.com/CmfH009/microgravity/internal/router"
	"github.com/CmfH009/microgravity/internal/subagent"
	"github.com/CmfH009/microgravity/internal/ui"
	"github.com/shirou/gopsutil/v3/mem"
	"github.com/spf13/cobra"
)

var statusCmd = &cobra.Command{
	Use:   "status",
	Short: "Display live local-only agent status, discovered local models, and hardware metrics",
	Run: func(cmd *cobra.Command, args []string) {
		ctx := context.Background()

		v, _ := mem.VirtualMemory()
		totalRAM := float64(v.Total) / (1024 * 1024 * 1024)
		usedRAM := float64(v.Used) / (1024 * 1024 * 1024)
		usedPercent := v.UsedPercent

		disc := router.DiscoverLocalModels(ctx, router.DefaultDiscoveryEndpoints(""))
		cfgDisk, _ := config.LoadConfig()
		resolved := router.ResolveConfig(router.ConfigInput{Config: cfgDisk})
		resolved = router.ApplyLocalDiscovery(resolved, disc, false)

		activeModel := ui.FormatShortModelName(resolved.DisplayModel())
		if activeModel == "" {
			activeModel = "none detected (install a local model in Ollama or Magnitude)"
		}

		m := subagent.GetManager()
		subList := m.List()
		activeSubs := 0
		for _, s := range subList {
			if s.Status == "RUNNING" {
				activeSubs++
			}
		}

		boxStyle := lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(ui.RoleColor(ui.RoleBorder)).
			Padding(1, 3)

		badgeActive := lipgloss.NewStyle().Foreground(ui.RoleColor(ui.RoleSuccess)).Bold(true).Render("● ACTIVE")
		badgeStandby := lipgloss.NewStyle().Foreground(ui.RoleColor(ui.RoleTextMuted)).Render("○ STANDBY")
		titleStyle := lipgloss.NewStyle().Foreground(ui.RoleColor(ui.RoleBrand)).Bold(true)
		accentStyle := lipgloss.NewStyle().Foreground(ui.RoleColor(ui.RolePrimary)).Bold(true)
		ruleStyle := lipgloss.NewStyle().Foreground(ui.RoleColor(ui.RoleSeparator))
		keyStyle := lipgloss.NewStyle().Foreground(ui.RoleColor(ui.RoleTextMuted)).Width(22)
		valStyle := lipgloss.NewStyle().Foreground(ui.RoleColor(ui.RoleText))

		barWidth := 20
		ramPct := int(usedPercent)
		filled := (ramPct * barWidth) / 100
		ramBar := fmt.Sprintf("[%s] %.1f GB / %.1f GB (%.1f%%)",
			strings.Repeat("█", filled)+strings.Repeat("░", barWidth-filled),
			usedRAM, totalRAM, usedPercent)

		formatBackend := func(name, addr string) string {
			if n := disc.BackendCounts[name]; n > 0 {
				return fmt.Sprintf("%s (%s, %d models)", badgeActive, addr, n)
			}
			return badgeStandby
		}

		var sb strings.Builder
		sb.WriteString(accentStyle.Render("◆") + " " + titleStyle.Render("MICROGRAVITY LOCAL-ONLY STATUS") + "\n")
		sb.WriteString(ruleStyle.Render(strings.Repeat("─", 56)) + "\n")

		sb.WriteString(fmt.Sprintf("%s %s\n", keyStyle.Render("Routing Mode"), valStyle.Bold(true).Render(string(resolved.RoutingMode))))
		sb.WriteString(fmt.Sprintf("%s %s\n", keyStyle.Render("Active Local Model"), valStyle.Bold(true).Render(activeModel)))
		sb.WriteString(fmt.Sprintf("%s %s\n", keyStyle.Render("Ollama Daemon"), formatBackend("ollama", "http://127.0.0.1:11434")))
		sb.WriteString(fmt.Sprintf("%s %s\n", keyStyle.Render("Magnitude SSD Engine"), formatBackend("magnitude", "http://127.0.0.1:10100")))
		sb.WriteString(fmt.Sprintf("%s %s\n", keyStyle.Render("llama.cpp NVMe Cache"), formatBackend("llamacpp-nvme", "http://127.0.0.1:11435")))
		sb.WriteString(fmt.Sprintf("%s %s\n", keyStyle.Render("LM Studio Server"), formatBackend("lm-studio", "http://127.0.0.1:1234")))
		sb.WriteString(fmt.Sprintf("%s %s\n", keyStyle.Render("System Memory (RAM)"), valStyle.Render(ramBar)))
		sb.WriteString(fmt.Sprintf("%s %s\n", keyStyle.Render("Active Subagents"), valStyle.Render(fmt.Sprintf("%d running (%d total in history)", activeSubs, len(subList)))))
		sb.WriteString(fmt.Sprintf("%s %s\n", keyStyle.Render("Privacy & Cost"), valStyle.Render("100% Local-Only (0 Cloud Tokens)")))

		fmt.Println(boxStyle.Render(strings.TrimRight(sb.String(), "\n")))
	},
}

func init() {
	rootCmd.AddCommand(statusCmd)
}
