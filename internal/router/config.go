package router

import (
	"os"
	"strings"

	"github.com/CmfH009/microgravity/internal/config"
)

// ConfigInput supplies CLI flags, environment, and persisted config for unified routing resolution.
type ConfigInput struct {
	Config           *config.Config
	LocalFlag        bool
	RoutingMode      string
	ModelFlag        string
	ActiveModel      string
	LocalModel       string
	CloudModel       string
	LocalFastModel   string
	LocalHeavyModel  string
	OpenAIBaseURL    string
	OpenAIAPIKey     string
	OpenAIModel      string
	ExplicitProvider string
}

// ResolvedConfig is the canonical, conflict-free routing configuration produced by ResolveConfig.
type ResolvedConfig struct {
	RoutingMode      RoutingMode
	ExplicitProvider string
	ActiveModel      string
	LocalModel       string
	LocalFastModel   string
	LocalHeavyModel  string
	CloudModel       string
	OpenAIBaseURL    string
	OpenAIAPIKey     string
	OpenAIModel      string
}

// SkipCloudAuth reports whether cloud authentication can be skipped under this configuration.
func (c ResolvedConfig) SkipCloudAuth() bool {
	if c.RoutingMode == ModeLocalOnly {
		return true
	}
	if strings.TrimSpace(c.OpenAIBaseURL) != "" {
		return true
	}
	if c.ExplicitProvider == ProviderOllama || c.ExplicitProvider == ProviderOpenAI {
		return true
	}
	if c.ActiveModel != "" && !IsCloudModel(c.ActiveModel) {
		return true
	}
	return false
}

// DisplayModel returns the primary human-facing model label for status banners.
func (c ResolvedConfig) DisplayModel() string {
	if strings.TrimSpace(c.OpenAIBaseURL) != "" && strings.TrimSpace(c.OpenAIModel) != "" {
		return c.OpenAIModel
	}
	if c.ExplicitProvider == ProviderOllama && strings.TrimSpace(c.LocalModel) != "" {
		return c.LocalModel
	}
	if c.RoutingMode == ModeLocalOnly {
		if strings.TrimSpace(c.LocalFastModel) != "" {
			return c.LocalFastModel
		}
		if strings.TrimSpace(c.LocalModel) != "" {
			return c.LocalModel
		}
	}
	if strings.TrimSpace(c.CloudModel) != "" {
		return c.CloudModel
	}
	return DefaultCloudModel
}

// RoutePolicy converts the resolved configuration into a per-turn RoutePolicy.
func (c ResolvedConfig) RoutePolicy() RoutePolicy {
	return RoutePolicy{
		RoutingMode:      c.RoutingMode,
		ExplicitProvider: c.ExplicitProvider,
		ActiveModel:      c.ActiveModel,
		LocalModel:       c.LocalModel,
		LocalFastModel:   c.LocalFastModel,
		LocalHeavyModel:  c.LocalHeavyModel,
		CloudModel:       c.CloudModel,
		OpenAIBaseURL:    c.OpenAIBaseURL,
		OpenAIModel:      c.OpenAIModel,
	}
}

// IsLocalRoute reports whether the resolved configuration routes primarily to a local backend.
func (c ResolvedConfig) IsLocalRoute() bool {
	return IsLocalRoute(c.ExplicitProvider, string(c.RoutingMode), c.OpenAIBaseURL, c.ActiveModel, c.LocalModel)
}

// IsCloudModel reports whether modelID identifies a cloud Gemini or cloud Gemma-2 model.
func IsCloudModel(modelID string) bool {
	lower := strings.ToLower(strings.TrimSpace(modelID))
	return strings.HasPrefix(lower, "gemini-") ||
		strings.HasPrefix(lower, "gemma-2-") ||
		lower == "flash" ||
		lower == "pro"
}

// IsLocalRoute reports whether the given provider/mode/model combination targets a local backend.
func IsLocalRoute(explicitProvider, routingMode, openAIBaseURL, activeModel, localModel string) bool {
	if strings.TrimSpace(openAIBaseURL) != "" {
		return true
	}
	if strings.TrimSpace(routingMode) != "" {
		switch NormalizeRoutingMode(routingMode) {
		case ModeLocalOnly:
			return true
		case ModeCloudOnly:
			return false
		}
	}
	switch strings.ToLower(strings.TrimSpace(explicitProvider)) {
	case ProviderOllama, ProviderOpenAI:
		return true
	case ProviderCloud:
		return false
	}
	active := strings.TrimSpace(activeModel)
	local := strings.TrimSpace(localModel)
	if active != "" && local != "" && strings.EqualFold(active, local) {
		return true
	}
	if active != "" {
		return !IsCloudModel(active)
	}
	return false
}

// NormalizeRoutingMode canonicalizes a raw routing mode string into a valid RoutingMode,
// defaulting to ModeLocalOnly for empty or unrecognized inputs so Microgravity stays local-first.
func NormalizeRoutingMode(raw string) RoutingMode {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "local-only", "local", "offline", "":
		return ModeLocalOnly
	case "cloud-only", "cloud":
		return ModeCloudOnly
	case "hybrid", "auto":
		return ModeHybrid
	default:
		return ModeLocalOnly
	}
}

// RoutingModeFromEnv reads MG_ROUTING_MODE from the environment if set.
func RoutingModeFromEnv() (RoutingMode, bool) {
	raw := strings.TrimSpace(os.Getenv("MG_ROUTING_MODE"))
	if raw == "" {
		return "", false
	}
	return NormalizeRoutingMode(raw), true
}

// ResolveRoutingMode resolves the effective RoutingMode from CLI flags, MG_ROUTING_MODE, and persisted config.
func ResolveRoutingMode(cfg *config.Config, localFlag bool, routingModeFlag string) RoutingMode {
	if localFlag {
		return ModeLocalOnly
	}
	if strings.TrimSpace(routingModeFlag) != "" {
		return NormalizeRoutingMode(routingModeFlag)
	}
	if envMode, ok := RoutingModeFromEnv(); ok {
		return envMode
	}
	if cfg != nil && strings.TrimSpace(cfg.RoutingMode) != "" {
		return NormalizeRoutingMode(cfg.RoutingMode)
	}
	return ModeLocalOnly
}

// ResolveOpenAIBaseURL resolves the OpenAI-compatible endpoint URL from flag, MG_OPENAI_BASE_URL, or config.
func ResolveOpenAIBaseURL(cfg *config.Config, baseURLFlag string) string {
	if strings.TrimSpace(baseURLFlag) != "" {
		return strings.TrimSpace(baseURLFlag)
	}
	if envURL := strings.TrimSpace(os.Getenv("MG_OPENAI_BASE_URL")); envURL != "" {
		return envURL
	}
	if cfg != nil && strings.TrimSpace(cfg.OpenAIBaseURL) != "" {
		return strings.TrimSpace(cfg.OpenAIBaseURL)
	}
	return ""
}

// ResolveOpenAIAPIKey resolves the OpenAI-compatible API key from explicit value, MG_OPENAI_API_KEY, or config.
func ResolveOpenAIAPIKey(cfg *config.Config, explicitKey string) string {
	if strings.TrimSpace(explicitKey) != "" {
		return strings.TrimSpace(explicitKey)
	}
	if envKey := strings.TrimSpace(os.Getenv("MG_OPENAI_API_KEY")); envKey != "" {
		return envKey
	}
	if cfg != nil && strings.TrimSpace(cfg.OpenAIAPIKey) != "" {
		return strings.TrimSpace(cfg.OpenAIAPIKey)
	}
	return ""
}

// ResolveLocalTierModels resolves the local fast and heavy tier models from flags, env, config, and fallback.
func ResolveLocalTierModels(cfg *config.Config, fastFlag, heavyFlag, fallbackLocal string) (string, string) {
	fast := strings.TrimSpace(fastFlag)
	if fast == "" {
		fast = strings.TrimSpace(os.Getenv("MG_LOCAL_FAST_MODEL"))
	}
	if fast == "" && cfg != nil {
		fast = strings.TrimSpace(cfg.LocalFastModel)
	}
	if fast == "" {
		fast = strings.TrimSpace(fallbackLocal)
	}

	heavy := strings.TrimSpace(heavyFlag)
	if heavy == "" {
		heavy = strings.TrimSpace(os.Getenv("MG_LOCAL_HEAVY_MODEL"))
	}
	if heavy == "" && cfg != nil {
		heavy = strings.TrimSpace(cfg.LocalHeavyModel)
	}
	return fast, heavy
}

// ResolveConfig consolidates CLI flags, environment variables, and persisted config into a single ResolvedConfig.
func ResolveConfig(in ConfigInput) ResolvedConfig {
	routingMode := ResolveRoutingMode(in.Config, in.LocalFlag, in.RoutingMode)
	openAIBaseURL := ResolveOpenAIBaseURL(in.Config, in.OpenAIBaseURL)
	openAIAPIKey := ResolveOpenAIAPIKey(in.Config, in.OpenAIAPIKey)

	modelFlag := strings.TrimSpace(in.ModelFlag)
	localModel := strings.TrimSpace(in.LocalModel)
	cloudModel := strings.TrimSpace(in.CloudModel)

	// Guard against callers accidentally passing a local model ID in CloudModel.
	if cloudModel != "" && !IsCloudModel(cloudModel) {
		if localModel == "" || localModel == DefaultLocalModel {
			localModel = cloudModel
		}
		cloudModel = DefaultCloudModel
	}
	if cloudModel == "" {
		cloudModel = DefaultCloudModel
	}

	activeModel := strings.TrimSpace(in.ActiveModel)
	if modelFlag != "" {
		activeModel = modelFlag
	} else if activeModel == "" && in.Config != nil && strings.TrimSpace(in.Config.ActiveModel) != "" {
		activeModel = strings.TrimSpace(in.Config.ActiveModel)
	}

	if activeModel != "" {
		if IsCloudModel(activeModel) {
			cloudModel = activeModel
		} else {
			localModel = activeModel
		}
	}

	localFast, localHeavy := ResolveLocalTierModels(in.Config, in.LocalFastModel, in.LocalHeavyModel, localModel)
	if localFast != "" && (localModel == "" || localModel == DefaultLocalModel) {
		localModel = localFast
	}
	if localModel == "" {
		localModel = DefaultLocalModel
	}
	if localFast == "" {
		localFast = localModel
	}
	if activeModel == "" {
		if routingMode == ModeLocalOnly {
			activeModel = localModel
		} else {
			activeModel = cloudModel
		}
	}

	openAIModel := strings.TrimSpace(in.OpenAIModel)
	if openAIModel == "" && in.Config != nil {
		openAIModel = strings.TrimSpace(in.Config.OpenAIModel)
	}
	if openAIBaseURL != "" && modelFlag != "" {
		openAIModel = modelFlag
	}

	explicit := strings.ToLower(strings.TrimSpace(in.ExplicitProvider))
	if openAIBaseURL != "" {
		explicit = ProviderOpenAI
	} else if routingMode == ModeLocalOnly {
		if explicit == ProviderCloud {
			explicit = ""
		}
	} else if explicit == "" {
		if modelFlag != "" {
			if IsCloudModel(modelFlag) {
				explicit = ProviderCloud
			} else {
				explicit = ProviderOllama
			}
		} else if activeModel != "" && !IsCloudModel(activeModel) {
			explicit = ProviderOllama
		}
	}

	return ResolvedConfig{
		RoutingMode:      routingMode,
		ExplicitProvider: explicit,
		ActiveModel:      activeModel,
		LocalModel:       localModel,
		LocalFastModel:   localFast,
		LocalHeavyModel:  localHeavy,
		CloudModel:       cloudModel,
		OpenAIBaseURL:    openAIBaseURL,
		OpenAIAPIKey:     openAIAPIKey,
		OpenAIModel:      openAIModel,
	}
}
