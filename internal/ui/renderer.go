package ui

import (
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/charmbracelet/glamour"
	"github.com/charmbracelet/lipgloss"
	"golang.org/x/term"
)

type ArtifactRenderer struct {
	renderer *glamour.TermRenderer
	isTTY    bool
}

func NewArtifactRenderer() (*ArtifactRenderer, error) {
	return NewArtifactRendererWithWidth(0)
}

// NewArtifactRendererWithWidth creates an ArtifactRenderer configured with an
// explicit word-wrap width (falling back to terminal width or 80 when <= 0).
func NewArtifactRendererWithWidth(width int) (*ArtifactRenderer, error) {
	fd := int(os.Stdout.Fd())
	isTTY := term.IsTerminal(fd)

	if width <= 0 {
		width = 80
		if isTTY {
			w, _, err := term.GetSize(fd)
			if err == nil && w > 0 {
				width = w
			}
		}
	}

	renderer, err := glamour.NewTermRenderer(
		glamour.WithAutoStyle(),
		glamour.WithWordWrap(width),
	)
	if err != nil {
		return nil, err
	}
	return &ArtifactRenderer{
		renderer: renderer,
		isTTY:    isTTY,
	}, nil
}

func (r *ArtifactRenderer) Render(markdown string) (string, error) {
	// First pass: LaTeX conversion
	markdown = RenderLaTeX(markdown)

	// Second pass: Alert Callouts conversion
	markdown = RenderAlerts(markdown)

	if !r.isTTY {
		return markdown + "\n", nil
	}
	return r.renderer.Render(markdown)
}

var alertRegex = regexp.MustCompile(`(?m)^>\s*\[\!(NOTE|TIP|IMPORTANT|WARNING|CAUTION)\]\s*\n((?:^>.*$\n?)*)`)

// RenderAlerts transforms markdown alert blocks into styled visual callouts.
func RenderAlerts(text string) string {
	return alertRegex.ReplaceAllStringFunc(text, func(match string) string {
		submatches := alertRegex.FindStringSubmatch(match)
		if len(submatches) < 3 {
			return match
		}
		alertType := strings.ToUpper(submatches[1])
		rawBody := submatches[2]

		var bodyLines []string
		for _, line := range strings.Split(rawBody, "\n") {
			trimmed := strings.TrimPrefix(strings.TrimSpace(line), ">")
			if trimmed != "" {
				bodyLines = append(bodyLines, strings.TrimSpace(trimmed))
			}
		}
		body := strings.Join(bodyLines, " ")

		var color lipgloss.Color
		var icon string
		switch alertType {
		case "NOTE":
			color = RoleColor(RolePrimary)
			icon = "● NOTE"
		case "TIP":
			color = RoleColor(RoleSuccess)
			icon = "◆ TIP"
		case "IMPORTANT":
			color = RoleColor(RolePrimary)
			icon = "◆ IMPORTANT"
		case "WARNING":
			color = RoleColor(RoleHighlight)
			icon = "▲ WARNING"
		case "CAUTION":
			color = RoleColor(RoleError)
			icon = "× CAUTION"
		default:
			color = RoleColor(RoleSystem)
			icon = alertType
		}

		style := lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(RoleColor(RoleBorder)).
			Padding(0, 1).
			Foreground(RoleColor(RoleText))

		titleStyle := lipgloss.NewStyle().Foreground(color).Bold(true)
		return style.Render(fmt.Sprintf("%s: %s", titleStyle.Render(icon), body)) + "\n"
	})
}
