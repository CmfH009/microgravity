package engine

import (
	"strings"

	"github.com/CmfH009/microgravity/internal/ollama"
	"github.com/CmfH009/microgravity/internal/openai"
	"github.com/CmfH009/microgravity/internal/router"
)

// SetRoutingMode updates the active routing mode thread-safely.
func (s *Session) SetRoutingMode(mode string) {
	if s == nil {
		return
	}
	norm := string(router.NormalizeRoutingMode(mode))
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Config.RoutingMode = norm
	if norm == string(router.ModeLocalOnly) && s.Config.ExplicitProvider == "cloud" {
		s.Config.ExplicitProvider = ""
	}
}

func (s *Session) resolveSessionRoutingModeLocked() router.RoutingMode {
	if strings.TrimSpace(s.Config.RoutingMode) != "" {
		return router.NormalizeRoutingMode(s.Config.RoutingMode)
	}
	if envMode, ok := router.RoutingModeFromEnv(); ok {
		return envMode
	}
	return router.ModeHybrid
}

// GetRoutingMode returns the effective routing mode thread-safely.
func (s *Session) GetRoutingMode() router.RoutingMode {
	if s == nil {
		return router.ModeHybrid
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.resolveSessionRoutingModeLocked()
}

func (s *Session) routePolicyLocked() router.RoutePolicy {
	mode := s.resolveSessionRoutingModeLocked()
	localModel := s.Config.LocalModelName
	if localModel == "" {
		localModel = router.DefaultLocalModel
	}
	cloudModel := s.Config.CloudModelName
	if cloudModel == "" {
		cloudModel = router.DefaultCloudModel
	}
	activeModel := s.Config.ActiveModel
	if activeModel == "" {
		activeModel = cloudModel
	}
	return router.RoutePolicy{
		RoutingMode:      mode,
		ExplicitProvider: s.Config.ExplicitProvider,
		ActiveModel:      activeModel,
		LocalModel:       localModel,
		LocalFastModel:   s.Config.LocalFastModel,
		LocalHeavyModel:  s.Config.LocalHeavyModel,
		CloudModel:       cloudModel,
		OpenAIBaseURL:    s.Config.OpenAIBaseURL,
		OpenAIModel:      s.Config.OpenAIModel,
	}
}

// RoutePolicy returns a thread-safe snapshot of the session's active routing policy.
func (s *Session) RoutePolicy() router.RoutePolicy {
	if s == nil {
		return router.RoutePolicy{RoutingMode: router.ModeHybrid}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.routePolicyLocked()
}

// IsLocalRoute reports whether the session currently routes primarily to a local inference backend.
func (s *Session) IsLocalRoute() bool {
	if s == nil {
		return false
	}
	p := s.RoutePolicy()
	return router.IsLocalRoute(p.ExplicitProvider, string(p.RoutingMode), p.OpenAIBaseURL, p.ActiveModel, p.LocalModel)
}

// SwitchLocalModel atomically switches the session's active local model, backend endpoint,
// and router provider clients (Ollama vs OpenAI-compatible Magnitude / llama.cpp NVMe / LM Studio).
func (s *Session) SwitchLocalModel(m router.DiscoveredModel) {
	if s == nil || strings.TrimSpace(m.ID) == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if router.NormalizeRoutingMode(s.Config.RoutingMode) == router.ModeCloudOnly {
		s.Config.RoutingMode = string(router.ModeLocalOnly)
	}

	s.Config.ActiveModel = m.ID
	s.Config.LocalModelName = m.ID
	s.Config.LocalFastModel = m.ID
	s.Config.LocalHeavyModel = m.ID

	if m.Provider == router.ProviderOpenAI || (m.Backend != "" && m.Backend != "ollama" && strings.TrimSpace(m.BaseURL) != "") {
		s.Config.ExplicitProvider = router.ProviderOpenAI
		s.Config.OpenAIBaseURL = strings.TrimSpace(m.BaseURL)
		s.Config.OpenAIModel = m.ID
		client := openai.NewClient(s.Config.OpenAIBaseURL, s.Config.OpenAIAPIKey)
		s.OpenAIClient = client
		if s.Router != nil {
			provs := s.Router.GetProviders()
			provs.OpenAI = client
			s.Router.SetProviders(provs)
		}
		return
	}

	s.Config.ExplicitProvider = router.ProviderOllama
	s.Config.OpenAIBaseURL = ""
	s.Config.OpenAIModel = ""
	if base := strings.TrimSpace(m.BaseURL); base != "" && base != s.Config.OllamaBaseURL {
		s.Config.OllamaBaseURL = base
		client := ollama.NewClient(base)
		s.OllamaClient = client
		if s.Router != nil {
			provs := s.Router.GetProviders()
			provs.Ollama = client
			s.Router.SetProviders(provs)
		}
	}
}
