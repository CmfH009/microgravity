package router

import (
	"fmt"
	"strings"
)

var complexKeywords = []string{
	"refactor", "design", "optimize", "architect", "architecture",
	"explain", "debug", "benchmark", "implement", "analyze",
	"search", "web", "today", "date", "time", "weather", "latest", "news", "current", "who", "day", "year",
}

func classifyPromptHeuristics(prompt string) (Complexity, string) {
	clean := strings.ToLower(strings.TrimSpace(prompt))
	if clean == "" {
		return ComplexitySimple, "empty prompt"
	}
	if len(clean) > 150 {
		return ComplexityComplex, "prompt length > 150 chars"
	}
	for _, kw := range complexKeywords {
		if strings.Contains(clean, kw) {
			return ComplexityComplex, fmt.Sprintf("complex intent keyword %q", kw)
		}
	}
	return ComplexitySimple, "simple prompt"
}

// Classify classifies a prompt to decide if it requires a local or cloud model.
func (r *Router) Classify(prompt string) Complexity {
	clean := strings.ToLower(strings.TrimSpace(prompt))
	if clean == "" {
		return ComplexitySimple
	}

	// Check System RAM first. If RAM is over 85%, route to Cloud to avoid crashing local Ollama.
	if usedPct, err := r.memUsage(); err == nil && usedPct > 85.0 {
		fmt.Printf("\n⚠️ High memory usage detected (%.1f%%). Routing to Cloud Model.\n", usedPct)
		return ComplexityComplex
	}

	complexity, _ := classifyPromptHeuristics(clean)
	return complexity
}

// SelectRoute chooses the provider, tier, and concrete model for a prompt under mode.
// When mode is empty, MG_ROUTING_MODE is consulted before defaulting to ModeLocalOnly.
func (r *Router) SelectRoute(prompt string, mode RoutingMode, localFast, localHeavy, cloudModel string) RouteDecision {
	resolvedMode := resolveModeOrEnv(mode)

	effectiveFast := strings.TrimSpace(localFast)
	effectiveHeavy := strings.TrimSpace(localHeavy)
	if effectiveFast == "" {
		effectiveFast = effectiveHeavy
	}
	if effectiveFast == "" {
		effectiveFast = DefaultLocalModel
	}
	if effectiveHeavy == "" {
		effectiveHeavy = effectiveFast
	}

	effectiveCloud := strings.TrimSpace(cloudModel)
	if effectiveCloud == "" {
		effectiveCloud = DefaultCloudModel
	}

	promptComplexity, promptReason := classifyPromptHeuristics(prompt)

	switch resolvedMode {
	case ModeLocalOnly:
		// Under ModeLocalOnly, NEVER route to cloud even for >150 chars, coding keywords, or >85% RAM.
		if promptComplexity == ComplexityComplex {
			return RouteDecision{
				Provider:   ProviderOllama,
				Tier:       TierLocalHeavy,
				Model:      effectiveHeavy,
				Complexity: ComplexityComplex,
				Reason:     "local-only mode: " + promptReason,
			}
		}
		return RouteDecision{
			Provider:   ProviderOllama,
			Tier:       TierLocalFast,
			Model:      effectiveFast,
			Complexity: ComplexitySimple,
			Reason:     "local-only mode: " + promptReason,
		}

	case ModeCloudOnly:
		return RouteDecision{
			Provider:   ProviderCloud,
			Model:      effectiveCloud,
			Complexity: promptComplexity,
			Reason:     "cloud-only mode: " + promptReason,
		}

	default: // ModeHybrid
		if usedPct, err := r.memUsage(); err == nil && usedPct > 85.0 {
			return RouteDecision{
				Provider:   ProviderCloud,
				Model:      effectiveCloud,
				Complexity: ComplexityComplex,
				Reason:     fmt.Sprintf("hybrid mode: high memory usage (%.1f%%)", usedPct),
			}
		}
		if promptComplexity == ComplexityComplex {
			return RouteDecision{
				Provider:   ProviderCloud,
				Model:      effectiveCloud,
				Complexity: ComplexityComplex,
				Reason:     "hybrid mode: " + promptReason,
			}
		}
		return RouteDecision{
			Provider:   ProviderOllama,
			Tier:       TierLocalFast,
			Model:      effectiveFast,
			Complexity: ComplexitySimple,
			Reason:     "hybrid mode: " + promptReason,
		}
	}
}

// SelectRoute chooses the provider, tier, and concrete model for a prompt using a default Router.
func SelectRoute(prompt string, mode RoutingMode, localFast, localHeavy, cloudModel string) RouteDecision {
	return NewRouter().SelectRoute(prompt, mode, localFast, localHeavy, cloudModel)
}

func resolveModeOrEnv(mode RoutingMode) RoutingMode {
	if strings.TrimSpace(string(mode)) == "" {
		if envMode, ok := RoutingModeFromEnv(); ok {
			return envMode
		}
		return ModeLocalOnly
	}
	return NormalizeRoutingMode(string(mode))
}

func selectOpenAIModel(policy RoutePolicy, decision RouteDecision) string {
	if m := strings.TrimSpace(policy.OpenAIModel); m != "" {
		return m
	}
	if decision.Complexity == ComplexityComplex && strings.TrimSpace(policy.LocalHeavyModel) != "" {
		return strings.TrimSpace(policy.LocalHeavyModel)
	}
	if strings.TrimSpace(policy.LocalFastModel) != "" {
		return strings.TrimSpace(policy.LocalFastModel)
	}
	if m := strings.TrimSpace(policy.ActiveModel); m != "" && !IsCloudModel(m) {
		return m
	}
	if decision.Model != "" && !IsCloudModel(decision.Model) {
		return decision.Model
	}
	if strings.TrimSpace(policy.LocalModel) != "" {
		return strings.TrimSpace(policy.LocalModel)
	}
	return DefaultLocalModel
}

// Plan computes the full RoutePlan for a prompt and policy: primary RouteDecision,
// token-budget model, and ordered failover Steps.
func (r *Router) Plan(prompt string, policy RoutePolicy) RoutePlan {
	mode := resolveModeOrEnv(policy.RoutingMode)

	localModel := strings.TrimSpace(policy.LocalModel)
	if localModel == "" {
		if strings.TrimSpace(policy.LocalFastModel) != "" {
			localModel = strings.TrimSpace(policy.LocalFastModel)
		} else {
			localModel = DefaultLocalModel
		}
	}
	effectiveFast := strings.TrimSpace(policy.LocalFastModel)
	if effectiveFast == "" {
		effectiveFast = localModel
	}
	localHeavy := strings.TrimSpace(policy.LocalHeavyModel)

	cloudModel := strings.TrimSpace(policy.CloudModel)
	if cloudModel == "" {
		cloudModel = DefaultCloudModel
	}
	activeModel := strings.TrimSpace(policy.ActiveModel)
	if activeModel == "" {
		if mode == ModeLocalOnly {
			activeModel = localModel
		} else {
			activeModel = cloudModel
		}
	}

	decision := r.SelectRoute(prompt, mode, effectiveFast, localHeavy, activeModel)

	// Local target model for Ollama steps (fast vs heavy based on prompt complexity).
	localTarget := effectiveFast
	if decision.Complexity == ComplexityComplex && localHeavy != "" {
		localTarget = localHeavy
	}
	if localTarget == "" {
		localTarget = localModel
	}

	explicit := strings.ToLower(strings.TrimSpace(policy.ExplicitProvider))
	explicitModeSet := strings.TrimSpace(string(policy.RoutingMode)) != ""

	// 1. OpenAI-compatible local backend never calls Cloud APIs.
	if explicit == ProviderOpenAI || strings.TrimSpace(policy.OpenAIBaseURL) != "" {
		target := selectOpenAIModel(policy, decision)
		decision.Provider = ProviderOpenAI
		decision.Model = target
		return RoutePlan{
			Decision:    decision,
			BudgetModel: target,
			Steps:       []DispatchStep{{Provider: ProviderOpenAI, Model: target}},
		}
	}

	// 2. Strict local-only mode never touches Cloud APIs (unless cloud was explicitly requested without local-only lock).
	if mode == ModeLocalOnly && (explicitModeSet || explicit != ProviderCloud) {
		return RoutePlan{
			Decision:    decision,
			BudgetModel: localTarget,
			Steps:       []DispatchStep{{Provider: ProviderOllama, Model: localTarget}},
		}
	}

	// 3. Explicit provider overrides.
	switch explicit {
	case ProviderOllama:
		target := localModel
		if strings.TrimSpace(policy.LocalFastModel) != "" || strings.TrimSpace(policy.LocalHeavyModel) != "" {
			target = localTarget
		}
		decision.Provider = ProviderOllama
		decision.Model = target
		return RoutePlan{
			Decision:    decision,
			BudgetModel: target,
			Steps:       []DispatchStep{{Provider: ProviderOllama, Model: target}},
		}

	case ProviderCloud:
		steps := []DispatchStep{{Provider: ProviderCloud, Model: activeModel}}
		if mode != ModeCloudOnly {
			steps = append(steps, DispatchStep{Provider: ProviderOllama, Model: localModel})
		}
		decision.Provider = ProviderCloud
		decision.Model = activeModel
		return RoutePlan{
			Decision:    decision,
			BudgetModel: activeModel,
			Steps:       steps,
		}
	}

	// 4. Cloud-only mode never touches local Ollama.
	if mode == ModeCloudOnly {
		return RoutePlan{
			Decision:    decision,
			BudgetModel: activeModel,
			Steps:       []DispatchStep{{Provider: ProviderCloud, Model: activeModel}},
		}
	}

	// 5. Local ActiveModel in hybrid mode routes directly to Ollama without calling Cloud.
	if activeModel != "" && !IsCloudModel(activeModel) {
		decision.Provider = ProviderOllama
		decision.Model = activeModel
		return RoutePlan{
			Decision:    decision,
			BudgetModel: activeModel,
			Steps:       []DispatchStep{{Provider: ProviderOllama, Model: activeModel}},
		}
	}

	// 6. Automatic Hybrid Routing with single-hop failover.
	if decision.Complexity == ComplexitySimple {
		return RoutePlan{
			Decision:    decision,
			BudgetModel: localTarget,
			Steps: []DispatchStep{
				{Provider: ProviderOllama, Model: localTarget},
				{Provider: ProviderCloud, Model: activeModel},
			},
		}
	}

	return RoutePlan{
		Decision:    decision,
		BudgetModel: activeModel,
		Steps: []DispatchStep{
			{Provider: ProviderCloud, Model: activeModel},
			{Provider: ProviderOllama, Model: localTarget},
		},
	}
}
