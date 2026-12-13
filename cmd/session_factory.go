package cmd

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/CmfH009/microgravity/internal/cache"
	"github.com/CmfH009/microgravity/internal/config"
	"github.com/CmfH009/microgravity/internal/engine"
	"github.com/CmfH009/microgravity/internal/events"
	"github.com/CmfH009/microgravity/internal/executor"
	"github.com/CmfH009/microgravity/internal/git"
	"github.com/CmfH009/microgravity/internal/hooks"
	"github.com/CmfH009/microgravity/internal/mcp"
	"github.com/CmfH009/microgravity/internal/memory"
	"github.com/CmfH009/microgravity/internal/policy"
	"github.com/CmfH009/microgravity/internal/rag"
	"github.com/CmfH009/microgravity/internal/router"
	"github.com/CmfH009/microgravity/internal/rules"
	"github.com/CmfH009/microgravity/internal/sandbox"
	"github.com/CmfH009/microgravity/internal/scheduler"
	"github.com/CmfH009/microgravity/internal/skills"
	"github.com/CmfH009/microgravity/internal/subagent"
	"github.com/CmfH009/microgravity/internal/tools"
	"github.com/CmfH009/microgravity/internal/web"
)

// SessionOptions encapsulates parameters to construct an engine.Session.
type SessionOptions struct {
	SessionName     string
	router.RoutePolicy
	OpenAIAPIKey    string
	OllamaBaseURL   string
	Mode            string
	Effort          string
	AutoApprove     bool
	DisableSlash    bool
	CavemanLevel    string
	MCPServers      []string
	NotifyChan      chan string
	AddDirs         []string
	Sandbox         bool
	Cwd             string
	MaxParallel     int
	DryRun          bool
	ExplicitModel   bool
	ExplicitBaseURL bool
	SystemPrompt    string
	AllowTools      []string
	DenyTools       []string
	DisableMCP      bool
}

var writeToolNames = []string{
	"write_to_file",
	"write_file",
	"replace_file_content",
	"multi_replace_file_content",
	"run_command",
	"run_terminal_command",
	"git_commit",
	"git_checkout",
	"git_branch",
}

var subagentToolNames = []string{
	"invoke_subagent",
	"define_subagent",
	"manage_subagents",
	"send_message",
}

// ApplyResolvedConfig copies canonical routing fields from resolved into opts.
func (opts *SessionOptions) ApplyResolvedConfig(resolved router.ResolvedConfig) {
	if opts == nil {
		return
	}
	opts.RoutePolicy = resolved.RoutePolicy()
	opts.OpenAIAPIKey = resolved.OpenAIAPIKey
}

// BuildEngineSession instantiates a fully equipped engine.Session with native tools,
// MCP servers, git, sandbox, and skills registered.
func BuildEngineSession(ctx context.Context, opts SessionOptions) (*engine.Session, func(), error) {
	cwd := opts.Cwd
	if cwd == "" {
		cwd, _ = os.Getwd()
	}

	cfgDisk, _ := config.LoadConfig()
	if opts.RoutingMode == "" && (cfgDisk == nil || cfgDisk.RoutingMode == "") && opts.ExplicitProvider == "" && !router.IsCloudModel(opts.ActiveModel) {
		opts.RoutingMode = router.ModeLocalOnly
	}
	resolved := router.ResolveConfig(router.ConfigInput{
		Config:       cfgDisk,
		OpenAIAPIKey: opts.OpenAIAPIKey,
		RoutePolicy:  opts.RoutePolicy,
	})
	if resolved.RoutingMode == router.ModeLocalOnly && !opts.ExplicitBaseURL {
		eps := router.DefaultDiscoveryEndpoints(opts.OllamaBaseURL)
		eps.AutoStart = true
		disc := router.DiscoverLocalModels(ctx, eps)
		resolved = router.ApplyLocalDiscovery(resolved, disc, opts.ExplicitModel)
	}
	opts.ApplyResolvedConfig(resolved)

	mcpClients := make([]*mcp.Client, 0)
	mcpRouter := make(map[string]*mcp.Client)
	mcpNamedClients := make(map[string]*mcp.Client)

	if !opts.DisableMCP {
		registerClient := func(name string, client *mcp.Client) {
			if client == nil {
				return
			}
			if err := client.Start(ctx); err != nil {
				return
			}
			if err := client.Initialize(); err != nil {
				client.Stop()
				return
			}
			tList, _ := client.ListTools()
			for _, t := range tList {
				mcpRouter[t.Name] = client
			}
			mcpClients = append(mcpClients, client)
			if name == "" {
				name = fmt.Sprintf("mcp-%d", len(mcpClients))
			}
			mcpNamedClients[name] = client
		}

		seenDetailed := make(map[string]bool)
		for _, entry := range config.GetMCPServersDetailed() {
			if !entry.Enabled {
				continue
			}
			var client *mcp.Client
			switch {
			case strings.EqualFold(entry.Type, "http") || entry.URL != "":
				client = mcp.NewHTTPClient(entry.URL, entry.Headers)
				seenDetailed[entry.URL] = true
			case entry.Command != "":
				client = mcp.NewClient(entry.Command, entry.Args)
				if len(entry.Env) > 0 {
					client.SetEnv(entry.Env)
				}
				if len(entry.Headers) > 0 {
					client.SetHeaders(entry.Headers)
				}
				seenDetailed[entry.Command] = true
			default:
				continue
			}
			name := entry.Name
			if name == "" {
				name = entry.Command
			}
			if name == "" {
				name = entry.URL
			}
			registerClient(name, client)
		}

		extraServers := append([]string{}, opts.MCPServers...)
		if orbitCmd := config.DetectOrbitMCPServer(); orbitCmd != "" {
			hasOrbit := false
			for _, s := range extraServers {
				if strings.Contains(s, "orbit_mcp_server.py") {
					hasOrbit = true
					break
				}
			}
			for k := range seenDetailed {
				if strings.Contains(k, "orbit_mcp_server.py") {
					hasOrbit = true
					break
				}
			}
			if !hasOrbit {
				extraServers = append(extraServers, orbitCmd)
			}
		}

		for _, serverCmd := range extraServers {
			trimmed := strings.TrimSpace(serverCmd)
			if trimmed == "" {
				continue
			}
			var cmdName string
			var cmdArgs []string
			if strings.HasPrefix(trimmed, "http://") || strings.HasPrefix(trimmed, "https://") {
				cmdName = trimmed
			} else if strings.HasPrefix(trimmed, "python ") {
				cmdName = "python"
				cmdArgs = []string{strings.TrimSpace(strings.TrimPrefix(trimmed, "python "))}
			} else if _, err := os.Stat(trimmed); err == nil {
				cmdName = trimmed
			} else {
				parts := strings.Fields(trimmed)
				if len(parts) == 0 {
					continue
				}
				cmdName = parts[0]
				cmdArgs = parts[1:]
			}
			registerClient(trimmed, mcp.NewClient(cmdName, cmdArgs))
		}
	}

	notifyChan := opts.NotifyChan
	if notifyChan == nil {
		notifyChan = make(chan string, 16)
		go func() {
			for msg := range notifyChan {
				_ = msg
			}
		}()
	}

	sched := scheduler.New()
	eb := events.NewEventBus()
	sched.SetEventBus(eb)

	// Connect git worktree isolation and child session execution to subagent manager
	subMgr := subagent.GetManager()
	subMgr.SetEventBus(eb)
	subMgr.SetWorktreeProvider(
		func(repoDir, name string) (string, error) {
			return git.CreateWorktree(repoDir, name)
		},
		func(repoDir, name string) error {
			return git.RemoveWorktree(repoDir, name)
		},
	)

	subMgr.SetDefaultRunner(func(ctx context.Context, sub *subagent.SubagentInfo, workDir string) (string, error) {
		childModel := sub.Model
		if childModel == "" || childModel == "inherit" {
			childModel = opts.ActiveModel
		}

		childPolicy := opts.RoutePolicy
		childPolicy.ActiveModel = childModel
		childOpts := SessionOptions{
			SessionName:   fmt.Sprintf("subagent-%s", sub.ID),
			RoutePolicy:   childPolicy,
			OpenAIAPIKey:  opts.OpenAIAPIKey,
			OllamaBaseURL: opts.OllamaBaseURL,
			Mode:          "agent",
			AutoApprove:   true,
			DisableSlash:  true,
			AddDirs:       []string{workDir},
			Sandbox:       opts.Sandbox,
			Cwd:           workDir,
		}

		def, hasDef := subMgr.GetDefinition(sub.TypeName)
		if !hasDef && sub.Profile != "" {
			def, hasDef = subMgr.GetDefinition(string(sub.Profile))
		}
		if !hasDef && sub.Role != "" {
			def, hasDef = subMgr.GetDefinition(sub.Role)
		}
		if hasDef {
			if !def.EnableMCPTools {
				childOpts.DisableMCP = true
			}
			if !def.EnableWriteTools {
				childOpts.DenyTools = append(childOpts.DenyTools, writeToolNames...)
			}
			if !def.EnableSubagentTools {
				childOpts.DenyTools = append(childOpts.DenyTools, subagentToolNames...)
			}
			if def.SystemPrompt != "" {
				childOpts.SystemPrompt = def.SystemPrompt
			}
		}

		childSess, cleanup, err := BuildEngineSession(ctx, childOpts)
		if err != nil {
			return "", fmt.Errorf("failed to build child session: %w", err)
		}
		defer cleanup()

		childSess.Config.Cwd = workDir

		// Subagents execute the prompt through the full turn/tool execution loop
		res, err := childSess.RunPrompt(ctx, sub.Prompt, nil, io.Discard)
		if err != nil {
			return "", err
		}
		return res, nil
	})

	roots := append([]string{cwd, os.TempDir()}, opts.AddDirs...)
	pol := policy.New(roots, !opts.Sandbox, opts.Sandbox)

	// Apply fine-grained tool rules from environment and session options.
	denyTools, allowTools, denyPaths := policy.ToolRulesFromEnv()
	if len(opts.DenyTools) > 0 {
		denyTools = append(denyTools, opts.DenyTools...)
	}
	if len(opts.AllowTools) > 0 {
		allowTools = append(allowTools, opts.AllowTools...)
	}
	pol.WithToolRules(denyTools, allowTools, denyPaths)

	home, _ := os.UserHomeDir()
	var ragStore *rag.Store
	if home != "" {
		if rs, ragErr := rag.NewStore(filepath.Join(home, ".microgravity", "rag.db")); ragErr == nil {
			ragStore = rs
		}
	}

	registry := tools.NewRegistry()
	// Attach TTL result cache for tool memoization (MG_CACHE_TTL, MG_CACHE_ENABLED).
	if cache.Enabled() {
		registry.SetCache(cache.NewTTLCache(cache.DefaultTTL()))
	}
	// Attach policy for tool-level enforcement.
	registry.SetPolicy(pol)
	// Attach dry-run mode for previewing tool calls without executing.
	registry.SetDryRun(opts.DryRun)
	tools.RegisterBuiltinsWithPolicy(registry, eb, sched, notifyChan, ragStore, pol)
	tools.RegisterMCPResourceTools(registry, mcpNamedClients)
	git.RegisterGitTools(registry)
	web.RegisterWebTools(registry)
	sandbox.RegisterSandboxTools(registry)

	// Memory store for cross-session semantic memory
	memStore, err := memory.NewMemoryStore(filepath.Join(home, ".microgravity", "memory.db"))
	if err != nil {
		// Non-fatal: memory store is optional
		fmt.Fprintf(os.Stderr, "[memory] warning: failed to open memory store: %v\n", err)
	}

	loadedSkills, _ := skills.LoadAll(config.GetSkillsDir())
	skills.RegisterTools(registry, loadedSkills)

	loadedRules, _ := rules.LoadDefaultRules(cwd)
	if strings.TrimSpace(opts.SystemPrompt) != "" {
		if loadedRules == nil {
			loadedRules = &rules.Rules{}
		}
		if loadedRules.AgentProfile != "" {
			loadedRules.AgentProfile = strings.TrimSpace(opts.SystemPrompt) + "\n\n" + loadedRules.AgentProfile
		} else {
			loadedRules.AgentProfile = strings.TrimSpace(opts.SystemPrompt)
		}
	}

	hookMgr := hooks.NewManager()
	hookMgr.DiscoverWorkspaceHooks(cwd)

	exec := executor.New(registry, mcpRouter)
	exec.SetOnToolEvent(func(res executor.ToolExecutionResult) {
		_ = hookMgr.Execute(ctx, hooks.Payload{
			Event:    hooks.EventPostToolCall,
			ToolName: res.ToolName,
			ToolArgs: res.Arguments,
			Result:   res.Output,
		})
	})
	if opts.MaxParallel > 0 {
		exec.SetMaxParallel(opts.MaxParallel)
	}

	cfg := engine.SessionConfig{
		SessionName:   opts.SessionName,
		RoutePolicy:   opts.RoutePolicy,
		OpenAIAPIKey:  opts.OpenAIAPIKey,
		OllamaBaseURL: opts.OllamaBaseURL,
		Cwd:           cwd,
		Effort:        opts.Effort,
		Mode:          opts.Mode,
		AutoApprove:   opts.AutoApprove,
		DisableSlash:  opts.DisableSlash,
		CavemanLevel:  opts.CavemanLevel,
		Registry:      registry,
		MCPClients:    mcpClients,
		MCPRouter:     mcpRouter,
		EventBus:      eb,
		Scheduler:     sched,
		NotifyChan:    notifyChan,
		LoadedSkills:  loadedSkills,
		LoadedRules:   loadedRules,
		Executor:      exec,
		MemoryStore:   memStore,
	}

	sess, err := engine.NewSession(cfg)
	if err != nil {
		sched.Stop()
		if ragStore != nil {
			_ = ragStore.Close()
		}
		for _, c := range mcpClients {
			c.Stop()
		}
		return nil, nil, err
	}

	cleanup := func() {
		sess.Close()
		sched.Stop()
		if memStore != nil {
			_ = memStore.Close()
		}
		if ragStore != nil {
			_ = ragStore.Close()
		}
		for _, c := range mcpClients {
			c.Stop()
		}
	}

	return sess, cleanup, nil
}
