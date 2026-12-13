package engine

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/CmfH009/microgravity/internal/mcp"
	"github.com/CmfH009/microgravity/internal/pruner"
	"github.com/CmfH009/microgravity/internal/router"
	"github.com/CmfH009/microgravity/internal/tools"
)

// DefaultCoreMemory is the resilient fallback XML block for Letta core memory when
// the Python sidecar is slow, times out, or unavailable under heavy parallel load.
const DefaultCoreMemory = `<core_memory>
  <human>
    Primary developer and workspace operator.
  </human>
  <persona>
    Microgravity autonomous engineering agent equipped with Gemma inference, Letta hierarchical memory, and Browser-Use tools.
  </persona>
  <scratchpad>
    Ready for active tasks.
  </scratchpad>
</core_memory>`

var (
	lettaCompiledCacheMu sync.RWMutex
	lettaCompiledCache   string
)

// ResetLettaMemoryCache clears the cached compiled Letta core memory.
func ResetLettaMemoryCache() {
	lettaCompiledCacheMu.Lock()
	lettaCompiledCache = ""
	lettaCompiledCacheMu.Unlock()
}

// InvalidateLettaCache clears the cached compiled Letta core memory.
func InvalidateLettaCache() {
	ResetLettaMemoryCache()
}

func resolveLettaCoreMemory(configured string) string {
	if configured != "" {
		return configured
	}
	lettaCompiledCacheMu.RLock()
	cached := lettaCompiledCache
	lettaCompiledCacheMu.RUnlock()
	if cached != "" {
		return cached
	}

	lettaCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	coreMem := tools.GetCompiledLettaMemory(lettaCtx)
	cancel()
	if coreMem == "" {
		coreMem = DefaultCoreMemory
	}
	lettaCompiledCacheMu.Lock()
	lettaCompiledCache = coreMem
	lettaCompiledCacheMu.Unlock()
	return coreMem
}

// resolveCoreMemory reads configured core memory under RLock and resolves Letta memory
// without holding s.mu across potential 5s subprocess calls.
func (s *Session) resolveCoreMemory() string {
	s.mu.RLock()
	configuredCoreMem := s.Config.CoreMemory
	s.mu.RUnlock()
	return resolveLettaCoreMemory(configuredCoreMem)
}

func (s *Session) getAvailableToolsLocked() []mcp.Tool {
	var availableTools []mcp.Tool
	if s.Config.Registry != nil {
		availableTools = append(availableTools, s.Config.Registry.GetNativeTools()...)
	}
	for _, client := range s.Config.MCPClients {
		if client != nil {
			if tList, err := client.ListTools(); err == nil {
				availableTools = append(availableTools, tList...)
			}
		}
	}
	return availableTools
}

// GetAvailableTools returns all registered native and MCP tools.
func (s *Session) GetAvailableTools() []mcp.Tool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.getAvailableToolsLocked()
}

// BuildSystemPrompt compiles directives, rules, tools, and skills into the active system instruction.
func (s *Session) BuildSystemPrompt() string {
	coreMem := s.resolveCoreMemory()

	s.mu.RLock()
	defer s.mu.RUnlock()

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Current System Date and Time: %s\n", time.Now().Format("Monday, January 2, 2006 15:04:05 MST")))

	if s.Config.LoadedRules != nil {
		if formatted := s.Config.LoadedRules.FormatForSystemPrompt(); formatted != "" {
			sb.WriteString(formatted + "\n")
		}
	}

	if s.Config.CavemanLevel != "" && s.Config.CavemanLevel != "off" {
		sb.WriteString(fmt.Sprintf("\n[CAVEMAN MODE ACTIVE - Level: %s]: Respond terse like smart caveman. Substance stay. Fluff die. Drop pleasantries, filler, hedging, and articles. Technical code blocks, commands, and diffs 100%% verbatim exact. No artificial caricature grunts. Maximum token density.\n", s.Config.CavemanLevel))
	}

	if s.Config.Mode == "plan" {
		sb.WriteString("\n[PLAN MODE ENFORCED]: You must create a detailed Markdown implementation plan with tasks and checkboxes before modifying code.\n")
	}

	if coreMem != "" {
		sb.WriteString("\n" + strings.TrimSpace(coreMem) + "\n")
	}

	availableTools := s.getAvailableToolsLocked()

	var promptSkills []string
	for i, sk := range s.Config.LoadedSkills {
		if sk.Type != "tool" {
			promptSkills = append(promptSkills, fmt.Sprintf("- %s: %s", sk.Name, sk.Description))
		}
		if i >= 50 {
			promptSkills = append(promptSkills, fmt.Sprintf("... and %d more skills (omitted to save context)", len(s.Config.LoadedSkills)-50))
			break
		}
	}

	if len(availableTools) > 0 || len(promptSkills) > 0 {
		sb.WriteString("System: You are an autonomous AI agent.\n")
		if len(promptSkills) > 0 {
			sb.WriteString("You have access to the following skills and domain knowledge:\n" + strings.Join(promptSkills, "\n") + "\n")
		}
		if len(availableTools) > 0 {
			sb.WriteString("You have access to the following tools:\n")
			for _, t := range availableTools {
				sb.WriteString(fmt.Sprintf("- %s: %s\n", t.Name, t.Description))
			}
			sb.WriteString("To call one or more tools, you MUST output a JSON block formatted like:\n```json\n{\n  \"tool_call\": \"tool_name\",\n  \"arguments\": {\"arg1\": \"value\"}\n}\n```\n")
			sb.WriteString("Or an array for multiple tool calls in a single turn:\n```json\n[\n  {\"tool_call\": \"tool1\", \"arguments\": {}},\n  {\"tool_call\": \"tool2\", \"arguments\": {}}\n]\n```\n")
			sb.WriteString("CRITICAL: If the user asks about current events, dates, time, weather, or web facts, YOU MUST CALL A TOOL. DO NOT GUESS OR GENERATE PLACEHOLDER LINKS.\n")
		}
	}

	return sb.String()
}

// BuildLocalSystemPrompt constructs a compact system prompt tailored for local CPU/RAM
// inference backends (Ollama, Magnitude, llama.cpp NVMe, LM Studio) so prompt prefill
// stays fast and never triggers multi-minute prefill stalls.
func (s *Session) BuildLocalSystemPrompt(selectedTools []mcp.Tool) string {
	coreMem := s.resolveCoreMemory()

	s.mu.RLock()
	defer s.mu.RUnlock()

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Current System Date and Time: %s\n", time.Now().Format("Monday, January 2, 2006 15:04:05 MST")))
	sb.WriteString("System: You are Microgravity, a concise local engineering assistant.\n")

	if s.Config.CavemanLevel != "" && s.Config.CavemanLevel != "off" {
		sb.WriteString(fmt.Sprintf("[CAVEMAN MODE - %s]: Respond terse, high density, exact code.\n", s.Config.CavemanLevel))
	}
	if s.Config.Mode == "plan" {
		sb.WriteString("[PLAN MODE]: Provide a concise step-by-step plan before modifying files.\n")
	}

	if s.Config.LoadedRules != nil {
		if formatted := strings.TrimSpace(s.Config.LoadedRules.FormatForSystemPrompt()); formatted != "" {
			if len(formatted) > 1200 {
				formatted = formatted[:1200] + "\n...[truncated for local context budget]"
			}
			sb.WriteString("\n" + formatted + "\n")
		}
	}

	if trimmedMem := strings.TrimSpace(coreMem); trimmedMem != "" {
		if len(trimmedMem) > 1000 {
			trimmedMem = trimmedMem[:1000] + "\n..."
		}
		sb.WriteString("\n" + trimmedMem + "\n")
	}

	if len(selectedTools) > 0 {
		sb.WriteString("\nAvailable tools:\n")
		for _, t := range selectedTools {
			desc := strings.ReplaceAll(strings.TrimSpace(t.Description), "\n", " ")
			if len(desc) > 100 {
				desc = desc[:97] + "..."
			}
			sb.WriteString(fmt.Sprintf("- %s: %s\n", t.Name, desc))
		}
	}

	return sb.String()
}

var coreLocalToolNames = map[string]int{
	"get_current_time":     100,
	"read_file":            95,
	"view_file":            95,
	"list_dir":             90,
	"write_to_file":        85,
	"replace_file_content": 85,
	"find_by_name":         80,
	"grep_search":          80,
	"run_command":          75,
	"search_web":           65,
	"read_url_content":     60,
}

// ContextBreakdownInfo reports itemized token estimates for the active session context.
type ContextBreakdownInfo struct {
	SystemPrompt int `json:"system_prompt"`
	Rules        int `json:"rules"`
	Skills       int `json:"skills"`
	ToolsAndMCP  int `json:"tools_and_mcp"`
	Memory       int `json:"memory"`
	Conversation int `json:"conversation"`
	Total        int `json:"total"`
	Limit        int `json:"limit"`
}

// ContextBreakdown returns itemized token estimates for the current session state.
func (s *Session) ContextBreakdown() ContextBreakdownInfo {
	if s == nil {
		return ContextBreakdownInfo{}
	}
	coreMem := s.resolveCoreMemory()

	s.mu.RLock()
	defer s.mu.RUnlock()

	var rulesStr string
	if s.Config.LoadedRules != nil {
		rulesStr = s.Config.LoadedRules.FormatForSystemPrompt()
	}

	var skillLines []string
	for i, sk := range s.Config.LoadedSkills {
		if sk.Type != "tool" {
			skillLines = append(skillLines, fmt.Sprintf("- %s: %s", sk.Name, sk.Description))
		}
		if i >= 50 {
			break
		}
	}
	skillsStr := strings.Join(skillLines, "\n")

	availableTools := s.getAvailableToolsLocked()
	var toolLines []string
	for _, t := range availableTools {
		toolLines = append(toolLines, fmt.Sprintf("- %s: %s", t.Name, t.Description))
	}
	toolsStr := strings.Join(toolLines, "\n")

	baseSys := fmt.Sprintf("Current System Date and Time: %s\nSystem: You are an autonomous AI agent.\n", time.Now().Format("Monday, January 2, 2006 15:04:05 MST"))
	if s.Config.CavemanLevel != "" && s.Config.CavemanLevel != "off" {
		baseSys += fmt.Sprintf("[CAVEMAN MODE ACTIVE - Level: %s]\n", s.Config.CavemanLevel)
	}
	if s.Config.Mode == "plan" {
		baseSys += "[PLAN MODE ENFORCED]\n"
	}

	convoStr := s.Conversation.String()

	budgetModel := s.Config.ActiveModel
	if strings.EqualFold(string(s.Config.RoutingMode), string(router.ModeLocalOnly)) && s.Config.LocalModel != "" {
		budgetModel = s.Config.LocalModel
	}

	info := ContextBreakdownInfo{
		SystemPrompt: pruner.EstimateTokens(baseSys),
		Rules:        pruner.EstimateTokens(rulesStr),
		Skills:       pruner.EstimateTokens(skillsStr),
		ToolsAndMCP:  pruner.EstimateTokens(toolsStr),
		Memory:       pruner.EstimateTokens(coreMem),
		Conversation: pruner.EstimateTokens(convoStr),
		Limit:        pruner.MaxTokensForModel(budgetModel),
	}
	info.Total = info.SystemPrompt + info.Rules + info.Skills + info.ToolsAndMCP + info.Memory + info.Conversation
	return info
}

// selectToolsForLocalTurn bounds the tool schema list sent to local OpenAI/Ollama endpoints
// so models running on CPU do not stall prefilling 50+ redundant JSON schemas.
func selectToolsForLocalTurn(userInput string, allTools []mcp.Tool) []mcp.Tool {
	const maxLocalTools = 10
	if len(allTools) <= maxLocalTools {
		return allTools
	}

	lowerInput := strings.ToLower(userInput)
	type scoredTool struct {
		tool  mcp.Tool
		score int
		idx   int
	}
	scored := make([]scoredTool, 0, len(allTools))
	for i, t := range allTools {
		sc := coreLocalToolNames[strings.ToLower(t.Name)]
		lowerName := strings.ToLower(t.Name)
		if strings.Contains(lowerInput, lowerName) {
			sc += 200
		}
		for _, token := range strings.Fields(lowerInput) {
			if len(token) >= 4 && strings.Contains(lowerName, token) {
				sc += 40
			}
		}
		scored = append(scored, scoredTool{tool: t, score: sc, idx: i})
	}

	// Partial selection sort for top maxLocalTools preserving stable order on ties.
	for i := 0; i < maxLocalTools; i++ {
		best := i
		for j := i + 1; j < len(scored); j++ {
			if scored[j].score > scored[best].score || (scored[j].score == scored[best].score && scored[j].idx < scored[best].idx) {
				best = j
			}
		}
		scored[i], scored[best] = scored[best], scored[i]
	}

	out := make([]mcp.Tool, 0, maxLocalTools)
	for i := 0; i < maxLocalTools; i++ {
		out = append(out, scored[i].tool)
	}
	return out
}
