package cmd

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/CmfH009/microgravity/internal/agents"
	"github.com/CmfH009/microgravity/internal/config"
	"github.com/CmfH009/microgravity/internal/history"
	"github.com/CmfH009/microgravity/internal/router"
	"github.com/CmfH009/microgravity/internal/ui"
	"github.com/spf13/cobra"
)

var (
	rootAddDirs           []string
	rootAgent             string
	rootContinue          bool
	rootConversation      string
	rootDangerouslySkip   bool
	rootDisableSlash      bool
	rootEffort            string
	rootPromptInteractive string
	rootInputFormat       string
	rootOutputFormat      string
	rootJSONSchema        string
	rootLogFile           string
	rootMode              string
	rootModel             string
	rootNewProject        bool
	rootPrint             string
	rootPromptFile        string
	rootPrintTimeout      time.Duration
	rootProject           string
	rootSandbox           bool
	rootDryRun            bool
	rootTheme             string
	rootLocal             bool
	rootRoutingMode       string
	rootBaseURL           string
	rootLocalFastModel    string
	rootLocalHeavyModel   string

	// Injectable dispatch hooks for rootCmd unit tests.
	interactiveTUIRunner = func(cmd *cobra.Command, args []string) { tuiCmd.Run(cmd, args) }
	printModeRunner      = executePrintMode
)

func resolveRoutingMode(cfg *config.Config, localFlag bool, routingModeFlag string) string {
	return string(router.ResolveRoutingMode(cfg, localFlag, routingModeFlag))
}

func resolveOpenAIBaseURL(cfg *config.Config, baseURLFlag string) string {
	return router.ResolveOpenAIBaseURL(cfg, baseURLFlag)
}

func resolveOpenAIAPIKey(cfg *config.Config) string {
	return router.ResolveOpenAIAPIKey(cfg, "")
}

func resolveLocalTierModels(cfg *config.Config, fastFlag, heavyFlag, fallbackLocal string) (string, string) {
	return router.ResolveLocalTierModels(cfg, fastFlag, heavyFlag, fallbackLocal)
}

func shouldSkipCloudAuth(cfg *config.Config, localFlag bool, routingModeFlag, baseURLFlag string) bool {
	return router.ResolveConfig(router.ConfigInput{
		Config:      cfg,
		LocalFlag:   localFlag,
		RoutingMode: routingModeFlag,
		ModelFlag:   rootModel,
		OpenAIBaseURL: baseURLFlag,
	}).SkipCloudAuth()
}

func isCloudModelID(modelID string) bool {
	return router.IsCloudModel(modelID)
}

var rootCmd = &cobra.Command{
	Use:   "microgravity [flags]",
	Short: "Microgravity is a local-only AI studio TUI & CLI that auto-uses your installed local models",
	Long: `Microgravity (mg) is a local-only autonomous AI agent studio TUI and CLI
that automatically discovers and routes across your installed local models via Ollama,
Magnitude, llama.cpp NVMe, or LM Studio.

Running 'mg' launches the interactive Minimalist Studio TUI by default.
Use 'mg chat' for the lightweight prompt fallback, or '-p' / positional args for print mode.`,
	Run: func(cmd *cobra.Command, args []string) {
		if rootLogFile != "" {
			if f, err := os.OpenFile(rootLogFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644); err == nil {
				defer f.Close()
			}
		}

		// Apply theme early so all subsequent UI rendering uses it
		if rootTheme != "" {
			ui.SetTheme(rootTheme)
		} else if savedTheme := config.GetTheme(); savedTheme != "" {
			ui.SetTheme(savedTheme)
		}

		if rootAgent != "" {
			if a, err := agents.GetAgentByName(rootAgent); err == nil {
				ui.PrintStepInfo(fmt.Sprintf("Running with Agent role: %s (%s)", a.Name, a.Role))
			} else {
				fmt.Printf("%s\n", ui.PrintError(fmt.Errorf("Unknown agent %q. Run 'mg agent' to list available agents.", rootAgent)))
				os.Exit(1)
			}
		}

		if rootConversation != "" {
			sessionName = rootConversation
			history.CurrentSession = rootConversation
		} else if rootContinue {
			// Continue latest conversation session
			sessList, _ := history.ListSessions()
			if len(sessList) > 0 {
				sessionName = sessList[0]
				history.CurrentSession = sessList[0]
			}
		}

		if rootNewProject {
			ui.PrintStepSuccess("Initialized new project session context.")
		}

		// Non-interactive print / prompt mode
		targetPrompt := rootPrint
		if targetPrompt == "" && len(args) > 0 {
			targetPrompt = strings.Join(args, " ")
		}
		if strings.TrimSpace(rootPromptFile) != "" {
			fileBytes, readErr := os.ReadFile(strings.TrimSpace(rootPromptFile))
			if readErr != nil {
				fmt.Fprintf(os.Stderr, "%s\n", ui.PrintError(fmt.Errorf("failed to read --prompt-file %q: %w", rootPromptFile, readErr)))
				os.Exit(1)
			}
			filePrompt := strings.TrimSpace(string(fileBytes))
			if targetPrompt != "" && filePrompt != "" {
				targetPrompt = targetPrompt + "\n\n" + filePrompt
			} else if filePrompt != "" {
				targetPrompt = filePrompt
			}
		}

		if targetPrompt != "" || rootInputFormat == "stream-json" {
			printModeRunner(targetPrompt)
			return
		}

		// Interactive Bubble Tea studio TUI session (mg chat remains available as lightweight fallback)
		if rootPromptInteractive != "" {
			initialPrompt = rootPromptInteractive
		}

		cfg, err := config.LoadConfig()
		if !shouldSkipCloudAuth(cfg, rootLocal, rootRoutingMode, rootBaseURL) {
			if err != nil || cfg.Token == nil || cfg.Token.AccessToken == "" || cfg.AutoAPIKey == "" {
				authCmd.Run(cmd, args)
			}
		}

		interactiveTUIRunner(cmd, args)
	},
}

func executePrintMode(prompt string) {
	ctx := context.Background()
	if rootPrintTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, rootPrintTimeout)
		defer cancel()
	}

	cfg, _ := config.LoadConfig()
	resolved := router.ResolveConfig(router.ConfigInput{
		Config:          cfg,
		LocalFlag:       rootLocal,
		RoutingMode:     rootRoutingMode,
		ModelFlag:       rootModel,
		LocalFastModel:  rootLocalFastModel,
		LocalHeavyModel: rootLocalHeavyModel,
		OpenAIBaseURL:   rootBaseURL,
	})

	opts := SessionOptions{
		SessionName:      sessionName,
		ActiveModel:      resolved.ActiveModel,
		LocalModelName:   resolved.LocalModel,
		CloudModelName:   resolved.CloudModel,
		Mode:             rootMode,
		Effort:           rootEffort,
		AutoApprove:      rootDangerouslySkip || true,
		DisableSlash:     rootDisableSlash,
		AddDirs:          rootAddDirs,
		Sandbox:          rootSandbox,
		DryRun:           rootDryRun,
		ExplicitProvider: resolved.ExplicitProvider,
		RoutingMode:      string(resolved.RoutingMode),
		LocalFastModel:   resolved.LocalFastModel,
		LocalHeavyModel:  resolved.LocalHeavyModel,
		OpenAIBaseURL:    resolved.OpenAIBaseURL,
		OpenAIAPIKey:     resolved.OpenAIAPIKey,
		OpenAIModel:      resolved.OpenAIModel,
		ExplicitModel:    strings.TrimSpace(rootModel) != "",
		ExplicitBaseURL:  strings.TrimSpace(rootBaseURL) != "",
	}

	sess, cleanup, err := BuildEngineSession(ctx, opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s\n", ui.PrintError(fmt.Errorf("Engine session initialization failed: %w", err)))
		return
	}
	defer cleanup()

	if rootInputFormat == "stream-json" {
		scanner := bufio.NewScanner(os.Stdin)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}

			var payload struct {
				Prompt string `json:"prompt"`
			}
			if err := json.Unmarshal([]byte(line), &payload); err == nil && payload.Prompt != "" {
				prompt = payload.Prompt
			} else {
				prompt = line
			}

			_ = dispatchPrintTurn(prompt, rootOutputFormat, rootJSONSchema, os.Stdout, func(p string, w interface{ Write([]byte) (int, error) }) (string, error) {
				return sess.RunPrompt(ctx, p, nil, w)
			})
		}
		return
	}

	if err := dispatchPrintTurn(prompt, rootOutputFormat, rootJSONSchema, os.Stdout, func(p string, w interface{ Write([]byte) (int, error) }) (string, error) {
		return sess.RunPrompt(ctx, p, nil, w)
	}); err != nil {
		fmt.Fprintf(os.Stderr, "%s\n", ui.PrintError(err))
	}
}

type trackingPrintWriter struct {
	w               io.Writer
	wrote           int
	endsWithNewline bool
}

func (tw *trackingPrintWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	n, err := tw.w.Write(p)
	tw.wrote += n
	if n > 0 {
		tw.endsWithNewline = p[n-1] == '\n'
	}
	return n, err
}

func dispatchPrintTurn(
	prompt, outputFormat, jsonSchema string,
	out io.Writer,
	runFn func(prompt string, w interface{ Write([]byte) (int, error) }) (string, error),
) error {
	formatLower := strings.ToLower(strings.TrimSpace(outputFormat))
	isNonTextOutput := formatLower == "json" || formatLower == "stream-json" || strings.TrimSpace(jsonSchema) != ""

	var tracker *trackingPrintWriter
	var runWriter io.Writer = io.Discard
	if !isNonTextOutput {
		tracker = &trackingPrintWriter{w: out}
		runWriter = tracker
	}

	res, err := runFn(prompt, runWriter)
	if err != nil {
		return err
	}

	if tracker != nil && tracker.wrote > 0 {
		if !tracker.endsWithNewline {
			_, _ = fmt.Fprintln(out)
		}
		return nil
	}

	emitOutputTo(out, prompt, res, outputFormat, jsonSchema)
	return nil
}

func emitOutput(prompt, response string) {
	emitOutputTo(os.Stdout, prompt, response, rootOutputFormat, rootJSONSchema)
}

func emitOutputTo(out io.Writer, prompt, response, outputFormat, jsonSchema string) {
	if jsonSchema != "" {
		// Enforce / validate JSON schema
		if !strings.HasPrefix(strings.TrimSpace(response), "{") && !strings.HasPrefix(strings.TrimSpace(response), "[") {
			// Wrap structured response
			wrapper := map[string]string{
				"prompt":   prompt,
				"response": response,
			}
			data, _ := json.MarshalIndent(wrapper, "", "  ")
			response = string(data)
		}
	}

	switch strings.ToLower(outputFormat) {
	case "json":
		type jsonResp struct {
			Prompt    string `json:"prompt"`
			Response  string `json:"response"`
			Timestamp string `json:"timestamp"`
		}
		outObj := jsonResp{
			Prompt:    prompt,
			Response:  response,
			Timestamp: time.Now().Format(time.RFC3339),
		}
		data, _ := json.MarshalIndent(outObj, "", "  ")
		_, _ = fmt.Fprintln(out, string(data))
	case "stream-json":
		type ndjsonResp struct {
			Type      string `json:"type"`
			Content   string `json:"content"`
			Timestamp string `json:"timestamp"`
		}
		outObj := ndjsonResp{
			Type:      "response",
			Content:   response,
			Timestamp: time.Now().Format(time.RFC3339),
		}
		data, _ := json.Marshal(outObj)
		_, _ = fmt.Fprintln(out, string(data))
	default:
		_, _ = fmt.Fprintln(out, response)
	}
}

func Execute() {
	if err := rootCmd.Execute(); err != nil {
		os.Exit(1)
	}
}

func init() {
	rootCmd.PersistentFlags().StringSliceVar(&rootAddDirs, "add-dir", []string{}, "Add a directory to the workspace (repeatable)")
	rootCmd.Flags().StringVar(&rootAgent, "agent", "", "Agent for the current CLI session")
	rootCmd.Flags().BoolVarP(&rootContinue, "continue", "c", false, "Continue the most recent conversation")
	rootCmd.Flags().StringVar(&rootConversation, "conversation", "", "Resume a previous conversation by ID")
	rootCmd.Flags().BoolVar(&rootDangerouslySkip, "dangerously-skip-permissions", false, "Auto-approve all tool permission requests without prompting")
	rootCmd.Flags().BoolVar(&rootDisableSlash, "disable-slash-commands", false, "Disable slash command and skill expansion in print mode")
	rootCmd.Flags().StringVar(&rootEffort, "effort", "medium", "Reasoning effort for the current CLI session (low|medium|high)")
	rootCmd.Flags().StringVarP(&rootPromptInteractive, "prompt-interactive", "i", "", "Run an initial prompt interactively and continue the session")
	rootCmd.Flags().StringVar(&rootInputFormat, "input-format", "text", "Input format for print mode (text, stream-json)")
	rootCmd.Flags().StringVar(&rootOutputFormat, "output-format", "text", "Output format for print mode (text, json, stream-json)")
	rootCmd.Flags().StringVar(&rootJSONSchema, "json-schema", "", "Optional JSON schema string or path to a schema file to enforce structured output")
	rootCmd.Flags().StringVar(&rootLogFile, "log-file", "", "Override CLI log file path")
	rootCmd.Flags().StringVar(&rootMode, "mode", "default", "Set the agent execution mode for this session (accept-edits, plan)")
	rootCmd.Flags().StringVar(&rootModel, "model", "", "Model for the current CLI session")
	rootCmd.Flags().BoolVar(&rootNewProject, "new-project", false, "Create a new project for this session")
	rootCmd.Flags().StringVarP(&rootPrint, "print", "p", "", "Run a single prompt non-interactively and print the response")
	rootCmd.Flags().StringVar(&rootPrint, "prompt", "", "Alias for --print")
	rootCmd.Flags().StringVar(&rootPromptFile, "prompt-file", "", "Read prompt text from a UTF-8 file (bypasses Windows command-line length limits)")
	rootCmd.Flags().DurationVar(&rootPrintTimeout, "print-timeout", 5*time.Minute, "Timeout for print mode wait")
	rootCmd.Flags().StringVar(&rootProject, "project", "", "Project ID or project name for the current CLI session")
	rootCmd.PersistentFlags().BoolVar(&rootSandbox, "sandbox", false, "Run in a sandbox with terminal restrictions enabled")
	rootCmd.Flags().BoolVar(&rootDryRun, "dry-run", false, "Preview planned tool calls without executing them")
	rootCmd.Flags().StringVar(&rootTheme, "theme", "", "UI theme: 'dark' (default), 'light', 'auto', 'tokyo-night', 'catppuccin', or 'high-contrast'")
	rootCmd.PersistentFlags().BoolVar(&rootLocal, "local", false, "Run strictly offline/local-only without cloud API calls (shortcut for --routing-mode local-only)")
	rootCmd.PersistentFlags().StringVar(&rootRoutingMode, "routing-mode", "", "Routing policy: hybrid|local-only|cloud-only")
	rootCmd.PersistentFlags().StringVar(&rootBaseURL, "base-url", "", "OpenAI-compatible local endpoint base URL (also reads MG_OPENAI_BASE_URL)")
	rootCmd.PersistentFlags().StringVar(&rootLocalFastModel, "local-fast-model", "", "Local fast-tier model for simple prompts")
	rootCmd.PersistentFlags().StringVar(&rootLocalHeavyModel, "local-heavy-model", "", "Local heavy-tier model for complex prompts")
}
