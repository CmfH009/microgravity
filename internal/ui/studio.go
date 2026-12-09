package ui

import (
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

var (
	reShardSuffix = regexp.MustCompile(`(?i)[-_]\d{3,5}-of-\d{3,5}$`)
	reLocalHash   = regexp.MustCompile(`(?i):[0-9a-f]{6,}$`)
	reQuantToken  = regexp.MustCompile(`(?i)^(I?Q\d([_-][A-Z0-9]+)*|F16|F32|BF16|FP16|FP8|MXFP4|QAD|AD|GSQ|RCO|GGUF|UD|GGML|K_M|K_S|K_L|K_P|K_XL)$`)
	reParamSize   = regexp.MustCompile(`(?i)^\d+(\.\d+)?[BM]$`)
	reActiveParam = regexp.MustCompile(`(?i)^A\d+(\.\d+)?[BM]$`)
)

// FormatShortModelName transforms verbose model identifiers (such as Magnitude Hugging Face
// GGUF paths, local hash IDs, or filesystem .gguf paths) into a concise human-readable label.
// Already-short model tags like "gemma4:e2b" or "gemini-3.6-flash" are preserved verbatim.
func FormatShortModelName(rawID string) string {
	s := strings.TrimSpace(rawID)
	if s == "" {
		return ""
	}

	lower := strings.ToLower(s)
	isHF := strings.HasPrefix(lower, "hf:") || strings.HasPrefix(lower, "hf://") || strings.HasPrefix(lower, "hf.co/")
	isLocalHash := strings.HasPrefix(lower, "local:")
	isGGUF := strings.HasSuffix(lower, ".gguf")
	hasPathSep := strings.Contains(s, "/") || strings.Contains(s, `\`)

	if !isHF && !isLocalHash && !isGGUF && !hasPathSep {
		return s
	}

	owner := ""
	work := s

	switch {
	case strings.HasPrefix(lower, "hf://"):
		work = work[5:]
	case strings.HasPrefix(lower, "hf.co/"):
		work = work[6:]
	case strings.HasPrefix(lower, "hf:"):
		work = work[3:]
	case isLocalHash:
		work = work[6:]
		work = reLocalHash.ReplaceAllString(work, "")
	}

	// Normalize Windows backslashes so filesystem GGUF paths share the same parser.
	work = strings.ReplaceAll(work, `\`, "/")

	// Extract owner + leaf segment when structured as owner/repo[/file.gguf].
	if strings.Contains(work, "/") {
		parts := strings.Split(strings.Trim(work, "/"), "/")
		if len(parts) >= 2 && (isHF || !strings.Contains(parts[0], ":")) {
			owner = parts[0]
		}
		work = parts[len(parts)-1]
	}

	// Strip optional ":QUANT" suffix from hf.co/owner/repo:Q4_K_M references.
	if idx := strings.LastIndex(work, ":"); idx > 0 {
		suffix := work[idx+1:]
		if reQuantToken.MatchString(suffix) || strings.HasPrefix(strings.ToUpper(suffix), "Q") || strings.HasPrefix(strings.ToUpper(suffix), "IQ") {
			work = work[:idx]
		}
	}

	// Strip .gguf extension and shard suffixes like -00001-of-00002.
	if strings.HasSuffix(strings.ToLower(work), ".gguf") {
		work = work[:len(work)-5]
	}
	work = reShardSuffix.ReplaceAllString(work, "")

	// Tokenize on hyphens, preserving underscores inside quant tokens (like Q4_K_M)
	// so the quant detector cleanly identifies and strips them.
	rawTokens := strings.Split(work, "-")
	tokens := make([]string, 0, len(rawTokens))
	for _, tok := range rawTokens {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		tokens = append(tokens, tok)
	}

	// Trim trailing quantization and packaging suffixes (e.g., Q6_K, AD, QAD, GSQ, RCO, GGUF).
	for len(tokens) > 1 {
		last := tokens[len(tokens)-1]
		if reQuantToken.MatchString(last) {
			tokens = tokens[:len(tokens)-1]
			continue
		}
		break
	}

	// Drop redundant repeated owner tag embedded inside filename (e.g. HauhauCS).
	if owner != "" && len(tokens) > 2 {
		cleaned := make([]string, 0, len(tokens))
		for _, tok := range tokens {
			if strings.EqualFold(tok, owner) {
				continue
			}
			cleaned = append(cleaned, tok)
		}
		if len(cleaned) > 0 {
			tokens = cleaned
		}
	}

	// Rejoin MoE active-parameter pairs (e.g. "35B" + "A3B" -> "35B-A3B", "8B" + "A1B" -> "8B-A1B").
	merged := make([]string, 0, len(tokens))
	for i := 0; i < len(tokens); i++ {
		if i+1 < len(tokens) && reParamSize.MatchString(tokens[i]) && reActiveParam.MatchString(tokens[i+1]) {
			merged = append(merged, tokens[i]+"-"+tokens[i+1])
			i++
			continue
		}
		merged = append(merged, strings.ReplaceAll(tokens[i], "_", " "))
	}

	out := strings.TrimSpace(strings.Join(merged, " "))
	if out == "" {
		base := path.Base(strings.ReplaceAll(s, `\`, "/"))
		return strings.TrimSuffix(base, ".gguf")
	}
	return out
}

type thinkTagPair struct {
	open  string
	close string
}

var supportedThinkTags = []thinkTagPair{
	{open: "<think>", close: "</think>"},
	{open: "<thinking>", close: "</thinking>"},
	{open: "<reasoning>", close: "</reasoning>"},
	{open: "<thought>", close: "</thought>"},
}

// SplitThinkingBlocks extracts <think>...</think> (and <thinking>/<reasoning>/<thought>)
// blocks from a model response. Unclosed trailing blocks during live streaming are returned
// with inProgress == true so the TUI can render live reasoning cleanly without raw tags.
func SplitThinkingBlocks(raw string) (thinking string, answer string, inProgress bool) {
	if raw == "" {
		return "", "", false
	}

	var thinkParts []string
	var answerBuf strings.Builder
	remaining := raw

	for len(remaining) > 0 {
		lowerRem := strings.ToLower(remaining)
		bestIdx := -1
		var bestPair thinkTagPair

		for _, pair := range supportedThinkTags {
			if idx := strings.Index(lowerRem, pair.open); idx >= 0 {
				if bestIdx == -1 || idx < bestIdx {
					bestIdx = idx
					bestPair = pair
				}
			}
		}

		if bestIdx == -1 {
			answerBuf.WriteString(remaining)
			break
		}

		if bestIdx > 0 {
			answerBuf.WriteString(remaining[:bestIdx])
		}

		afterOpen := remaining[bestIdx+len(bestPair.open):]
		lowerAfter := strings.ToLower(afterOpen)
		closeIdx := strings.Index(lowerAfter, bestPair.close)
		if closeIdx == -1 {
			// Unclosed reasoning block (streaming in progress)
			part := strings.TrimSpace(afterOpen)
			if part != "" {
				thinkParts = append(thinkParts, part)
			}
			inProgress = true
			break
		}

		part := strings.TrimSpace(afterOpen[:closeIdx])
		if part != "" {
			thinkParts = append(thinkParts, part)
		}
		remaining = afterOpen[closeIdx+len(bestPair.close):]
	}

	thinking = strings.TrimSpace(strings.Join(thinkParts, "\n\n"))
	answer = strings.TrimSpace(answerBuf.String())
	return thinking, answer, inProgress
}

// RenderThinkingBlock renders extracted reasoning text as a crisp Minimalist Studio
// collapsible gutter section with zero emoji clutter.
func RenderThinkingBlock(thinking string, expanded bool, inProgress bool, width int) string {
	trimmed := strings.TrimSpace(thinking)
	if trimmed == "" {
		return ""
	}
	if width <= 0 {
		width = 80
	}

	lines := strings.Split(trimmed, "\n")
	lineWord := "lines"
	if len(lines) == 1 {
		lineWord = "line"
	}

	gutter := lipgloss.NewStyle().Foreground(RoleColor(RoleBorder)).Render("│ ")
	mutedStyle := lipgloss.NewStyle().Foreground(RoleColor(RoleTextMuted))
	labelStyle := lipgloss.NewStyle().Foreground(RoleColor(RoleSystem)).Italic(true)

	label := "Reasoning"
	if inProgress {
		label = "Thinking"
	}

	if !expanded {
		summary := fmt.Sprintf("▸ %s (%d %s · Ctrl+T to expand)", label, len(lines), lineWord)
		return gutter + mutedStyle.Render(summary)
	}

	wrapW := width - 4
	if wrapW < 24 {
		wrapW = 24
	}

	var sb strings.Builder
	header := fmt.Sprintf("▾ %s (%d %s · Ctrl+T to collapse)", label, len(lines), lineWord)
	sb.WriteString(gutter + mutedStyle.Bold(true).Render(header) + "\n")

	for _, rawLine := range lines {
		wrapped := wrapStudioRunes(rawLine, wrapW)
		for _, wl := range strings.Split(wrapped, "\n") {
			sb.WriteString(gutter + labelStyle.Render(wl) + "\n")
		}
	}
	return strings.TrimRight(sb.String(), "\n")
}

func wrapStudioRunes(s string, width int) string {
	if width <= 0 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= width {
		return s
	}
	var out []string
	for len(runes) > width {
		out = append(out, string(runes[:width]))
		runes = runes[width:]
	}
	if len(runes) > 0 {
		out = append(out, string(runes))
	}
	return strings.Join(out, "\n")
}

// CodeBlock represents a fenced Markdown code block extracted from an assistant response.
type CodeBlock struct {
	Language string
	Code     string
}

// ExtractCodeBlocks extracts fenced triple-backtick code blocks from raw assistant output,
// stripping <think>/<reasoning> blocks first so internal scratchpads never leak into copies.
func ExtractCodeBlocks(raw string) []CodeBlock {
	_, answer, _ := SplitThinkingBlocks(raw)
	src := answer
	if strings.TrimSpace(src) == "" {
		src = raw
	}
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")

	var blocks []CodeBlock
	inFence := false
	lang := ""
	var buf []string

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !inFence {
			if strings.HasPrefix(trimmed, "```") {
				inFence = true
				lang = strings.TrimSpace(strings.TrimPrefix(trimmed, "```"))
				buf = buf[:0]
			}
			continue
		}
		if strings.HasPrefix(trimmed, "```") {
			blocks = append(blocks, CodeBlock{
				Language: lang,
				Code:     strings.Join(buf, "\n"),
			})
			inFence = false
			lang = ""
			buf = buf[:0]
			continue
		}
		buf = append(buf, line)
	}
	return blocks
}
