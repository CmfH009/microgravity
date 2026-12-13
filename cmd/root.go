package cmd

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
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
	activeAgentDef       *agents.AgentDefinition
)

func effectiveRoutingMode(cfg *config.Config, localFlag bool, routingModeFlag, modelFlag, baseURLFlag string) string {
	if strings.TrimSpace(routingModeFlag) != "" || localFlag || strings.TrimSpace(baseURLFlag) != "" {
		return routingModeFlag
	}
	if cfg != nil && strings.TrimSpace(cfg.RoutingMode) != "" {
		return cfg.RoutingMode
	}
	if strings.TrimSpace(modelFlag) != "" && router.IsCloudModel(modelFlag) {
		return ""
	}
	return string(router.ModeLocalOnly)
}

func shouldSkipCloudAuth(cfg *config.Config, localFlag bool, routingModeFlag, baseURLFlag string) bool {
	effMode := effectiveRoutingMode(cfg, localFlag, routingModeFlag, rootModel, baseURLFlag)
	return router.ResolveConfig(router.ConfigInput{
		RoutePolicy: router.RoutePolicy{
			RoutingMode:   router.RoutingMode(effMode),
			OpenAIBaseURL: baseURLFlag,
		},
		Config:        cfg,
		LocalFlag:     localFlag,
		ModelFlag:     rootModel,
	}).SkipCloudAuth()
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
			f, err := os.OpenFile(rootLogFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
			if err != nil {
				fmt.Fprintf(os.Stderr, "%s\n", ui.PrintError(fmt.Errorf("failed to open --log-file %q: %w", rootLogFile, err)))
				os.Exit(1)
			}
			defer f.Close()
			log.SetOutput(f)
			log.SetFlags(log.LstdFlags | log.Lshortfile)
		}

		// Apply theme early so all subsequent UI rendering uses it
		if rootTheme != "" {
			ui.SetTheme(rootTheme)
		} else if savedTheme := config.GetTheme(); savedTheme != "" {
			ui.SetTheme(savedTheme)
		}

		activeAgentDef = nil
		if rootAgent != "" {
			if a, err := agents.GetAgentByName(rootAgent); err == nil {
				activeAgentDef = a
				ui.PrintStepInfo(fmt.Sprintf("Running with Agent role: %s (%s)", a.Name, a.Role))
			} else {
				fmt.Printf("%s\n", ui.PrintError(fmt.Errorf("Unknown agent %q. Run 'mg agent' to list available agents.", rootAgent)))
				os.Exit(1)
			}
		}

		if rootNewProject {
			projSlug := sanitizeProjectID(rootProject)
			if projSlug != "" {
				sessionName = fmt.Sprintf("project-%s-%d", projSlug, time.Now().Unix())
			} else {
				sessionName = fmt.Sprintf("project-%d", time.Now().Unix())
			}
			history.CurrentSession = sessionName
			ui.PrintStepSuccess(fmt.Sprintf("Initialized new project session context (%s).", sessionName))
		} else if rootConversation != "" {
			sessionName = rootConversation
			history.CurrentSession = rootConversation
		} else if rootProject != "" {
			sessionName = fmt.Sprintf("project-%s", sanitizeProjectID(rootProject))
			history.CurrentSession = sessionName
		} else if rootContinue {
			// Continue latest conversation session
			sessList, _ := history.ListSessions()
			if len(sessList) > 0 {
				sessionName = sessList[0]
				history.CurrentSession = sessList[0]
			}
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
	effMode := effectiveRoutingMode(cfg, rootLocal, rootRoutingMode, rootModel, rootBaseURL)
	resolved := router.ResolveConfig(router.ConfigInput{
		RoutePolicy: router.RoutePolicy{
			RoutingMode:     router.RoutingMode(effMode),
			LocalFastModel:  rootLocalFastModel,
			LocalHeavyModel: rootLocalHeavyModel,
			OpenAIBaseURL:   rootBaseURL,
		},
		Config:          cfg,
		LocalFlag:       rootLocal,
		ModelFlag:       rootModel,
	})

	opts := SessionOptions{
		SessionName:     sessionName,
		Mode:            rootMode,
		Effort:          rootEffort,
		AutoApprove:     rootDangerouslySkip || true,
		DisableSlash:    rootDisableSlash,
		AddDirs:         rootAddDirs,
		Sandbox:         rootSandbox,
		DryRun:          rootDryRun,
		ExplicitModel:   strings.TrimSpace(rootModel) != "",
		ExplicitBaseURL: strings.TrimSpace(rootBaseURL) != "",
	}
	opts.ApplyResolvedConfig(resolved)

	if activeAgentDef != nil {
		opts.SystemPrompt = activeAgentDef.SystemPrompt
		if len(activeAgentDef.Tools) > 0 {
			opts.AllowTools = append(opts.AllowTools, activeAgentDef.Tools...)
		}
		if activeAgentDef.ReadOnly {
			opts.DenyTools = append(opts.DenyTools, writeToolNames...)
		}
		if rootModel == "" && activeAgentDef.Model != "" && activeAgentDef.Model != "inherit" &&
			resolved.RoutingMode != router.ModeLocalOnly {
			opts.ActiveModel = activeAgentDef.Model
		}
	}

	if strings.TrimSpace(rootJSONSchema) != "" {
		_, rawSchema, err := loadAndValidateJSONSchema(rootJSONSchema)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s\n", ui.PrintError(fmt.Errorf("invalid --json-schema: %w", err)))
			return
		}
		schemaDirective := "You MUST respond ONLY with valid JSON conforming to this JSON Schema:\n" + rawSchema
		if opts.SystemPrompt != "" {
			opts.SystemPrompt = opts.SystemPrompt + "\n\n" + schemaDirective
		} else {
			opts.SystemPrompt = schemaDirective
		}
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

	if strings.TrimSpace(jsonSchema) != "" {
		schemaObj, _, err := loadAndValidateJSONSchema(jsonSchema)
		if err != nil {
			return fmt.Errorf("invalid --json-schema: %w", err)
		}
		cleaned, err := validateJSONAgainstSchema(res, schemaObj)
		if err != nil {
			return fmt.Errorf("response failed --json-schema validation: %w", err)
		}
		res = cleaned
	}

	emitOutputTo(out, prompt, res, outputFormat, jsonSchema)
	return nil
}

func sanitizeProjectID(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range p {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

func loadAndValidateJSONSchema(schemaOrPath string) (map[string]interface{}, string, error) {
	raw := strings.TrimSpace(schemaOrPath)
	if raw == "" {
		return nil, "", fmt.Errorf("schema is empty")
	}
	if !strings.HasPrefix(raw, "{") {
		if info, err := os.Stat(raw); err == nil && !info.IsDir() {
			data, readErr := os.ReadFile(raw)
			if readErr != nil {
				return nil, "", readErr
			}
			raw = strings.TrimSpace(string(data))
		}
	}
	var schema map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &schema); err != nil {
		return nil, "", fmt.Errorf("parse JSON schema: %w", err)
	}
	return schema, raw, nil
}

func stripJSONCodeFence(s string) string {
	trimmed := strings.TrimSpace(s)
	if strings.HasPrefix(trimmed, "```") {
		lines := strings.Split(trimmed, "\n")
		if len(lines) >= 2 {
			lines = lines[1:]
			if len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "```" {
				lines = lines[:len(lines)-1]
			}
			return strings.TrimSpace(strings.Join(lines, "\n"))
		}
	}
	return trimmed
}

func validateJSONAgainstSchema(response string, schema map[string]interface{}) (string, error) {
	cleaned := stripJSONCodeFence(response)
	var doc interface{}
	if err := json.Unmarshal([]byte(cleaned), &doc); err != nil {
		return "", fmt.Errorf("output is not valid JSON: %w", err)
	}
	if wantType, _ := schema["type"].(string); wantType != "" {
		if !matchesJSONType(doc, wantType) {
			return "", fmt.Errorf("expected JSON type %q", wantType)
		}
	}
	if obj, ok := doc.(map[string]interface{}); ok {
		if reqRaw, hasReq := schema["required"].([]interface{}); hasReq {
			for _, r := range reqRaw {
				if key, ok := r.(string); ok {
					if _, exists := obj[key]; !exists {
						return "", fmt.Errorf("missing required property %q", key)
					}
				}
			}
		}
		if props, hasProps := schema["properties"].(map[string]interface{}); hasProps {
			for k, propRaw := range props {
				val, exists := obj[k]
				if !exists {
					continue
				}
				if propMap, ok := propRaw.(map[string]interface{}); ok {
					if pt, _ := propMap["type"].(string); pt != "" && !matchesJSONType(val, pt) {
						return "", fmt.Errorf("property %q expected type %q", k, pt)
					}
				}
			}
		}
	}
	return cleaned, nil
}

func matchesJSONType(val interface{}, wantType string) bool {
	switch wantType {
	case "object":
		_, ok := val.(map[string]interface{})
		return ok
	case "array":
		_, ok := val.([]interface{})
		return ok
	case "string":
		_, ok := val.(string)
		return ok
	case "boolean":
		_, ok := val.(bool)
		return ok
	case "number":
		_, ok := val.(float64)
		return ok
	case "integer":
		f, ok := val.(float64)
		return ok && f == float64(int64(f))
	default:
		return true
	}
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
