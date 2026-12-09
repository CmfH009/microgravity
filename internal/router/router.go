package router

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/CmfH009/microgravity/internal/cmdparse"
	"github.com/CmfH009/microgravity/internal/mcp"
	"github.com/shirou/gopsutil/v3/mem"
)

type Complexity string

const (
	ComplexitySimple  Complexity = "simple"
	ComplexityComplex Complexity = "complex"
)

// RoutingMode controls how prompts are distributed across local and cloud providers.
type RoutingMode string

const (
	ModeLocalOnly RoutingMode = "local-only"
	ModeHybrid    RoutingMode = "hybrid"
	ModeCloudOnly RoutingMode = "cloud-only"
)

// Canonical provider identifiers and default model tiers.
const (
	ProviderOllama = "ollama"
	ProviderOpenAI = "openai"
	ProviderCloud  = "cloud"

	DefaultLocalModel = "gemma4:e2b"
	DefaultCloudModel = "gemini-3.6-flash"
)

// LocalTier identifies which local model tier handles a local-routed prompt.
type LocalTier string

const (
	TierLocalFast  LocalTier = "fast"
	TierLocalHeavy LocalTier = "heavy"
)

// GenerateResult holds the accumulated text and parsed tool calls returned by an inference Provider.
type GenerateResult struct {
	Text      string
	ToolCalls []cmdparse.ToolCall
}

// Provider is the port at the inference seam satisfied by ollama.Client,
// openai.Client, cloud.Client, and in-memory test adapters.
type Provider interface {
	GenerateWithTools(ctx context.Context, model, prompt string, images []string, tools []mcp.Tool, out io.Writer) (*GenerateResult, error)
}

// ProviderFunc adapts a function into a Provider.
type ProviderFunc func(ctx context.Context, model, prompt string, images []string, tools []mcp.Tool, out io.Writer) (*GenerateResult, error)

// GenerateWithTools implements Provider.
func (f ProviderFunc) GenerateWithTools(ctx context.Context, model, prompt string, images []string, tools []mcp.Tool, out io.Writer) (*GenerateResult, error) {
	return f(ctx, model, prompt, images, tools, out)
}

// Providers bundles the concrete or fake adapters for each backend.
type Providers struct {
	Ollama Provider
	OpenAI Provider
	Cloud  Provider
}

// RouteDecision describes the resolved provider, tier, model, and classification rationale.
type RouteDecision struct {
	Provider   string
	Tier       LocalTier
	Model      string
	Complexity Complexity
	Reason     string
}

// RoutePolicy captures the routing configuration for a turn.
type RoutePolicy struct {
	RoutingMode      RoutingMode
	ExplicitProvider string
	ActiveModel      string
	LocalModel       string
	LocalFastModel   string
	LocalHeavyModel  string
	CloudModel       string
	OpenAIBaseURL    string
	OpenAIModel      string
}

// DispatchStep represents a single provider+model attempt in an ordered failover plan.
type DispatchStep struct {
	Provider string
	Model    string
}

// RoutePlan contains the primary routing decision, the model to size context token
// budgets against, and the ordered failover steps to execute.
type RoutePlan struct {
	Decision    RouteDecision
	BudgetModel string
	Steps       []DispatchStep
}

// GenerateRequest encapsulates a single turn generation call across the router's failover chain.
type GenerateRequest struct {
	Prompt     string
	Images     []string
	Tools      []mcp.Tool
	Out        io.Writer
	OnFailover func(failed DispatchStep, next DispatchStep, err error)
}

// Router classifies prompts, plans token-budget & failover routes, and dispatches across inference providers.
type Router struct {
	mu             sync.RWMutex
	providers      Providers
	memUsedPercent func() (float64, error)
}

// NewRouter creates a Router with default system memory probing.
func NewRouter() *Router {
	return &Router{
		memUsedPercent: defaultMemUsedPercent,
	}
}

// NewWithProviders creates a Router wired with the given inference Provider adapters.
func NewWithProviders(p Providers) *Router {
	return &Router{
		providers:      p,
		memUsedPercent: defaultMemUsedPercent,
	}
}

// SetProviders updates the Provider adapters used by the Router thread-safely.
func (r *Router) SetProviders(p Providers) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.providers = p
	r.mu.Unlock()
}

// GetProviders returns the currently configured Provider adapters thread-safely.
func (r *Router) GetProviders() Providers {
	if r == nil {
		return Providers{}
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.providers
}

func defaultMemUsedPercent() (float64, error) {
	v, err := mem.VirtualMemory()
	if err != nil {
		return 0, err
	}
	return v.UsedPercent, nil
}

func (r *Router) memUsage() (float64, error) {
	if r != nil && r.memUsedPercent != nil {
		return r.memUsedPercent()
	}
	return defaultMemUsedPercent()
}

func (r *Router) providerFor(name string) Provider {
	provs := r.GetProviders()
	switch name {
	case ProviderOllama:
		return provs.Ollama
	case ProviderOpenAI:
		return provs.OpenAI
	case ProviderCloud:
		return provs.Cloud
	default:
		return nil
	}
}

// Generate executes a RoutePlan across the configured Provider adapters with failover.
// Context cancellation aborts immediately without failing over to fallback providers.
func (r *Router) Generate(ctx context.Context, plan RoutePlan, req GenerateRequest) (*GenerateResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(plan.Steps) == 0 {
		return nil, fmt.Errorf("route plan contains no dispatch steps")
	}

	type stepFailure struct {
		step DispatchStep
		err  error
	}
	var failures []stepFailure

	for i, step := range plan.Steps {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		prov := r.providerFor(step.Provider)
		if prov == nil {
			err := fmt.Errorf("%s client not initialized", step.Provider)
			failures = append(failures, stepFailure{step: step, err: err})
			if i+1 < len(plan.Steps) && req.OnFailover != nil {
				req.OnFailover(step, plan.Steps[i+1], err)
			}
			continue
		}

		res, err := prov.GenerateWithTools(ctx, step.Model, req.Prompt, req.Images, req.Tools, req.Out)
		if err == nil && res == nil {
			err = fmt.Errorf("%s returned nil result", step.Provider)
		}
		if err == nil {
			return &GenerateResult{
				Text:      strings.TrimSpace(res.Text),
				ToolCalls: res.ToolCalls,
			}, nil
		}

		if ctx.Err() != nil {
			return nil, ctx.Err()
		}

		failures = append(failures, stepFailure{step: step, err: err})
		if i+1 < len(plan.Steps) && req.OnFailover != nil {
			req.OnFailover(step, plan.Steps[i+1], err)
		}
	}

	if len(failures) == 1 {
		return nil, failures[0].err
	}
	if len(failures) >= 2 {
		first, second := failures[0], failures[1]
		if first.step.Provider == ProviderCloud && second.step.Provider == ProviderOllama {
			return nil, fmt.Errorf("cloud failed (%w); ollama fallback failed (%w)", first.err, second.err)
		}
		if first.step.Provider == ProviderOllama && second.step.Provider == ProviderCloud {
			return nil, fmt.Errorf("ollama failed (%w); cloud failed (%w)", first.err, second.err)
		}
		return nil, fmt.Errorf("%s failed (%w); %s fallback failed (%w)", first.step.Provider, first.err, second.step.Provider, second.err)
	}
	return nil, fmt.Errorf("all inference providers failed")
}
