package cmd

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/CmfH009/microgravity/internal/engine"
	"github.com/CmfH009/microgravity/internal/ui"
)

func selectCopyPayload(raw, arg string) (payload, label string, err error) {
	mode := strings.ToLower(strings.TrimSpace(arg))
	if mode == "" {
		_, answer, _ := ui.SplitThinkingBlocks(raw)
		payload = strings.TrimSpace(answer)
		if payload == "" {
			payload = strings.TrimSpace(raw)
		}
		return payload, "last response", nil
	}

	blocks := ui.ExtractCodeBlocks(raw)
	if len(blocks) == 0 {
		return "", "", fmt.Errorf("no fenced code blocks found in the last assistant response")
	}
	if mode == "code" || mode == "last" {
		chosen := blocks[len(blocks)-1]
		label = "last code block"
		if chosen.Language != "" {
			label = fmt.Sprintf("last %s code block", chosen.Language)
		}
		return chosen.Code, label, nil
	}
	if idx, convErr := strconv.Atoi(mode); convErr == nil && idx >= 1 && idx <= len(blocks) {
		chosen := blocks[idx-1]
		label = fmt.Sprintf("code block #%d", idx)
		if chosen.Language != "" {
			label = fmt.Sprintf("%s code block #%d", chosen.Language, idx)
		}
		return chosen.Code, label, nil
	}
	return "", "", fmt.Errorf("invalid /copy argument %q (use /copy, /copy code, or /copy 1..%d)", arg, len(blocks))
}

func (m *model) copyLastAssistantResponse(arg string) {
	var raw string
	for i := len(m.messages) - 1; i >= 0; i-- {
		if m.messages[i].role == engine.RoleAssistant && strings.TrimSpace(m.messages[i].content) != "" {
			raw = m.messages[i].content
			break
		}
	}
	if raw == "" {
		m.err = fmt.Errorf("no assistant response to copy yet")
		return
	}

	payload, label, err := selectCopyPayload(raw, arg)
	if err != nil {
		m.err = err
		return
	}

	copyFn := m.copyClipboardFn
	if copyFn == nil {
		copyFn = copyToSystemClipboard
	}
	if err := copyFn(payload); err != nil {
		m.err = fmt.Errorf("clipboard copy failed: %w", err)
		return
	}
	m.err = nil
	m.messages = append(m.messages, uiRenderable{
		role:    engine.RoleSystem,
		name:    "Clipboard",
		content: fmt.Sprintf("Copied %s (%d chars) to clipboard.", label, len([]rune(payload))),
		ts:      m.now(),
	})
	m.syncScroll()
}

func renderTranscriptMarkdown(sessionName, modelDisplay, backendTag string, exportedAt time.Time, messages []uiRenderable, includeThinking bool) string {
	var sb strings.Builder
	sb.WriteString("# Microgravity Transcript\n\n")
	sb.WriteString(fmt.Sprintf("- **Session**: %s\n", sessionName))
	sb.WriteString(fmt.Sprintf("- **Model**: %s [%s]\n", modelDisplay, backendTag))
	sb.WriteString(fmt.Sprintf("- **Exported**: %s\n\n---\n\n", exportedAt.Format(time.RFC3339)))

	for _, msg := range messages {
		switch msg.role {
		case engine.RoleUser:
			sb.WriteString("## User\n\n")
			sb.WriteString(strings.TrimSpace(msg.content) + "\n\n")
		case engine.RoleAssistant:
			sb.WriteString("## Assistant\n\n")
			thinking, answer, _ := ui.SplitThinkingBlocks(msg.content)
			if includeThinking && strings.TrimSpace(thinking) != "" {
				sb.WriteString("<details><summary>Reasoning</summary>\n\n")
				sb.WriteString(strings.TrimSpace(thinking) + "\n\n</details>\n\n")
			}
			body := strings.TrimSpace(answer)
			if body == "" && thinking == "" {
				body = strings.TrimSpace(msg.content)
			}
			if body != "" {
				sb.WriteString(body + "\n\n")
			}
		case engine.RoleTool:
			status := "ok"
			if !msg.success {
				status = "error"
			}
			sb.WriteString(fmt.Sprintf("### Tool: %s (%s)\n\n```\n%s\n```\n\n", msg.name, status, strings.TrimSpace(msg.content)))
		}
	}

	return sb.String()
}

func (m *model) exportTranscript(arg string) {
	if len(m.messages) == 0 {
		m.err = fmt.Errorf("nothing to export yet")
		return
	}

	includeThinking := false
	var pathParts []string
	for _, tok := range strings.Fields(arg) {
		if tok == "--thinking" || tok == "--include-thinking" {
			includeThinking = true
			continue
		}
		pathParts = append(pathParts, tok)
	}

	outPath := strings.TrimSpace(strings.Join(pathParts, " "))
	if outPath == "" {
		stamp := m.now().Format("20060102-150405")
		outPath = filepath.Join(m.cwd(), fmt.Sprintf("microgravity-%s-%s.md", sanitizeSessionNameInput(m.activeSessionName()), stamp))
	} else if !filepath.IsAbs(outPath) {
		outPath = filepath.Join(m.cwd(), outPath)
	}

	if dir := filepath.Dir(outPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			m.err = fmt.Errorf("export mkdir failed: %w", err)
			return
		}
	}

	md := renderTranscriptMarkdown(m.activeSessionName(), m.displayModelName(), m.currentBackendTag(), m.now(), m.messages, includeThinking)
	if err := os.WriteFile(outPath, []byte(md), 0644); err != nil {
		m.err = fmt.Errorf("export write failed: %w", err)
		return
	}
	m.err = nil
	m.messages = append(m.messages, uiRenderable{
		role:    engine.RoleSystem,
		name:    "Export",
		content: fmt.Sprintf("Exported transcript (%d messages) to %s", len(m.messages), outPath),
		ts:      m.now(),
	})
	m.syncScroll()
}

func copyToSystemClipboard(text string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		// Use PowerShell with explicit UTF-8 InputEncoding so Unicode/box-drawing
		// characters are never corrupted by legacy ANSI clip.exe codepages.
		psScript := "[Console]::InputEncoding = [System.Text.Encoding]::UTF8; $v = [Console]::In.ReadToEnd(); Set-Clipboard -Value $v"
		cmd = exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", psScript)
	case "darwin":
		cmd = exec.Command("pbcopy")
	default:
		if _, err := exec.LookPath("wl-copy"); err == nil {
			cmd = exec.Command("wl-copy")
		} else if _, err := exec.LookPath("xclip"); err == nil {
			cmd = exec.Command("xclip", "-selection", "clipboard")
		} else if _, err := exec.LookPath("xsel"); err == nil {
			cmd = exec.Command("xsel", "--clipboard", "--input")
		} else {
			return fmt.Errorf("no clipboard utility found (powershell, pbcopy, wl-copy, xclip, or xsel)")
		}
	}
	cmd.Stdin = strings.NewReader(text)
	return cmd.Run()
}
