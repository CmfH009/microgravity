package router

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	DefaultOllamaURL    = "http://127.0.0.1:11434"
	DefaultMagnitudeURL = "http://127.0.0.1:10100/inference/v1"
	DefaultLlamaNVMeURL = "http://127.0.0.1:11435/v1"
	DefaultLMStudioURL  = "http://127.0.0.1:1234/v1"
)

// DiscoveredModel represents a locally installed model discovered from a running local server.
type DiscoveredModel struct {
	ID        string `json:"id"`
	Name      string `json:"name,omitempty"`
	Provider  string `json:"provider"` // "ollama" or "openai"
	Backend   string `json:"backend"`  // "ollama", "magnitude", "llamacpp-nvme", "lm-studio"
	BaseURL   string `json:"base_url"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
}

// LocalDiscovery holds the aggregated local model inventory and auto-selected fast/heavy tiers.
type LocalDiscovery struct {
	Models          []DiscoveredModel
	PreferredClient string // "ollama" or "openai"
	OpenAIBaseURL   string
	FastModel       string
	HeavyModel      string
	BackendCounts   map[string]int
}

// DiscoveryEndpoints configures which local servers DiscoverLocalModels probes.
type DiscoveryEndpoints struct {
	OllamaURL    string
	MagnitudeURL string
	LlamaNVMeURL string
	LMStudioURL  string
	Timeout      time.Duration
	AutoStart    bool
}

// DefaultDiscoveryEndpoints returns standard loopback endpoints with env overrides.
func DefaultDiscoveryEndpoints(ollamaBaseURL string) DiscoveryEndpoints {
	ollamaURL := strings.TrimSpace(ollamaBaseURL)
	if ollamaURL == "" {
		ollamaURL = strings.TrimSpace(os.Getenv("OLLAMA_HOST"))
	}
	if ollamaURL == "" {
		ollamaURL = DefaultOllamaURL
	}
	if !strings.HasPrefix(ollamaURL, "http://") && !strings.HasPrefix(ollamaURL, "https://") {
		ollamaURL = "http://" + ollamaURL
	}
	magURL := strings.TrimSpace(os.Getenv("MG_MAGNITUDE_URL"))
	if magURL == "" {
		magURL = DefaultMagnitudeURL
	}
	nvmeURL := strings.TrimSpace(os.Getenv("MG_LLAMA_NVME_URL"))
	if nvmeURL == "" {
		nvmeURL = DefaultLlamaNVMeURL
	}
	lmsURL := strings.TrimSpace(os.Getenv("MG_LMSTUDIO_URL"))
	if lmsURL == "" {
		lmsURL = DefaultLMStudioURL
	}
	return DiscoveryEndpoints{
		OllamaURL:    strings.TrimRight(ollamaURL, "/"),
		MagnitudeURL: strings.TrimRight(magURL, "/"),
		LlamaNVMeURL: strings.TrimRight(nvmeURL, "/"),
		LMStudioURL:  strings.TrimRight(lmsURL, "/"),
		Timeout:      1500 * time.Millisecond,
	}
}

// DiscoverLocalModels concurrently probes local inference servers (Ollama, Magnitude,
// llama.cpp NVMe, LM Studio) and selects the best fast and heavy models the user actually has.
func DiscoverLocalModels(ctx context.Context, eps DiscoveryEndpoints) LocalDiscovery {
	if ctx == nil {
		ctx = context.Background()
	}
	if eps.AutoStart {
		EnsureMagnitude(ctx, eps.MagnitudeURL)
	}
	timeout := eps.Timeout
	if timeout <= 0 {
		timeout = 1500 * time.Millisecond
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	client := &http.Client{Timeout: timeout}

	type probeResult struct {
		backend string
		models  []DiscoveredModel
	}

	resultsCh := make(chan probeResult, 4)
	var wg sync.WaitGroup

	if eps.OllamaURL != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resultsCh <- probeResult{backend: "ollama", models: probeOllamaTags(probeCtx, client, eps.OllamaURL)}
		}()
	}
	for _, spec := range []struct {
		backend string
		url     string
	}{
		{"magnitude", eps.MagnitudeURL},
		{"llamacpp-nvme", eps.LlamaNVMeURL},
		{"lm-studio", eps.LMStudioURL},
	} {
		if spec.url == "" {
			continue
		}
		wg.Add(1)
		go func(backend, baseURL string) {
			defer wg.Done()
			resultsCh <- probeResult{backend: backend, models: probeOpenAIModels(probeCtx, client, backend, baseURL)}
		}(spec.backend, spec.url)
	}

	go func() {
		wg.Wait()
		close(resultsCh)
	}()

	byBackend := make(map[string][]DiscoveredModel)
	for res := range resultsCh {
		if len(res.models) > 0 {
			byBackend[res.backend] = res.models
		}
	}

	out := LocalDiscovery{
		BackendCounts: make(map[string]int),
	}

	// Deterministic backend priority: Ollama -> Magnitude -> llama.cpp NVMe -> LM Studio.
	order := []string{"ollama", "magnitude", "llamacpp-nvme", "lm-studio"}
	for _, b := range order {
		list := byBackend[b]
		if len(list) == 0 {
			continue
		}
		out.BackendCounts[b] = len(list)
		out.Models = append(out.Models, list...)
	}

	// Pick primary backend from whichever is live in priority order.
	for _, b := range order {
		list := byBackend[b]
		if len(list) == 0 {
			continue
		}
		fast, heavy := pickFastAndHeavyModels(list)
		out.FastModel = fast
		out.HeavyModel = heavy
		if b == "ollama" {
			out.PreferredClient = ProviderOllama
		} else {
			out.PreferredClient = ProviderOpenAI
			out.OpenAIBaseURL = list[0].BaseURL
		}
		break
	}

	return out
}

func probeOllamaTags(ctx context.Context, client *http.Client, baseURL string) []DiscoveredModel {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/api/tags", nil)
	if err != nil {
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	var payload struct {
		Models []struct {
			Name string `json:"name"`
			Size int64  `json:"size"`
		} `json:"models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil
	}
	models := make([]DiscoveredModel, 0, len(payload.Models))
	for _, m := range payload.Models {
		name := strings.TrimSpace(m.Name)
		if name == "" || isEmbeddingOnlyModel(name) {
			continue
		}
		models = append(models, DiscoveredModel{
			ID:        name,
			Name:      name,
			Provider:  ProviderOllama,
			Backend:   "ollama",
			BaseURL:   baseURL,
			SizeBytes: m.Size,
		})
	}
	return models
}

func probeOpenAIModels(ctx context.Context, client *http.Client, backend, baseURL string) []DiscoveredModel {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/models", nil)
	if err != nil {
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	var payload struct {
		Data []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil
	}
	models := make([]DiscoveredModel, 0, len(payload.Data))
	for _, m := range payload.Data {
		id := strings.TrimSpace(m.ID)
		if id == "" || isEmbeddingOnlyModel(id) {
			continue
		}
		display := strings.TrimSpace(m.Name)
		if display == "" {
			display = id
		}
		models = append(models, DiscoveredModel{
			ID:       id,
			Name:     display,
			Provider: ProviderOpenAI,
			Backend:  backend,
			BaseURL:  baseURL,
		})
	}
	return models
}

func isEmbeddingOnlyModel(name string) bool {
	lower := strings.ToLower(name)
	return strings.Contains(lower, "embed") ||
		strings.Contains(lower, "minilm") ||
		strings.Contains(lower, "bge-") ||
		strings.Contains(lower, "rerank")
}

// estimateModelWeightRank orders local models from fastest/smallest (low rank) to heaviest/deepest (high rank).
func estimateModelWeightRank(m DiscoveredModel) int64 {
	if m.SizeBytes > 0 {
		return m.SizeBytes
	}
	lower := strings.ToLower(m.ID + " " + m.Name)
	switch {
	case strings.Contains(lower, "350m") || strings.Contains(lower, "0.5b"):
		return 400_000_000
	case strings.Contains(lower, "0.8b") || strings.Contains(lower, "1b"):
		return 800_000_000
	case strings.Contains(lower, "1.5b") || strings.Contains(lower, "1.7b"):
		return 1_500_000_000
	case strings.Contains(lower, "2b") || strings.Contains(lower, "e2b"):
		return 2_200_000_000
	case strings.Contains(lower, "3b") || strings.Contains(lower, "3.8b"):
		return 3_000_000_000
	case strings.Contains(lower, "4b") || strings.Contains(lower, "e4b"):
		return 4_000_000_000
	case strings.Contains(lower, "7b") || strings.Contains(lower, "8b"):
		return 7_000_000_000
	case strings.Contains(lower, "12b") || strings.Contains(lower, "14b"):
		return 12_000_000_000
	case strings.Contains(lower, "24b") || strings.Contains(lower, "27b") || strings.Contains(lower, "30b") || strings.Contains(lower, "35b"):
		return 30_000_000_000
	default:
		return 3_500_000_000
	}
}

func fastModelScore(m DiscoveredModel) int {
	lower := strings.ToLower(m.ID + " " + m.Name)
	score := 0
	// Prefer fast coding / agentic small models (1.5B - 4B) for the fast interactive slot.
	if strings.Contains(lower, "qwen2.5-coder:3b") || strings.Contains(lower, "gemma4:e2b") || strings.Contains(lower, "lfm3-1.7b") {
		score += 40
	}
	if strings.Contains(lower, "coder") || strings.Contains(lower, "qwen3.5-4b") || strings.Contains(lower, "phi4-mini") {
		score += 20
	}
	if strings.Contains(lower, "350m") || strings.Contains(lower, "0.8b") || strings.Contains(lower, "1.5b") || strings.Contains(lower, "1.7b") || strings.Contains(lower, "3b") || strings.Contains(lower, "e2b") {
		score += 15
	}
	if estimateModelWeightRank(m) > 6_000_000_000 {
		score -= 25
	}
	return score
}

func pickFastAndHeavyModels(models []DiscoveredModel) (string, string) {
	if len(models) == 0 {
		return "", ""
	}
	if len(models) == 1 {
		return models[0].ID, models[0].ID
	}

	sortedByFast := append([]DiscoveredModel(nil), models...)
	sort.SliceStable(sortedByFast, func(i, j int) bool {
		si, sj := fastModelScore(sortedByFast[i]), fastModelScore(sortedByFast[j])
		if si != sj {
			return si > sj
		}
		return estimateModelWeightRank(sortedByFast[i]) < estimateModelWeightRank(sortedByFast[j])
	})

	sortedByHeavy := append([]DiscoveredModel(nil), models...)
	sort.SliceStable(sortedByHeavy, func(i, j int) bool {
		ri, rj := estimateModelWeightRank(sortedByHeavy[i]), estimateModelWeightRank(sortedByHeavy[j])
		if ri != rj {
			return ri > rj
		}
		return sortedByHeavy[i].ID < sortedByHeavy[j].ID
	})

	return sortedByFast[0].ID, sortedByHeavy[0].ID
}

func isStandardLocalOpenAIURL(rawURL string) bool {
	u := strings.ToLower(strings.TrimRight(strings.TrimSpace(rawURL), "/"))
	if u == "" {
		return false
	}
	defaults := []string{
		DefaultMagnitudeURL,
		DefaultLlamaNVMeURL,
		DefaultLMStudioURL,
		strings.TrimSpace(os.Getenv("MG_MAGNITUDE_URL")),
		strings.TrimSpace(os.Getenv("MG_LLAMA_NVME_URL")),
		strings.TrimSpace(os.Getenv("MG_LMSTUDIO_URL")),
	}
	for _, d := range defaults {
		if d != "" && u == strings.ToLower(strings.TrimRight(d, "/")) {
			return true
		}
	}
	return strings.Contains(u, "127.0.0.1:10100/") ||
		strings.Contains(u, "localhost:10100/") ||
		strings.Contains(u, "127.0.0.1:11435/") ||
		strings.Contains(u, "localhost:11435/") ||
		strings.Contains(u, "127.0.0.1:1234/") ||
		strings.Contains(u, "localhost:1234/")
}

// ResolveDiscoveredModel constructs a DiscoveredModel from a model ID, backend/provider
// name, and DiscoveryEndpoints. Returns false for unknown/non-local providers or empty IDs.
func ResolveDiscoveredModel(modelID, provider string, eps DiscoveryEndpoints) (DiscoveredModel, bool) {
	id := strings.TrimSpace(modelID)
	if id == "" {
		return DiscoveredModel{}, false
	}
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "magnitude":
		return DiscoveredModel{ID: id, Name: id, Provider: ProviderOpenAI, Backend: "magnitude", BaseURL: eps.MagnitudeURL}, true
	case "llamacpp-nvme":
		return DiscoveredModel{ID: id, Name: id, Provider: ProviderOpenAI, Backend: "llamacpp-nvme", BaseURL: eps.LlamaNVMeURL}, true
	case "lm-studio":
		return DiscoveredModel{ID: id, Name: id, Provider: ProviderOpenAI, Backend: "lm-studio", BaseURL: eps.LMStudioURL}, true
	case ProviderOllama:
		return DiscoveredModel{ID: id, Name: id, Provider: ProviderOllama, Backend: "ollama", BaseURL: eps.OllamaURL}, true
	default:
		return DiscoveredModel{}, false
	}
}

func findDiscoveredModel(models []DiscoveredModel, candidates ...string) (DiscoveredModel, bool) {
	for _, cand := range candidates {
		c := strings.TrimSpace(cand)
		if c == "" {
			continue
		}
		for _, m := range models {
			if strings.EqualFold(m.ID, c) {
				return m, true
			}
		}
	}
	return DiscoveredModel{}, false
}

// ApplyLocalDiscovery enriches a local-only ResolvedConfig with whatever local models
// the user actually has installed:
//   - If a persisted or requested model matches a discovered model on Ollama, Magnitude,
//     llama.cpp NVMe, or LM Studio, it automatically re-binds Provider + BaseURL cleanly.
//   - If no configured model matches and neither --model nor a custom --base-url was forced,
//     it falls back gracefully to the discovered live fast/heavy models.
func ApplyLocalDiscovery(resolved ResolvedConfig, disc LocalDiscovery, explicitModelFlag bool) ResolvedConfig {
	if resolved.RoutingMode != ModeLocalOnly || len(disc.Models) == 0 {
		return resolved
	}

	curURL := strings.TrimSpace(resolved.OpenAIBaseURL)
	customOpenAIURL := curURL != "" && !isStandardLocalOpenAIURL(curURL)
	if customOpenAIURL {
		return resolved
	}

	// 1. Check whether the currently configured model exists on any running local engine.
	if matched, ok := findDiscoveredModel(disc.Models, resolved.ActiveModel, resolved.LocalModel, resolved.OpenAIModel); ok {
		resolved.ActiveModel = matched.ID
		resolved.LocalModel = matched.ID
		if resolved.LocalFastModel == "" || resolved.LocalFastModel == DefaultLocalModel || strings.EqualFold(resolved.LocalFastModel, matched.ID) {
			resolved.LocalFastModel = matched.ID
		}
		if matched.Provider == ProviderOpenAI && strings.TrimSpace(matched.BaseURL) != "" {
			resolved.ExplicitProvider = ProviderOpenAI
			resolved.OpenAIBaseURL = matched.BaseURL
			resolved.OpenAIModel = matched.ID
		} else {
			resolved.ExplicitProvider = ProviderOllama
			resolved.OpenAIBaseURL = ""
			resolved.OpenAIModel = ""
		}
		if resolved.LocalHeavyModel == "" && disc.HeavyModel != "" {
			resolved.LocalHeavyModel = disc.HeavyModel
		}
		return resolved
	}

	// 2. Model not found in live local inventory: respect explicit --model CLI flag.
	if explicitModelFlag {
		return resolved
	}

	// 3. Heal missing/uninstalled/fresh-install default model to live discovered engines.
	if disc.PreferredClient == ProviderOpenAI && disc.OpenAIBaseURL != "" {
		resolved.ExplicitProvider = ProviderOpenAI
		resolved.OpenAIBaseURL = disc.OpenAIBaseURL
		resolved.OpenAIModel = disc.FastModel
		resolved.ActiveModel = disc.FastModel
		resolved.LocalModel = disc.FastModel
		resolved.LocalFastModel = disc.FastModel
		resolved.LocalHeavyModel = disc.HeavyModel
		return resolved
	}

	if disc.FastModel != "" {
		resolved.ExplicitProvider = ProviderOllama
		resolved.OpenAIBaseURL = ""
		resolved.OpenAIModel = ""
		resolved.LocalModel = disc.FastModel
		resolved.LocalFastModel = disc.FastModel
		resolved.ActiveModel = disc.FastModel
	}
	if disc.HeavyModel != "" {
		resolved.LocalHeavyModel = disc.HeavyModel
	}
	return resolved
}
