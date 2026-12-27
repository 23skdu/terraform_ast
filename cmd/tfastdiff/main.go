package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/23skdu/terraform_ast/internal/goldentest"
	appversion "github.com/23skdu/terraform_ast/internal/version"
	"github.com/23skdu/terraform_ast/pkg/ast"
	"github.com/23skdu/terraform_ast/pkg/blastradius"
	"github.com/23skdu/terraform_ast/pkg/codemod"
	"github.com/23skdu/terraform_ast/pkg/crossplane"
	"github.com/23skdu/terraform_ast/pkg/diff"
	"github.com/23skdu/terraform_ast/pkg/drift"
	"github.com/23skdu/terraform_ast/pkg/encryption"
	"github.com/23skdu/terraform_ast/pkg/eval"
	"github.com/23skdu/terraform_ast/pkg/gitops"
	"github.com/23skdu/terraform_ast/pkg/hooks"
	"github.com/23skdu/terraform_ast/pkg/lock"
	"github.com/23skdu/terraform_ast/pkg/lsp"
	"github.com/23skdu/terraform_ast/pkg/modulegraph"
	"github.com/23skdu/terraform_ast/pkg/planner"
	"github.com/23skdu/terraform_ast/pkg/policy"
	"github.com/23skdu/terraform_ast/pkg/recreation"
	"github.com/23skdu/terraform_ast/pkg/registry"
	"github.com/23skdu/terraform_ast/pkg/report"
	"github.com/23skdu/terraform_ast/pkg/semverutil"
	"github.com/23skdu/terraform_ast/pkg/visualize"
	"github.com/23skdu/terraform_ast/pkg/webhook"
	"github.com/23skdu/terraform_ast/pkg/wrapper"
	"github.com/go-git/go-git/v5"
)

var (
	moduleGraphPath      string
	topologicalOrderPath string
	activeWebhookURLs    []string
	activeTransformFile  string
	osExit               = os.Exit
	mkdirTemp            = os.MkdirTemp
	newRegistryClient    = func() *registry.Client {
		return registry.NewClient(nil)
	}
	analyzeVariableTaint   = eval.AnalyzeVariableTaint
	inspectModulesParallel = ast.InspectModulesParallel
)

// defaultRegistryTimeout bounds how long the CLI will keep retrying and waiting on the Terraform
// Registry before giving up on a request.
const defaultRegistryTimeout = 2 * time.Minute

func main() {
	exitCode := Execute(os.Args[1:], os.Stdout, os.Stderr)
	osExit(exitCode)
}

// subcommandControls holds cross-cutting lifecycle flags extracted from early-dispatched
// subcommand arguments. Those subcommands own their own flag sets, so the shared flags are
// stripped before delegation to keep hook/lock behaviour consistent across the CLI.
type subcommandControls struct {
	args        []string
	preHooks    []string
	postHooks   []string
	lockFile    string
	lockTimeout time.Duration
}

func parseSubcommandControls(args []string, stderr io.Writer) (subcommandControls, bool) {
	controls := subcommandControls{}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			controls.args = append(controls.args, args[i:]...)
			break
		}
		name, value, hasValue := strings.Cut(arg, "=")
		switch name {
		case "--hook", "--post-hook", "--lock-file", "--lock-timeout":
			if !hasValue {
				if i+1 >= len(args) {
					_, _ = fmt.Fprintf(stderr, "Error: %s requires a value\n", name)
					return controls, false
				}
				i++
				value = args[i]
			}
			switch name {
			case "--hook":
				controls.preHooks = append(controls.preHooks, value)
			case "--post-hook":
				controls.postHooks = append(controls.postHooks, value)
			case "--lock-file":
				controls.lockFile = value
			case "--lock-timeout":
				parsed, err := time.ParseDuration(value)
				if err != nil {
					_, _ = fmt.Fprintf(stderr, "Error: invalid --lock-timeout %q: %v\n", value, err)
					return controls, false
				}
				controls.lockTimeout = parsed
			}
		default:
			controls.args = append(controls.args, arg)
		}
	}
	return controls, true
}

// runSubcommandWithControls applies lifecycle hooks and locking around an early-dispatched
// subcommand, preserving its exit code even when a post-hook fails.
func runSubcommandWithControls(args []string, stdout, stderr io.Writer, run func([]string) int) int {
	controls, ok := parseSubcommandControls(args, stderr)
	if !ok {
		return 2
	}
	if len(controls.preHooks) > 0 {
		hookList := make([]hooks.Hook, 0, len(controls.preHooks))
		for _, command := range controls.preHooks {
			hookList = append(hookList, hooks.Hook{Name: command, Command: "sh", Args: []string{"-c", command}, Phase: "pre-analysis"})
		}
		if err := hooks.RunPhase(hookList, "pre-analysis", stdout, stderr); err != nil {
			_, _ = fmt.Fprintf(stderr, "Error running hook: %v\n", err)
			return 1
		}
	}
	if controls.lockFile != "" {
		held, ok := acquireRunLock(controls.lockFile, controls.lockTimeout, stderr)
		if !ok {
			return 2
		}
		defer func() { _ = held.Release() }()
	}
	code := run(controls.args)
	return runPostHooks(code, controls.postHooks, stdout, stderr)
}

// Execute runs the CLI application with given arguments and streams.
func Execute(args []string, stdout, stderr io.Writer) int {
	// Repositories and extracted versions are owned by the shared gitops cache; release them
	// when the run finishes so temporary directories never outlive the process.
	defer gitops.GlobalCache.Clear()

	// Ctrl-C (or a CI cancellation signal) cancels every in-flight registry request, and the
	// deferred cache clear then removes the temporary directories. Without this a hung registry
	// kept the process and its temp directories alive for the full retry budget.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if len(args) > 0 {
		switch args[0] {
		case "version":
			_, _ = fmt.Fprintf(stdout, "tfastdiff %s\n", appversion.String())
			return 0
		case "lsp", "daemon":
			if stdout == os.Stdout {
				_ = lsp.RunDaemon()
				return 0
			}
			_ = lsp.RunDaemonStreams(os.Stdin, stdout)
			return 0
		case "encrypt":
			return runSubcommandWithControls(args[1:], stdout, stderr, func(subArgs []string) int {
				return runEncryptCommand(subArgs, stdout, stderr)
			})
		case "decrypt":
			return runSubcommandWithControls(args[1:], stdout, stderr, func(subArgs []string) int {
				return runDecryptCommand(subArgs, stdout, stderr)
			})
		case "drift":
			return runSubcommandWithControls(args[1:], stdout, stderr, func(subArgs []string) int {
				return runDriftCommand(subArgs, stdout, stderr)
			})
		case "crossplane":
			return runSubcommandWithControls(args[1:], stdout, stderr, func(subArgs []string) int {
				return runCrossplaneCommand(subArgs, stdout, stderr)
			})
		case "list-versions":
			return runSubcommandWithControls(args[1:], stdout, stderr, func(subArgs []string) int {
				return runListVersionsCommand(subArgs, stdout, stderr)
			})
		case "claim":
			return runSubcommandWithControls(args[1:], stdout, stderr, func(subArgs []string) int {
				return runClaimCommand(subArgs, stdout, stderr)
			})
		}
	}

	fs := flag.NewFlagSet("tfastdiff", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var (
		showVersion        bool
		verbose            bool
		wrapperPath        string
		upstreamPath       string
		oldPath            string
		newPath            string
		oldVersion         string
		newVersion         string
		format             string
		outputFile         string
		blastRadiusDir     string
		blastRadiusLimit   int
		goldenPlanPath     string
		checkRecreation    bool
		enforceExit1       bool
		policyPath         string
		regoPolicyPath     string
		taintVar           string
		fixPreview         bool
		fixMode            bool
		upgradePath        bool
		streamDiff         bool
		providerSchemaPath string
		providerSchemaURL  string
		cacheDir           string
		clearCache         bool
		lspDaemon          bool
		registryTimeout    time.Duration
		svgBefore          string
		svgAfter           string
		svgTransition      string
		hookCommands       []string
		postHookCommands   []string
		webhookURLs        []string
		webhookTimeout     time.Duration
		lockFile           string
		lockTimeout        time.Duration
	)

	fs.BoolVar(&showVersion, "version", false, "Print version and exit")
	fs.BoolVar(&verbose, "verbose", false, "Enable verbose logging to stderr")
	fs.BoolVar(&verbose, "v", false, "Enable verbose logging to stderr (shorthand)")
	fs.StringVar(&wrapperPath, "wrapper", "", "Path to the Terraform module wrapper directory")
	fs.StringVar(&upstreamPath, "upstream", "", "Path, Git URL, or Registry identifier of the upstream Terraform module")
	fs.StringVar(&oldPath, "old", "", "Path, Git URL, or Registry identifier to the current/old upstream module")
	fs.StringVar(&newPath, "new", "", "Path, Git URL, or Registry identifier to the target/new upstream module")
	fs.StringVar(&oldVersion, "old-version", "", "Version or Git ref for the old upstream module")
	fs.StringVar(&newVersion, "new-version", "", "Version or Git ref for the new upstream module")
	fs.StringVar(&format, "format", "text", "Output format: text, markdown, json, sarif")
	fs.StringVar(&outputFile, "output", "", "Optional file path to write the output report")
	fs.StringVar(&goldenPlanPath, "golden-plan", "", "Optional path to Terraform golden plan JSON to verify for recreation hazards upon version upgrade (autodiscovered if omitted in wrapper mode)")
	// --blast-radius is optional and is frequently passed by wrapper manifests (including
	// action.yml) with an unset value. An empty value means "not requested", and a value that
	// looks like another flag is rejected with an actionable message instead of being treated as
	// a directory path.
	fs.Func("blast-radius", "Optional root directory to scan for downstream module consumers", func(value string) error {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			blastRadiusDir = ""
			return nil
		}
		if strings.HasPrefix(trimmed, "-") {
			return fmt.Errorf("--blast-radius requires a directory path, but received %q", value)
		}
		blastRadiusDir = trimmed
		return nil
	})
	fs.IntVar(&blastRadiusLimit, "limit", 0, "Maximum number of blast-radius call sites to evaluate (0 = unlimited)")
	fs.BoolVar(&checkRecreation, "check-recreation", true, "Check for resource recreation & state destruction hazards")
	fs.BoolVar(&enforceExit1, "exit-code", false, "Exit with code 1 if breaking changes are detected")
	fs.StringVar(&policyPath, "policy", "", "Optional JSON policy file for CI enforcement")
	fs.StringVar(&regoPolicyPath, "rego-policy", "", "Optional Rego (.rego) policy file for policy enforcement")
	fs.StringVar(&taintVar, "taint", "", "Optional input variable name to perform taint/propagation analysis on (wrapper mode)")
	fs.BoolVar(&fixPreview, "fix-preview", false, "Preview a patch removing wrapper arguments no longer accepted upstream (never edits files)")
	fs.BoolVar(&fixMode, "fix", false, "Apply fixes in-place to remove wrapper arguments no longer accepted upstream")
	fs.BoolVar(&upgradePath, "upgrade-path", false, "Analyze each intermediate semantic version between --old-version and --new-version")
	fs.BoolVar(&streamDiff, "stream", false, "Stream comparison events as NDJSON lines during direct module comparison")
	fs.StringVar(&providerSchemaPath, "provider-schema", "", "Optional path to terraform providers schema -json file for dynamic ForceNew recreation detection")
	fs.StringVar(&providerSchemaURL, "provider-schema-url", "", "Optional HTTP(S) URL to a terraform providers schema -json document for dynamic ForceNew recreation detection")
	fs.StringVar(&cacheDir, "cache-dir", "", "Optional path to directory for persistent L2 AST caching")
	fs.BoolVar(&clearCache, "clear-cache", false, "Remove cached module inspections from --cache-dir and exit")
	fs.BoolVar(&lspDaemon, "lsp", false, "Start Language Server Protocol (LSP) daemon for IDE integration")
	fs.DurationVar(&registryTimeout, "registry-timeout", defaultRegistryTimeout, "Maximum time to spend retrying and waiting on a single Terraform Registry request")
	fs.StringVar(&svgBefore, "svg-before", "", "Write an SVG rendering of the before state graph to this path")
	fs.StringVar(&svgAfter, "svg-after", "", "Write an SVG rendering of the after state graph to this path")
	fs.StringVar(&svgTransition, "svg-transition", "", "Write an SVG rendering of the before/after transition graph to this path")
	fs.StringVar(&moduleGraphPath, "module-graph", "", "Write a Graphviz DOT module dependency graph to this path")
	fs.StringVar(&topologicalOrderPath, "topological-order", "", "Write a topological ordering of module dependencies to this path")
	fs.Func("hook", "Shell command to run as a pre-analysis hook (repeatable)", func(value string) error {
		hookCommands = append(hookCommands, value)
		return nil
	})
	fs.Func("post-hook", "Shell command to run as a post-analysis hook (repeatable)", func(value string) error {
		postHookCommands = append(postHookCommands, value)
		return nil
	})
	fs.Func("webhook", "Webhook URL to notify on hazardous diffs (repeatable)", func(value string) error {
		webhookURLs = append(webhookURLs, value)
		return nil
	})
	fs.DurationVar(&webhookTimeout, "webhook-timeout", 10*time.Second, "HTTP timeout for each webhook notification")
	fs.StringVar(&lockFile, "lock-file", "", "Path to an advisory lock file held for the duration of the run")
	fs.DurationVar(&lockTimeout, "lock-timeout", 0, "How long to wait for --lock-file before failing (0 = fail immediately)")
	fs.StringVar(&activeTransformFile, "transform", "", "Path to a JSON resource transform specification")

	if err := fs.Parse(args); err != nil {
		return 2
	}

	if showVersion {
		_, _ = fmt.Fprintf(stdout, "tfastdiff %s\n", appversion.String())
		return 0
	}

	// Record which flags the caller actually supplied, so a default value is never mistaken for
	// a deliberate request. --check-recreation defaults to true, so only an explicit
	// --check-recreation=false is a request the CLI cannot honour.
	supplied := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) { supplied[f.Name] = true })

	if lspDaemon {
		_ = lsp.RunDaemonStreams(os.Stdin, stdout)
		return 0
	}

	if registryTimeout <= 0 {
		_, _ = fmt.Fprintf(stderr, "Error: --registry-timeout must be positive, got %s\n", registryTimeout)
		return 2
	}

	if blastRadiusLimit < 0 {
		_, _ = fmt.Fprintf(stderr, "Error: --limit must be non-negative, got %d\n", blastRadiusLimit)
		return 2
	}
	if supplied["limit"] && blastRadiusDir == "" {
		_, _ = fmt.Fprintln(stderr, "Error: --limit requires --blast-radius")
		return 2
	}

	if fixMode && fixPreview {
		_, _ = fmt.Fprintln(stderr, "Error: Cannot specify both --fix and --fix-preview")
		return 2
	}

	if fixMode || fixPreview {
		// The codemod paths return before the findings block, so any analysis flag passed with
		// them would be dropped without a trace. Refuse rather than imply it was honoured.
		if blastRadiusDir != "" {
			_, _ = fmt.Fprintln(stderr, "Error: --blast-radius is not supported with --fix or --fix-preview; run the audit separately")
			return 2
		}
		if goldenPlanPath != "" {
			_, _ = fmt.Fprintln(stderr, "Error: --golden-plan is not supported with --fix or --fix-preview; run the audit separately")
			return 2
		}
		if providerSchemaPath != "" {
			_, _ = fmt.Fprintln(stderr, "Error: --provider-schema is not supported with --fix or --fix-preview; run the audit separately")
			return 2
		}
		if providerSchemaURL != "" {
			_, _ = fmt.Fprintln(stderr, "Error: --provider-schema-url is not supported with --fix or --fix-preview; run the audit separately")
			return 2
		}
		if supplied["check-recreation"] {
			_, _ = fmt.Fprintln(stderr, "Error: --check-recreation is not supported with --fix or --fix-preview; run the audit separately")
			return 2
		}
		if taintVar != "" {
			_, _ = fmt.Fprintln(stderr, "Error: --taint is not supported with --fix or --fix-preview; run the audit separately")
			return 2
		}
		// The codemod emits a plain patch, so a machine-readable format could never be honoured.
		if format != "text" {
			_, _ = fmt.Fprintf(stderr, "Error: --format %s is not supported with --fix or --fix-preview, which always emits a plain patch\n", format)
			return 2
		}
	}

	if providerSchemaPath != "" && providerSchemaURL != "" {
		_, _ = fmt.Fprintln(stderr, "Error: Cannot specify both --provider-schema and --provider-schema-url")
		return 2
	}

	if activeTransformFile != "" && !fixMode && !fixPreview {
		_, _ = fmt.Fprintln(stderr, "Error: --transform requires --fix or --fix-preview")
		return 2
	}

	if cacheDir != "" {
		ast.SetPersistentCacheDir(cacheDir)
	}

	if clearCache {
		if cacheDir == "" {
			_, _ = fmt.Fprintln(stderr, "Error: --clear-cache requires --cache-dir")
			return 2
		}
		if err := ast.ClearPersistentCache(); err != nil {
			_, _ = fmt.Fprintf(stderr, "Error clearing cache %s: %v\n", cacheDir, err)
			return 1
		}
		_, _ = fmt.Fprintf(stdout, "Cleared cached module inspections from %s\n", cacheDir)
		return 0
	}

	var dynamicRegistry *recreation.DynamicHazardRegistry
	if providerSchemaPath != "" {
		ps, err := recreation.LoadProviderSchema(providerSchemaPath)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "Error loading provider schema %s: %v\n", providerSchemaPath, err)
			return 2
		}
		dynamicRegistry = recreation.NewDynamicHazardRegistry(ps)
	}
	if providerSchemaURL != "" {
		fetchCtx, cancel := registryContext(ctx, registryTimeout)
		ps, err := recreation.LoadRemoteProviderSchema(fetchCtx, registryClient(registryTimeout).FetchProviderSchema, providerSchemaURL, cacheDir)
		cancel()
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "Error loading provider schema from %s: %v\n", providerSchemaURL, err)
			return 2
		}
		dynamicRegistry = recreation.NewDynamicHazardRegistry(ps)
	}

	format = strings.ToLower(strings.TrimSpace(format))
	switch format {
	case "text", "markdown", "json", "sarif":
		format = strings.ToLower(format)
	default:
		_, _ = fmt.Fprintf(stderr, "Error: invalid --format %q: expected one of text, markdown, json, sarif\n", format)
		return 2
	}

	var policyConfig *policy.Policy
	if policyPath != "" {
		var err error
		policyConfig, err = policy.Load(policyPath)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "Error loading policy %s: %v\n", policyPath, err)
			return 2
		}
	}

	var regoPolicy *policy.RegoPolicy
	if regoPolicyPath != "" {
		var err error
		regoPolicy, err = policy.LoadRego(regoPolicyPath)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "Error loading Rego policy %s: %v\n", regoPolicyPath, err)
			return 2
		}
	}

	if len(hookCommands) > 0 {
		hookList := make([]hooks.Hook, 0, len(hookCommands))
		for _, c := range hookCommands {
			hookList = append(hookList, hooks.Hook{Name: c, Command: "sh", Args: []string{"-c", c}, Phase: "pre-analysis"})
		}
		if err := hooks.RunPhase(hookList, "pre-analysis", stdout, stderr); err != nil {
			_, _ = fmt.Fprintf(stderr, "Error running hook: %v\n", err)
			return 1
		}
	}

	activeWebhookURLs = webhookURLs
	webhook.SetDefaultTimeout(webhookTimeout)

	if lockFile != "" {
		l, ok := acquireRunLock(lockFile, lockTimeout, stderr)
		if !ok {
			return 2
		}
		defer func() { _ = l.Release() }()
	}

	// Mode 1: Wrapper Audit Mode
	if wrapperPath != "" {
		if upgradePath {
			_, _ = fmt.Fprintln(stderr, "Error: --upgrade-path is only available in direct comparison mode")
			return 2
		}
		code := runWrapperMode(ctx, registryTimeout, wrapperPath, upstreamPath, oldVersion, newVersion, format, outputFile, blastRadiusDir, blastRadiusLimit, goldenPlanPath, checkRecreation, enforceExit1, fixPreview, fixMode, policyConfig, regoPolicy, taintVar, verbose, dynamicRegistry, stdout, stderr)
		return runPostHooks(code, postHookCommands, stdout, stderr)
	}

	// Mode 2: Direct Upstream Comparison Mode
	if oldPath != "" || newPath != "" {
		if goldenPlanPath != "" {
			_, _ = fmt.Fprintln(stderr, "Error: --golden-plan is only available in wrapper audit mode")
			return 2
		}
		if taintVar != "" {
			_, _ = fmt.Fprintln(stderr, "Error: --taint is only available in wrapper audit mode")
			return 2
		}
		if fixPreview {
			_, _ = fmt.Fprintln(stderr, "Error: --fix-preview is only available in wrapper audit mode")
			return 2
		}
		if fixMode {
			_, _ = fmt.Fprintln(stderr, "Error: --fix is only available in wrapper audit mode")
			return 2
		}
		if blastRadiusDir != "" {
			// Previously accepted and silently discarded: runCompareMode never received the
			// flag, so the user believed consumer impact had been analysed.
			_, _ = fmt.Fprintln(stderr, "Error: --blast-radius is only available in wrapper audit mode")
			return 2
		}
		code := runCompareMode(ctx, registryTimeout, oldPath, newPath, oldVersion, newVersion, format, outputFile, checkRecreation, enforceExit1, upgradePath, streamDiff, policyConfig, regoPolicy, verbose, dynamicRegistry, svgBefore, svgAfter, svgTransition, stdout, stderr)
		return runPostHooks(code, postHookCommands, stdout, stderr)
	}

	_, _ = fmt.Fprintln(stderr, "Error: Must specify either --wrapper <dir> OR --old <path> and --new <path>")
	fs.Usage()
	return 2
}

// registryClient returns a registry client whose retry budget is the operator supplied timeout.
func registryClient(timeout time.Duration) *registry.Client {
	client := newRegistryClient()
	if client.RetryMaxElapsedTime <= 0 {
		client.RetryMaxElapsedTime = timeout
	}
	return client
}

// registryContext bounds a whole registry operation, retry window included.
func registryContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, timeout)
}

func runWrapperMode(ctx context.Context, registryTimeout time.Duration, wrapperPath, upstreamPath, oldVersion, newVersion, format, outputFile, blastRadiusDir string, blastRadiusLimit int, goldenPlanPath string, checkRecreation, enforceExit1, fixPreview, fixMode bool, policyConfig *policy.Policy, regoPolicy *policy.RegoPolicy, taintVar string, verbose bool, dynamicRegistry *recreation.DynamicHazardRegistry, stdout, stderr io.Writer) int {
	vlog := func(format string, a ...any) {
		if verbose {
			_, _ = fmt.Fprintf(stderr, "[verbose] "+format+"\n", a...)
		}
	}
	vlog("Inspecting wrapper module %s", wrapperPath)
	wInfo, err := ast.Inspect(wrapperPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error inspecting wrapper module %s: %v\n", wrapperPath, err)
		return 1
	}

	// If upstream path not explicitly passed, attempt to deduce from wrapper module call
	if upstreamPath == "" {
		for _, mc := range wInfo.ModuleCalls {
			if mc.Source != "" {
				upstreamPath = mc.Source
				break
			}
		}
	}

	if upstreamPath == "" {
		_, _ = fmt.Fprintln(stderr, "Error: upstream module path not specified and could not be deduced from wrapper")
		return 1
	}

	targetDir := upstreamPath
	var cleanupDirs []string
	defer func() {
		for _, d := range cleanupDirs {
			_ = os.RemoveAll(d)
		}
	}()

	if registry.IsRegistrySource(upstreamPath) {
		tmpTarget, err := mkdirTemp("", "tf_registry_*")
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "Error creating temp dir: %v\n", err)
			return 1
		}
		cleanupDirs = append(cleanupDirs, tmpTarget)
		client := registryClient(registryTimeout)
		ver := newVersion
		if ver == "" {
			regCtx, cancel := registryContext(ctx, registryTimeout)
			ver, err = client.GetLatestVersion(regCtx, upstreamPath)
			cancel()
			if err != nil {
				// Previously ignored, so a failed lookup silently downloaded an unspecified
				// version and reported the result as if it were the requested one.
				_, _ = fmt.Fprintf(stderr, "Error resolving the latest version of %s: %v\n", upstreamPath, err)
				return 1
			}
		}
		vlog("Downloading target upstream module %s@%s", upstreamPath, ver)
		regCtx, cancel := registryContext(ctx, registryTimeout)
		err = client.DownloadModule(regCtx, upstreamPath, ver, tmpTarget)
		cancel()
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "Error checking out target upstream version: %v\n", err)
			return 1
		}
		targetDir = tmpTarget
		if sub := registry.SubmodulePath(upstreamPath); sub != "" {
			targetDir = filepath.Join(tmpTarget, sub)
		}
	} else if isGitURL(upstreamPath) || (newVersion != "" && isGitRepo(upstreamPath)) {
		vlog("Checking out target upstream version %s from %s", newVersion, upstreamPath)
		tmpTarget, err := gitops.GlobalCache.GetOrExtract(upstreamPath, newVersion, newCachedDir("tf_upstream_target_*"))
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "Error checking out target upstream version: %v\n", err)
			return 1
		}
		targetDir = tmpTarget
	}

	var (
		targetInfo *ast.ModuleInfo
		targetErr  error
		pinnedInfo *ast.ModuleInfo
		pinnedErr  error
		pinnedDir  string
		inspectWG  sync.WaitGroup
	)
	defer inspectWG.Wait()

	vlog("Inspecting target upstream module %s", targetDir)
	inspectWG.Add(1)
	go func() {
		defer inspectWG.Done()
		targetInfo, targetErr = ast.Inspect(targetDir)
	}()

	if oldVersion != "" {
		pinnedDir = upstreamPath
		if registry.IsRegistrySource(upstreamPath) {
			tmpPinned, err := mkdirTemp("", "tf_registry_pinned_*")
			if err != nil {
				_, _ = fmt.Fprintf(stderr, "Error creating temp dir: %v\n", err)
				return 1
			}
			cleanupDirs = append(cleanupDirs, tmpPinned)
			vlog("Downloading pinned upstream module %s@%s", upstreamPath, oldVersion)
			regCtx, cancel := registryContext(ctx, registryTimeout)
			err = registryClient(registryTimeout).DownloadModule(regCtx, upstreamPath, oldVersion, tmpPinned)
			cancel()
			if err != nil {
				// Previously swallowed, which left pinnedInfo nil: the upstream-to-upstream diff
				// was skipped entirely, so downgrade detection and the safe-pin recommendation
				// disappeared while the report still claimed the target was safe to pin.
				_, _ = fmt.Fprintf(stderr, "Error checking out pinned upstream version %s of %s: %v\n", oldVersion, upstreamPath, err)
				return 1
			}
			pinnedDir = tmpPinned
			if sub := registry.SubmodulePath(upstreamPath); sub != "" {
				pinnedDir = filepath.Join(tmpPinned, sub)
			}
		} else if isGitURL(upstreamPath) || isGitRepo(upstreamPath) {
			vlog("Checking out pinned upstream version %s from %s", oldVersion, upstreamPath)
			tmpPinned, err := gitops.GlobalCache.GetOrExtract(upstreamPath, oldVersion, newCachedDir("tf_upstream_pinned_*"))
			if err != nil {
				_, _ = fmt.Fprintf(stderr, "Error checking out pinned upstream version %s of %s: %v\n", oldVersion, upstreamPath, err)
				return 1
			}
			pinnedDir = tmpPinned
		}
		vlog("Inspecting pinned upstream module %s", pinnedDir)
		pinnedInfo, pinnedErr = ast.Inspect(pinnedDir)
	}

	inspectWG.Wait()
	if targetErr != nil {
		_, _ = fmt.Fprintf(stderr, "Error inspecting target upstream module %s: %v\n", targetDir, targetErr)
		return 1
	}
	if pinnedErr != nil {
		_, _ = fmt.Fprintf(stderr, "Error inspecting pinned upstream module %s: %v\n", pinnedDir, pinnedErr)
		return 1
	}

	if moduleGraphPath != "" && targetInfo != nil {
		graphData := modulegraph.RenderDOT(modulegraph.Build(targetInfo))
		if err := os.WriteFile(filepath.Clean(moduleGraphPath), []byte(graphData), 0644); err != nil { // #nosec G306 -- module graph report intended readable
			_, _ = fmt.Fprintf(stderr, "Error writing module graph: %v\n", err)
			return 1
		}
	}

	if topologicalOrderPath != "" && targetInfo != nil {
		order, err := modulegraph.TopologicalOrder(modulegraph.Build(targetInfo))
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "Error computing topological order: %v\n", err)
			return 1
		}
		var content strings.Builder
		for _, node := range order {
			content.WriteString(node)
			content.WriteByte('\n')
		}
		if topologicalOrderPath == "-" {
			_, _ = fmt.Fprint(stdout, content.String())
		} else {
			if err := os.WriteFile(filepath.Clean(topologicalOrderPath), []byte(content.String()), 0644); err != nil { // #nosec G306 -- report intended readable
				_, _ = fmt.Fprintf(stderr, "Error writing topological order: %v\n", err)
				return 1
			}
		}
	}

	if checkRecreation && dynamicRegistry == nil {
		dynamicRegistry, _ = recreation.AutoDiscoverSchemas(wInfo, ast.GetPersistentCacheDir())
	}

	vlog("Analyzing wrapper compatibility against target upstream")
	res := wrapper.AnalyzeWrapper(wInfo, targetInfo, pinnedInfo, newVersion, oldVersion, dynamicRegistry)
	res.WrapperPath = wrapperPath
	if policyConfig != nil || regoPolicy != nil {
		policyInput := policy.Input{
			BreakingChanges: res.TotalBreaking,
			Warnings:        res.TotalWarnings,
			Report:          res,
		}
		if res.UpstreamDiff != nil {
			policyInput.BreakingChanges += res.UpstreamDiff.TotalBreaking
			policyInput.Warnings += res.UpstreamDiff.TotalWarnings
			policyInput.IsDowngrade = res.UpstreamDiff.IsDowngrade
			policyInput.BumpType = string(res.UpstreamDiff.BumpType)
		}
		if policyConfig != nil {
			res.PolicyViolations = append(res.PolicyViolations, policy.Evaluate(policyConfig, policyInput)...)
		}
		if regoPolicy != nil {
			res.PolicyViolations = append(res.PolicyViolations, policy.EvaluateRego(regoPolicy, policyInput)...)
		}
	}
	if fixPreview {
		var removedInputs []string
		for _, issue := range res.Issues {
			if issue.Category == "PassedRemovedInput" {
				removedInputs = append(removedInputs, issue.Target)
			}
		}
		preview, err := codemod.PreviewRemovedInputs(wrapperPath, res.TargetModuleName, removedInputs)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "Error generating fix preview: %v\n", err)
			return 1
		}

		// (Missing-input injection is performed by --fix; preview lists them as a note.)
		var missingNames []string
		for _, issue := range res.Issues {
			if issue.Category == "MissingRequiredInput" {
				missingNames = append(missingNames, issue.Target)
			}
		}
		if len(missingNames) > 0 && preview == "" {
			preview = "No automatic patch can be generated for removed arguments; --fix would inject missing required inputs: " + strings.Join(missingNames, ", ") + "\n"
		}
		var movedBlocksPreview string
		if pinnedInfo != nil && targetInfo != nil {
			var shifts []ast.ResourceAddressShift
			if res.UpstreamDiff != nil {
				shifts = res.UpstreamDiff.AddressShifts
			}
			if len(shifts) > 0 {
				var allMoved []ast.MovedBlockDef
				if targetInfo != nil {
					allMoved = append(allMoved, targetInfo.MovedBlocks...)
				}
				if wInfo != nil {
					allMoved = append(allMoved, wInfo.MovedBlocks...)
				}
				covered := codemod.CoveredMovedAddresses(allMoved)
				blocks := codemod.SynthesizeMovedBlocksForShifts(shifts, covered)
				if len(blocks) > 0 {
					movedTf := filepath.Join(wrapperPath, "moved.tf")
					movedBlocksPreview = fmt.Sprintf("--- %s\n+++ %s\n%s",
						movedTf, movedTf, codemod.FormatMovedBlocks(blocks))
				}
			}
		}
		var importBlocksPreview string
		if targetInfo != nil && len(targetInfo.ImportBlocks) > 0 {
			importBlocks := make([]codemod.ImportBlock, 0, len(targetInfo.ImportBlocks))
			for _, ib := range targetInfo.ImportBlocks {
				importBlocks = append(importBlocks, codemod.ImportBlock{To: ib.To, ID: ib.ID, Provider: ib.Provider})
			}
			importsTf := filepath.Join(wrapperPath, "imports.tf")
			importBlocksPreview = fmt.Sprintf("--- %s\n+++ %s\n%s",
				importsTf, importsTf, codemod.FormatImportBlocks(importBlocks))
		}
		if preview != "" && movedBlocksPreview != "" {
			preview = preview + "\n" + movedBlocksPreview
		} else if preview == "" && movedBlocksPreview != "" {
			preview = movedBlocksPreview
		}
		var transformBlocksPreview, transformSplitPreview string
		if activeTransformFile != "" {
			transforms, err := codemod.LoadResourceTransforms(activeTransformFile)
			if err != nil {
				_, _ = fmt.Fprintf(stderr, "Error loading transforms: %v\n", err)
				return 1
			}
			tb := codemod.SynthesizeTransformMovedBlocks(transforms)
			if len(tb) > 0 {
				movedTf := filepath.Join(wrapperPath, "moved.tf")
				transformBlocksPreview = fmt.Sprintf("--- %s\n+++ %s\n%s",
					movedTf, movedTf, codemod.FormatMovedBlocks(tb))
			}
			splitBlocks := codemod.SynthesizeTransformSplitBlocks(transforms)
			if len(splitBlocks) > 0 {
				splitTf := filepath.Join(wrapperPath, "split.tf")
				transformSplitPreview = fmt.Sprintf("--- %s\n+++ %s\n%s",
					splitTf, splitTf, codemod.FormatSplitBlocks(splitBlocks))
			}
		}
		if importBlocksPreview != "" {
			if preview != "" {
				preview = preview + "\n" + importBlocksPreview
			} else {
				preview = importBlocksPreview
			}
		}
		for _, candidate := range []string{transformBlocksPreview, transformSplitPreview} {
			if candidate == "" {
				continue
			}
			if preview != "" {
				preview = preview + "\n" + candidate
			} else {
				preview = candidate
			}
		}
		if preview == "" {
			preview = "No automatic patch can be generated for the detected findings.\n" +
				"Only removed arguments in the wrapper's Terraform module block are currently patchable; no files were changed.\n"
		}
		if err := writeOutput(outputFile, preview, stdout); err != nil {
			_, _ = fmt.Fprintf(stderr, "Error writing fix preview: %v\n", err)
			return 1
		}
		notifyHazardWebhooks(res.TargetModuleName, res.Summary, res.UpstreamDiff, !res.CanSafelyUpdate, stderr)
		if enforceExit1 && !res.CanSafelyUpdate {
			return 1
		}
		if len(res.PolicyViolations) > 0 {
			return 1
		}
		return 0
	}
	if fixMode {
		var removedInputs []string
		for _, issue := range res.Issues {
			if issue.Category == "PassedRemovedInput" {
				removedInputs = append(removedInputs, issue.Target)
			}
		}
		modified, err := codemod.ApplyRemovedInputs(wrapperPath, res.TargetModuleName, removedInputs)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "Error applying fixes: %v\n", err)
			return 1
		}

		missingInputs := make(map[string]string)
		for _, issue := range res.Issues {
			if issue.Category != "MissingRequiredInput" {
				continue
			}
			varName := issue.Target
			placeholder := ""
			canDerive := false
			if targetInfo != nil {
				if upVar, ok := targetInfo.Variables[varName]; ok {
					switch strings.ToLower(strings.TrimSpace(upVar.Type)) {
					case "string":
						placeholder = ""
						canDerive = true
					case "bool":
						placeholder = "false"
						canDerive = true
					case "number":
						placeholder = "0"
						canDerive = true
					}
				}
			}
			if !canDerive {
				_, _ = fmt.Fprintf(stderr, "Cannot derive a safe placeholder for required input '%s'; refusing to write null. Supply it manually.\n", varName)
				return 2
			}
			missingInputs[varName] = placeholder
		}
		if len(missingInputs) > 0 {
			added, err := codemod.AddMissingInputs(wrapperPath, res.TargetModuleName, missingInputs)
			if err != nil {
				_, _ = fmt.Fprintf(stderr, "Error applying missing-input fixes: %v\n", err)
				return 1
			}
			modified = append(modified, added...)
		}
		if pinnedInfo != nil && targetInfo != nil {
			var shifts []ast.ResourceAddressShift
			if res.UpstreamDiff != nil {
				shifts = res.UpstreamDiff.AddressShifts
			}
			if len(shifts) > 0 {
				var allMoved []ast.MovedBlockDef
				if targetInfo != nil {
					allMoved = append(allMoved, targetInfo.MovedBlocks...)
				}
				if wInfo != nil {
					allMoved = append(allMoved, wInfo.MovedBlocks...)
				}
				covered := codemod.CoveredMovedAddresses(allMoved)
				movedFile := filepath.Join(wrapperPath, "moved.tf")
				if err := codemod.SynthesizeAndWriteMovedBlocks(movedFile, shifts, covered); err != nil {
					_, _ = fmt.Fprintf(stderr, "Error writing moved blocks: %v\n", err)
					return 1
				}
				modified = append(modified, movedFile)
			}
		}
		if targetInfo != nil && len(targetInfo.ImportBlocks) > 0 {
			importBlocks := make([]codemod.ImportBlock, 0, len(targetInfo.ImportBlocks))
			for _, ib := range targetInfo.ImportBlocks {
				importBlocks = append(importBlocks, codemod.ImportBlock{To: ib.To, ID: ib.ID, Provider: ib.Provider})
			}
			importsFile := filepath.Join(wrapperPath, "imports.tf")
			changed, err := codemod.WriteImportBlocksIfChanged(importsFile, importBlocks)
			if err != nil {
				_, _ = fmt.Fprintf(stderr, "Error writing import blocks: %v\n", err)
				return 1
			}
			if changed {
				modified = append(modified, importsFile)
			}
		}
		if activeTransformFile != "" {
			transforms, err := codemod.LoadResourceTransforms(activeTransformFile)
			if err != nil {
				_, _ = fmt.Fprintf(stderr, "Error loading transforms: %v\n", err)
				return 1
			}
			tb := codemod.SynthesizeTransformMovedBlocks(transforms)
			if len(tb) > 0 {
				movedFile := filepath.Join(wrapperPath, "moved.tf")
				if err := codemod.WriteMovedBlocks(movedFile, tb); err != nil {
					_, _ = fmt.Fprintf(stderr, "Error writing moved blocks: %v\n", err)
					return 1
				}
				modified = append(modified, movedFile)
			}
			splitBlocks := codemod.SynthesizeTransformSplitBlocks(transforms)
			if len(splitBlocks) > 0 {
				splitFile := filepath.Join(wrapperPath, "split.tf")
				if err := codemod.WriteSplitBlocks(splitFile, splitBlocks); err != nil {
					_, _ = fmt.Fprintf(stderr, "Error writing split blocks: %v\n", err)
					return 1
				}
				modified = append(modified, splitFile)
			}
		}
		var msg string
		if len(modified) == 0 {
			msg = "No fixes were applied; no patchable arguments found.\n"
		} else {
			msg = fmt.Sprintf("Applied fixes to %d file(s):\n  %s\n", len(modified), strings.Join(modified, "\n  "))
		}
		if err := writeOutput(outputFile, msg, stdout); err != nil {
			_, _ = fmt.Fprintf(stderr, "Error writing fix output: %v\n", err)
			return 1
		}
		notifyHazardWebhooks(res.TargetModuleName, res.Summary, res.UpstreamDiff, !res.CanSafelyUpdate, stderr)
		if enforceExit1 && !res.CanSafelyUpdate {
			return 1
		}
		if len(res.PolicyViolations) > 0 {
			return 1
		}
		return 0
	}

	canSafelyUpdate := res.CanSafelyUpdate

	findings := report.Findings{}
	if pinnedInfo != nil && targetInfo != nil && res.UpstreamDiff != nil {
		findings.AddressShifts = res.UpstreamDiff.AddressShifts
	}
	if checkRecreation {
		findings.RecreationHazards = recreation.AnalyzeWrapperHazardsWithRegistry(res, dynamicRegistry)
	}
	var taintReport *eval.TaintReport
	if taintVar != "" {
		vlog("Analyzing taint for input variable var.%s", taintVar)
		var err error
		taintReport, err = analyzeVariableTaint(wrapperPath, taintVar, wInfo.ParsedBodies)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "Error analyzing variable taint: %v\n", err)
			return 1
		}
		findings.Taint = taintReport
	}
	if blastRadiusDir != "" {
		vlog("Scanning downstream consumers in %s", blastRadiusDir)
		var blastReport *blastradius.BlastRadiusReport
		var err error
		if blastRadiusLimit == 0 {
			switch {
			case taintReport != nil:
				blastReport, err = blastradius.ScanDirectoryWithTaint(blastRadiusDir, wrapperPath, wInfo, res, dynamicRegistry, taintReport)
			case dynamicRegistry != nil:
				blastReport, err = blastradius.ScanDirectoryWithRegistry(blastRadiusDir, wrapperPath, wInfo, res, dynamicRegistry)
			default:
				blastReport, err = blastradius.ScanDirectory(blastRadiusDir, wrapperPath, wInfo, res)
			}
		} else {
			blastReport, err = blastradius.ScanDirectoryWithTaintAndOptions(blastRadiusDir, wrapperPath, wInfo, res, dynamicRegistry, taintReport, blastradius.ScanOptions{Limit: blastRadiusLimit})
		}
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "Error scanning blast radius: %v\n", err)
			return 1
		}
		if !blastReport.CanSafelyUpdateAll {
			canSafelyUpdate = false
		}
		findings.BlastRadius = blastReport
	}

	var planVer *recreation.GoldenPlanVerification
	if goldenPlanPath != "" {
		vlog("Verifying golden plan %s", goldenPlanPath)
		var err error
		planVer, err = recreation.VerifyGoldenPlanFile(goldenPlanPath, false, res, findings.RecreationHazards, findings.AddressShifts)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "Error verifying golden plan %s: %v\n", goldenPlanPath, err)
			return 2
		}
	} else {
		autoPlan, _ := recreation.AutodiscoverGoldenPlan(wrapperPath)
		if autoPlan != "" {
			vlog("Autodiscovered golden plan %s", autoPlan)
			planVer, _ = recreation.VerifyGoldenPlanFile(autoPlan, true, res, findings.RecreationHazards, findings.AddressShifts)
		}
	}
	if planVer != nil {
		findings.GoldenPlan = planVer
		if planVer.HasRecreationHazards {
			canSafelyUpdate = false
		}
	}

	if err := writeWrapperReport(outputFile, format, res, findings, stdout); err != nil {
		_, _ = fmt.Fprintf(stderr, "Error writing output: %v\n", err)
		return 1
	}

	notifyHazardWebhooks(res.TargetModuleName, res.Summary, res.UpstreamDiff, !canSafelyUpdate, stderr)

	if (enforceExit1 && !canSafelyUpdate) || len(res.PolicyViolations) > 0 {
		return 1
	}
	return 0
}

func runCompareMode(ctx context.Context, registryTimeout time.Duration, oldPath, newPath, oldVersion, newVersion, format, outputFile string, checkRecreation, enforceExit1, analyzeUpgradePath, streamDiff bool, policyConfig *policy.Policy, regoPolicy *policy.RegoPolicy, verbose bool, dynamicRegistry *recreation.DynamicHazardRegistry, svgBefore, svgAfter, svgTransition string, stdout, stderr io.Writer) int {
	vlog := func(format string, a ...any) {
		if verbose {
			_, _ = fmt.Fprintf(stderr, "[verbose] "+format+"\\n", a...)
		}
	}
	vlog("Comparing modules %s and %s", oldPath, newPath)
	vlog("cached repository dirs: %v", gitops.CachedRepositoryDirs())
	if oldPath == "" || newPath == "" {
		_, _ = fmt.Fprintln(stderr, "Error: Both --old and --new must be specified for module comparison")
		return 2
	}
	if analyzeUpgradePath && (oldVersion == "" || newVersion == "") {
		_, _ = fmt.Fprintln(stderr, "Error: --upgrade-path requires --old-version and --new-version")
		return 2
	}
	if analyzeUpgradePath && semverutil.Compare(oldVersion, newVersion) >= 0 {
		_, _ = fmt.Fprintln(stderr, "Error: --upgrade-path requires --new-version to be greater than --old-version")
		return 2
	}
	if analyzeUpgradePath && (format == "sarif") {
		_, _ = fmt.Fprintln(stderr, "Error: --upgrade-path supports text, markdown, and json formats")
		return 2
	}

	var cleanupDirs []string
	defer func() {
		for _, d := range cleanupDirs {
			_ = os.RemoveAll(d)
		}
	}()

	var (
		oldInfo   *ast.ModuleInfo
		newInfo   *ast.ModuleInfo
		actualOld = oldPath
		actualNew = newPath
		oldErr    string
		newErr    string
		cleanupMu sync.Mutex
	)

	// Check persistent cache first if versions are known (#127)
	if oldVersion != "" {
		if cached, ok := ast.CachedVersionModule(oldPath, oldVersion); ok {
			oldInfo = cached
		}
	}
	if newVersion != "" {
		if cached, ok := ast.CachedVersionModule(newPath, newVersion); ok {
			newInfo = cached
		}
	}

	var fetchWG sync.WaitGroup
	if oldInfo == nil {
		fetchWG.Add(1)
		go func() {
			defer fetchWG.Done()
			if registry.IsRegistrySource(oldPath) {
				tmpOld, err := mkdirTemp("", "tf_registry_old_*")
				if err != nil {
					oldErr = fmt.Sprintf("Error creating temp dir: %v", err)
					return
				}
				cleanupMu.Lock()
				cleanupDirs = append(cleanupDirs, tmpOld)
				cleanupMu.Unlock()
				client := registryClient(registryTimeout)
				ver := oldVersion
				if ver == "" {
					regCtx, cancel := registryContext(ctx, registryTimeout)
					ver, err = client.GetLatestVersion(regCtx, oldPath)
					cancel()
					if err != nil {
						oldErr = fmt.Sprintf("Error resolving the latest version of %s: %v", oldPath, err)
						return
					}
				}
				vlog("Downloading old module version %s@%s", oldPath, ver)
				regCtx, cancel := registryContext(ctx, registryTimeout)
				err = client.DownloadModule(regCtx, oldPath, ver, tmpOld)
				cancel()
				if err != nil {
					oldErr = fmt.Sprintf("Error checking out old version: %v", err)
					return
				}
				actualOld = tmpOld
				if sub := registry.SubmodulePath(oldPath); sub != "" {
					actualOld = filepath.Join(tmpOld, sub)
				}
			} else if isGitURL(oldPath) || (oldVersion != "" && isGitRepo(oldPath)) {
				vlog("Checking out old repository version %s from %s", oldVersion, oldPath)
				tmpOld, err := gitops.GlobalCache.GetOrExtract(oldPath, oldVersion, newCachedDir("tf_old_*"))
				if err != nil {
					oldErr = fmt.Sprintf("Error checking out old version: %v", err)
					return
				}
				actualOld = tmpOld
			}
		}()
	}

	if newInfo == nil {
		fetchWG.Add(1)
		go func() {
			defer fetchWG.Done()
			if registry.IsRegistrySource(newPath) {
				tmpNew, err := mkdirTemp("", "tf_registry_new_*")
				if err != nil {
					newErr = fmt.Sprintf("Error creating temp dir: %v", err)
					return
				}
				cleanupMu.Lock()
				cleanupDirs = append(cleanupDirs, tmpNew)
				cleanupMu.Unlock()
				client := registryClient(registryTimeout)
				ver := newVersion
				if ver == "" {
					regCtx, cancel := registryContext(ctx, registryTimeout)
					ver, err = client.GetLatestVersion(regCtx, newPath)
					cancel()
					if err != nil {
						newErr = fmt.Sprintf("Error resolving the latest version of %s: %v", newPath, err)
						return
					}
				}
				vlog("Downloading new module version %s@%s", newPath, ver)
				regCtx, cancel := registryContext(ctx, registryTimeout)
				err = client.DownloadModule(regCtx, newPath, ver, tmpNew)
				cancel()
				if err != nil {
					newErr = fmt.Sprintf("Error checking out new version: %v", err)
					return
				}
				actualNew = tmpNew
				if sub := registry.SubmodulePath(newPath); sub != "" {
					actualNew = filepath.Join(tmpNew, sub)
				}
			} else if isGitURL(newPath) || (newVersion != "" && isGitRepo(newPath)) {
				vlog("Checking out new repository version %s from %s", newVersion, newPath)
				tmpNew, err := gitops.GlobalCache.GetOrExtract(newPath, newVersion, newCachedDir("tf_new_*"))
				if err != nil {
					newErr = fmt.Sprintf("Error checking out new version: %v", err)
					return
				}
				actualNew = tmpNew
			}
		}()
	}
	fetchWG.Wait()

	if oldErr != "" {
		_, _ = fmt.Fprintln(stderr, oldErr)
		return 1
	}
	if newErr != "" {
		_, _ = fmt.Fprintln(stderr, newErr)
		return 1
	}

	var inspectDirs []string
	if oldInfo == nil {
		inspectDirs = append(inspectDirs, actualOld)
	}
	if newInfo == nil {
		inspectDirs = append(inspectDirs, actualNew)
	}
	if len(inspectDirs) > 0 {
		vlog("Inspecting modules in parallel: %s", strings.Join(inspectDirs, " and "))
		modules, err := ast.InspectModulesParallel(ctx, inspectDirs, len(inspectDirs))
		if err != nil {
			if strings.Contains(err.Error(), actualOld) {
				_, _ = fmt.Fprintf(stderr, "Error comparing modules: inspecting old module %s: %v\n", actualOld, err)
			} else {
				_, _ = fmt.Fprintf(stderr, "Error comparing modules: inspecting new module %s: %v\n", actualNew, err)
			}
			return 1
		}
		idx := 0
		if oldInfo == nil {
			oldInfo = modules[idx]
			idx++
			if oldVersion != "" {
				ast.CacheVersionModule(oldPath, oldVersion, oldInfo)
			}
		}
		if newInfo == nil {
			newInfo = modules[idx]
			if newVersion != "" {
				ast.CacheVersionModule(newPath, newVersion, newInfo)
			}
		}
	}

	if moduleGraphPath != "" && newInfo != nil {
		graphData := modulegraph.RenderDOT(modulegraph.Build(newInfo))
		if err := os.WriteFile(filepath.Clean(moduleGraphPath), []byte(graphData), 0644); err != nil { // #nosec G306 -- module graph report intended readable
			_, _ = fmt.Fprintf(stderr, "Error writing module graph: %v\n", err)
			return 1
		}
	}

	if topologicalOrderPath != "" && newInfo != nil {
		order, err := modulegraph.TopologicalOrder(modulegraph.Build(newInfo))
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "Error computing topological order: %v\n", err)
			return 1
		}
		var content strings.Builder
		for _, node := range order {
			content.WriteString(node)
			content.WriteByte('\n')
		}
		if topologicalOrderPath == "-" {
			_, _ = fmt.Fprint(stdout, content.String())
		} else {
			if err := os.WriteFile(filepath.Clean(topologicalOrderPath), []byte(content.String()), 0644); err != nil { // #nosec G306 -- report intended readable
				_, _ = fmt.Fprintf(stderr, "Error writing topological order: %v\n", err)
				return 1
			}
		}
	}

	if checkRecreation && dynamicRegistry == nil {
		dynamicRegistry, _ = recreation.AutoDiscoverSchemas(newInfo, ast.GetPersistentCacheDir())
	}

	if streamDiff {
		var streamReport *diff.DiffReport
		if err := writeStreamedOutput(outputFile, stdout, func(w io.Writer) error {
			enc := json.NewEncoder(w)
			for ev := range diff.CompareStreamContext(ctx, oldInfo, newInfo, oldVersion, newVersion, dynamicRegistry) {
				if ev.Kind == diff.DiffStreamDone {
					streamReport = ev.Report
				}
				if err := enc.Encode(ev); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			_, _ = fmt.Fprintf(stderr, "Error writing output: %v\n", err)
			return 1
		}
		if enforceExit1 && streamReport != nil && !streamReport.CanSafelyUpdate {
			return 1
		}
		return 0
	}

	vlog("Comparing modules: %s -> %s", oldVersion, newVersion)
	diffReport := diff.Compare(oldInfo, newInfo, oldVersion, newVersion, dynamicRegistry)
	// Identify the compared module by the source the user asked for, so reports and SARIF
	// artifact locations name the module instead of a temporary extraction directory.
	comparedSource := comparisonSource(newPath, oldPath)
	if comparedSource != "" {
		diffReport.ModuleName = comparedSource
	}
	if analyzeUpgradePath {
		vlog("Analyzing upgrade path between %s and %s", oldVersion, newVersion)
		pathReport, err := analyzeUpgradePathVersions(ctx, registryTimeout, oldPath, newPath, oldVersion, newVersion, oldInfo, newInfo, dynamicRegistry)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "Error analyzing upgrade path: %v\n", err)
			return 1
		}
		if comparedSource != "" {
			for _, step := range pathReport.Steps {
				if step.Diff != nil {
					step.Diff.ModuleName = comparedSource
				}
			}
		}
		if policyConfig != nil {
			for _, step := range pathReport.Steps {
				pathReport.PolicyViolations = append(pathReport.PolicyViolations, policy.Evaluate(policyConfig, policy.Input{
					BreakingChanges: step.Diff.TotalBreaking,
					Warnings:        step.Diff.TotalWarnings,
					IsDowngrade:     step.Diff.IsDowngrade,
					BumpType:        string(step.Diff.BumpType),
					Report:          step.Diff,
				})...)
			}
		}
		if regoPolicy != nil {
			for _, step := range pathReport.Steps {
				pathReport.PolicyViolations = append(pathReport.PolicyViolations, policy.EvaluateRego(regoPolicy, policy.Input{
					BreakingChanges: step.Diff.TotalBreaking,
					Warnings:        step.Diff.TotalWarnings,
					IsDowngrade:     step.Diff.IsDowngrade,
					BumpType:        string(step.Diff.BumpType),
					Report:          step.Diff,
				})...)
			}
		}
		var content string
		switch format {
		case "json":
			content = string(pathReport.RenderJSON())
		case "markdown":
			content = pathReport.RenderMarkdown()
		default:
			content = pathReport.RenderText()
		}
		if err := writeOutput(outputFile, content, stdout); err != nil {
			_, _ = fmt.Fprintf(stderr, "Error writing output: %v\n", err)
			return 1
		}
		breaking := 0
		for _, step := range pathReport.Steps {
			if step.Diff != nil {
				breaking += step.Diff.TotalBreaking
			}
		}
		notifyHazardWebhooks(comparedSource, pathReport.Recommendation, &diff.DiffReport{TotalBreaking: breaking}, !pathReport.CanSafelyUpdateAll, stderr)
		if (enforceExit1 && !pathReport.CanSafelyUpdateAll) || len(pathReport.PolicyViolations) > 0 {
			return 1
		}
		return 0
	}
	if policyConfig != nil || regoPolicy != nil {
		input := policy.Input{
			BreakingChanges: diffReport.TotalBreaking,
			Warnings:        diffReport.TotalWarnings,
			IsDowngrade:     diffReport.IsDowngrade,
			BumpType:        string(diffReport.BumpType),
			Report:          diffReport,
		}
		if policyConfig != nil {
			diffReport.PolicyViolations = append(diffReport.PolicyViolations, policy.Evaluate(policyConfig, input)...)
		}
		if regoPolicy != nil {
			diffReport.PolicyViolations = append(diffReport.PolicyViolations, policy.EvaluateRego(regoPolicy, input)...)
		}
	}

	findings := report.Findings{
		AddressShifts: diffReport.AddressShifts,
	}
	if len(findings.AddressShifts) == 0 && oldInfo != nil && newInfo != nil {
		findings.AddressShifts = ast.DetectAddressShifts(oldInfo, newInfo)
	}
	if checkRecreation {
		findings.RecreationHazards = recreation.AnalyzeHazardsWithRegistry(diffReport, dynamicRegistry)
	}
	if svgBefore != "" {
		data, _ := visualize.RenderBefore(oldInfo, visualize.Options{Title: "Before"})
		if err := os.WriteFile(filepath.Clean(svgBefore), data, 0600); err != nil {
			_, _ = fmt.Fprintf(stderr, "Error writing SVG: %v\n", err)
			return 1
		}
	}
	if svgAfter != "" {
		data, _ := visualize.RenderAfter(newInfo, visualize.Options{Title: "After"})
		if err := os.WriteFile(filepath.Clean(svgAfter), data, 0600); err != nil {
			_, _ = fmt.Fprintf(stderr, "Error writing SVG: %v\n", err)
			return 1
		}
	}
	if svgTransition != "" {
		data, _ := visualize.RenderTransition(oldInfo, newInfo, diffReport.AddressShifts, visualize.Options{Title: "Transition"})
		if err := os.WriteFile(filepath.Clean(svgTransition), data, 0600); err != nil {
			_, _ = fmt.Fprintf(stderr, "Error writing SVG: %v\n", err)
			return 1
		}
	}

	if err := writeDiffReport(outputFile, format, diffReport, findings, stdout); err != nil {
		_, _ = fmt.Fprintf(stderr, "Error writing output: %v\n", err)
		return 1
	}

	notifyHazardWebhooks(diffReport.ModuleName, diffReport.Summary, diffReport, !diffReport.CanSafelyUpdate, stderr)

	if (enforceExit1 && !diffReport.CanSafelyUpdate) || len(diffReport.PolicyViolations) > 0 {
		return 1
	}
	return 0
}

// writeStreamedOutput writes a report through render, streaming directly to the destination and
// surfacing render errors instead of silently emitting a truncated document.
func writeStreamedOutput(outputFile string, stdout io.Writer, render func(io.Writer) error) error {
	if outputFile == "" {
		return render(stdout)
	}
	// #nosec G302 -- report output is intended to be readable by downstream CI tooling
	f, err := os.OpenFile(filepath.Clean(outputFile), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0644)
	if err != nil {
		return err
	}
	if err := render(f); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// writeWrapperReport renders a wrapper audit, streaming SARIF directly and buffering the formats
// that concatenate multiple human-readable sections.
func writeWrapperReport(outputFile, format string, res *wrapper.WrapperCompatibilityReport, findings report.Findings, stdout io.Writer) error {
	if format != "sarif" {
		return writeOutput(outputFile, renderWrapperOutput(format, res, findings), stdout)
	}
	return writeStreamedOutput(outputFile, stdout, func(w io.Writer) error {
		return report.RenderWrapperSARIFTo(w, res, findings)
	})
}

// writeDiffReport renders a direct comparison, streaming every supported format to the
// destination rather than building the whole document in memory.
func writeDiffReport(outputFile, format string, diffReport *diff.DiffReport, findings report.Findings, stdout io.Writer) error {
	return writeStreamedOutput(outputFile, stdout, func(w io.Writer) error {
		switch format {
		case "text":
			return report.RenderTextTo(w, diffReport, findings)
		case "markdown":
			return report.RenderMarkdownTo(w, diffReport, findings)
		case "json":
			return report.RenderJSONTo(w, diffReport, findings)
		case "sarif":
			return report.RenderSARIFTo(w, diffReport, findings)
		default:
			return fmt.Errorf("unsupported output format %q", format)
		}
	})
}

// renderWrapperOutput renders a wrapper audit, including the optional recreation hazards and
// downstream consumer scan, in the requested format. Machine-readable formats stay single valid
// documents instead of concatenating a second report onto the first.
func renderWrapperOutput(format string, res *wrapper.WrapperCompatibilityReport, findings report.Findings) string {
	switch format {
	case "json":
		return string(report.RenderWrapperJSON(res, findings))
	case "sarif":
		return string(report.RenderWrapperSARIF(res, findings))
	case "markdown":
		out := report.RenderWrapperMarkdown(res)
		if len(findings.RecreationHazards) > 0 {
			out += recreation.FormatHazardsMarkdown(findings.RecreationHazards)
		}
		if findings.BlastRadius != nil {
			out += "\n" + findings.BlastRadius.RenderMarkdown()
		}
		if findings.Taint != nil {
			out += "\n" + report.FormatTaintMarkdown(findings.Taint)
		}
		if findings.GoldenPlan != nil {
			out += "\n" + recreation.FormatGoldenPlanMarkdown(findings.GoldenPlan)
		}
		return out
	default:
		return report.RenderWrapperText(res, findings)
	}
}

// comparisonSource returns the user facing identifier of the compared module source.
func comparisonSource(newPath, oldPath string) string {
	if trimmed := strings.TrimSpace(newPath); trimmed != "" {
		return trimmed
	}
	return strings.TrimSpace(oldPath)
}

func analyzeUpgradePathVersions(ctx context.Context, registryTimeout time.Duration, source, newSource, oldVersion, newVersion string, oldInfo, newInfo *ast.ModuleInfo, hazardLookups ...ast.HazardLookup) (*planner.UpgradePathReport, error) {
	if (registry.IsRegistrySource(source) || isGitURL(source) || isGitRepo(source)) && source != newSource {
		return nil, fmt.Errorf("intermediate version analysis requires --old and --new to use the same source")
	}
	regCtx, cancel := registryContext(ctx, registryTimeout)
	defer cancel()
	versions, err := planner.NewUpgradePlanner(registryClient(registryTimeout)).PlanUpgrade(regCtx, source, oldVersion, newVersion)
	if err != nil {
		return nil, err
	}
	snapshots := make([]planner.VersionSnapshot, len(versions))
	var intermediateIndices []int

	for i, version := range versions {
		switch {
		case semverutil.Compare(version, oldVersion) == 0:
			snapshots[i] = planner.VersionSnapshot{Version: version, Module: oldInfo}
		case semverutil.Compare(version, newVersion) == 0:
			snapshots[i] = planner.VersionSnapshot{Version: version, Module: newInfo}
		default:
			if cached, ok := ast.CachedVersionModule(source, version); ok {
				snapshots[i] = planner.VersionSnapshot{Version: version, Module: cached}
				continue
			}
			intermediateIndices = append(intermediateIndices, i)
		}
	}

	if len(intermediateIndices) > 0 {
		intermediateDirs := make([]string, len(intermediateIndices))
		var cleanupMu sync.Mutex
		var cleanupDirs []string
		defer func() {
			for _, d := range cleanupDirs {
				_ = os.RemoveAll(d)
			}
		}()

		workers := min(8, runtime.GOMAXPROCS(0))
		sem := make(chan struct{}, workers)
		var wg sync.WaitGroup
		var firstErr error
		var errOnce sync.Once

		for idx, origIdx := range intermediateIndices {
			ver := versions[origIdx]
			wg.Add(1)
			go func(slot int, v string) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				dir, cleanupDir, err := resolveModuleVersionDir(regCtx, registryTimeout, source, v)
				if err != nil {
					errOnce.Do(func() {
						firstErr = fmt.Errorf("retrieve intermediate version %s: %w", v, err)
					})
					return
				}
				if cleanupDir != "" {
					cleanupMu.Lock()
					cleanupDirs = append(cleanupDirs, cleanupDir)
					cleanupMu.Unlock()
				}
				intermediateDirs[slot] = dir
			}(idx, ver)
		}
		wg.Wait()
		if firstErr != nil {
			return nil, firstErr
		}

		inspected, err := inspectModulesParallel(ctx, intermediateDirs, workers)
		if err != nil {
			for idx, dir := range intermediateDirs {
				if strings.Contains(err.Error(), dir) {
					origIdx := intermediateIndices[idx]
					return nil, fmt.Errorf("inspect intermediate version %s: %w", versions[origIdx], err)
				}
			}
			return nil, fmt.Errorf("inspect intermediate versions: %w", err)
		}
		for idx, mod := range inspected {
			origIdx := intermediateIndices[idx]
			snapshots[origIdx] = planner.VersionSnapshot{Version: versions[origIdx], Module: mod}
			ast.CacheVersionModule(source, versions[origIdx], mod)
		}
	}

	return planner.AnalyzeUpgradePath(snapshots, hazardLookups...)
}

func resolveModuleVersionDir(ctx context.Context, registryTimeout time.Duration, source, version string) (string, string, error) {
	if registry.IsRegistrySource(source) {
		directory, err := mkdirTemp("", "tfastdiff_upgrade_step_*")
		if err != nil {
			return "", "", fmt.Errorf("create temporary module directory: %w", err)
		}
		regCtx, cancel := registryContext(ctx, registryTimeout)
		defer cancel()
		if err := registryClient(registryTimeout).DownloadModule(regCtx, source, version, directory); err != nil {
			_ = os.RemoveAll(directory)
			return "", "", fmt.Errorf("download registry module %s@%s: %w", source, version, err)
		}
		// Registry sources may address a module inside the archive with `//subdir`;
		// intermediate versions must honour it just like wrapper and compare modes.
		// Return the root temp directory separately so cleanup removes the entire archive root.
		return filepath.Join(directory, registry.SubmodulePath(source)), directory, nil
	}
	if isGitURL(source) || isGitRepo(source) {
		directory, err := gitops.GlobalCache.GetOrExtract(source, version, newCachedDir("tfastdiff_upgrade_step_*"))
		if err != nil {
			return "", "", fmt.Errorf("checkout repository version %s: %w", version, err)
		}
		return directory, "", nil
	}
	return "", "", fmt.Errorf("cannot retrieve intermediate version %s from a non-versioned local directory", version)
}

// newCachedDir builds the directory factory handed to the shared repository cache so that
// temporary directory creation stays under the CLI's own (injectable) mkdirTemp seam.
func newCachedDir(pattern string) gitops.DirFactory {
	return func() (string, error) {
		return mkdirTemp("", pattern)
	}
}

// isGitURL reports whether path is a remote VCS source. The predicate lives in gitops so the CLI,
// the planner and the clone path all agree on what counts as a git source.
func isGitURL(path string) bool {
	return gitops.IsGitURL(path)
}

func isGitRepo(path string) bool {
	fi, err := os.Stat(path)
	if err != nil || !fi.IsDir() {
		return false
	}
	_, err = os.Stat(path + "/.git")
	return err == nil
}

func writeOutput(outputFile, content string, stdout io.Writer) error {
	if outputFile != "" {
		// #nosec G306 -- reports are intended to be readable by downstream CI tooling
		return os.WriteFile(filepath.Clean(outputFile), []byte(content), 0644)
	}
	_, err := fmt.Fprint(stdout, content)
	return err
}

func runEncryptCommand(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("encrypt", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var password, output string
	fs.StringVar(&password, "password", "", "Password used to derive the encryption key")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if password == "" {
		_, _ = fmt.Fprintln(stderr, "Error: --password is required")
		return 2
	}
	if fs.NArg() < 1 {
		_, _ = fmt.Fprintln(stderr, "Usage: tfastdiff encrypt --password <pw> <input> [output]")
		return 2
	}
	input := fs.Arg(0)
	if fs.NArg() > 1 {
		output = fs.Arg(1)
	}
	data, err := os.ReadFile(filepath.Clean(input))
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error reading input %s: %v\n", input, err)
		return 1
	}
	blob, _ := encryption.Encrypt(data, password)
	if output != "" {
		if err := os.WriteFile(filepath.Clean(output), blob, 0600); err != nil { // #nosec G703 -- output path is operator-supplied
			_, _ = fmt.Fprintf(stderr, "Error writing output %s: %v\n", output, err)
			return 1
		}
		return 0
	}
	if _, err := stdout.Write(blob); err != nil {
		_, _ = fmt.Fprintf(stderr, "Error writing output: %v\n", err)
		return 1
	}
	return 0
}

func runDecryptCommand(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("decrypt", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var password, output string
	fs.StringVar(&password, "password", "", "Password used to derive the encryption key")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if password == "" {
		_, _ = fmt.Fprintln(stderr, "Error: --password is required")
		return 2
	}
	if fs.NArg() < 1 {
		_, _ = fmt.Fprintln(stderr, "Usage: tfastdiff decrypt --password <pw> <input> [output]")
		return 2
	}
	input := fs.Arg(0)
	if fs.NArg() > 1 {
		output = fs.Arg(1)
	}
	data, err := os.ReadFile(filepath.Clean(input))
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error reading input %s: %v\n", input, err)
		return 1
	}
	plain, err := encryption.Decrypt(data, password)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error decrypting: %v\n", err)
		return 1
	}
	if output != "" {
		if err := os.WriteFile(filepath.Clean(output), plain, 0600); err != nil { // #nosec G703 -- output path is operator-supplied
			_, _ = fmt.Fprintf(stderr, "Error writing output %s: %v\n", output, err)
			return 1
		}
		return 0
	}
	if _, err := stdout.Write(plain); err != nil {
		_, _ = fmt.Fprintf(stderr, "Error writing output: %v\n", err)
		return 1
	}
	return 0
}

func acquireRunLock(path string, timeout time.Duration, stderr io.Writer) (*lock.Lock, bool) {
	var (
		held *lock.Lock
		err  error
	)
	if timeout <= 0 {
		held, err = lock.Acquire(path)
	} else {
		held, err = lock.AcquireWithTimeout(path, timeout)
	}
	if err != nil {
		if info, infoErr := lock.ReadInfo(path); infoErr == nil {
			_, _ = fmt.Fprintf(stderr, "Error acquiring lock: %v (held by pid %d on %s)\n", err, info.PID, info.Host)
		} else {
			_, _ = fmt.Fprintf(stderr, "Error acquiring lock: %v\n", err)
		}
		return nil, false
	}
	return held, true
}

func runDriftCommand(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("drift", flag.ContinueOnError)
	fs.SetOutput(stderr)
	statePath := fs.String("state", "", "Path to a recorded baseline state snapshot JSON")
	livePath := fs.String("live", "", "Path to a recorded live state snapshot JSON")
	saveLivePath := fs.String("save-live", "", "Optional path to save the validated live snapshot JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	if *statePath != "" || *livePath != "" {
		if *statePath == "" || *livePath == "" {
			_, _ = fmt.Fprintln(stderr, "Error: --state and --live must both be provided")
			return 2
		}
		baseline, err := drift.LoadSnapshot(*statePath)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		live, err := drift.LoadSnapshot(*livePath)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		if *saveLivePath != "" {
			if err := drift.SaveSnapshot(*saveLivePath, live); err != nil {
				_, _ = fmt.Fprintf(stderr, "Error saving live snapshot: %v\n", err)
				return 1
			}
		}
		report := drift.CompareSnapshots(baseline, live)
		enc, _ := json.MarshalIndent(report, "", "  ")
		_, _ = fmt.Fprintln(stdout, string(enc))
		if report.HasDrift {
			return 1
		}
		return 0
	}

	// This legacy mode compares stored golden baselines with themselves. It is retained for
	// repository health checks, but it cannot detect state-vs-live drift; point callers at the
	// --state/--live mode when they need a real comparison.
	_, _ = fmt.Fprintln(stderr, "Note: golden baseline mode compares stored baselines with themselves; use --state and --live for recorded state-vs-live drift detection")

	var reports []*goldentest.DriftReport
	for _, spec := range goldentest.MultiCloudCatalog() {
		goldenPath := spec.GoldenBaselinePath
		if !filepath.IsAbs(goldenPath) {
			if root := repoRoot(); root != "" {
				goldenPath = filepath.Join(root, goldenPath)
			}
		}
		goldenBytes, err := os.ReadFile(filepath.Clean(goldenPath))
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "Error reading golden baseline %s: %v\n", goldenPath, err)
			return 1
		}
		report, err := goldentest.DetectDrift(spec, goldenBytes, goldenPath)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "Error detecting drift for %s: %v\n", spec.ID, err)
			return 1
		}
		reports = append(reports, report)
	}
	payload, _ := goldentest.GenerateDriftIssuePayload(reports)
	_, _ = fmt.Fprint(stdout, payload)
	return 0
}

func runCrossplaneCommand(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("crossplane", flag.ContinueOnError)
	fs.SetOutput(stderr)
	savePath := fs.String("save", "", "Optional path to save the parsed new composition YAML")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	pos := fs.Args()
	if len(pos) < 2 {
		_, _ = fmt.Fprintln(stderr, "Usage: tfastdiff crossplane [--save <out.yaml>] <old-composition.yaml> <new-composition.yaml>")
		return 2
	}
	oldComp, err := crossplane.Load(pos[0])
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error loading old composition: %v\n", err)
		return 1
	}
	newComp, err := crossplane.Load(pos[1])
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error loading new composition: %v\n", err)
		return 1
	}
	if *savePath != "" {
		if err := crossplane.Save(*savePath, newComp); err != nil {
			_, _ = fmt.Fprintf(stderr, "Error saving composition: %v\n", err)
			return 1
		}
	}
	result := crossplane.Compare(oldComp, newComp)
	enc, _ := json.MarshalIndent(result, "", "  ")
	_, _ = fmt.Fprintln(stdout, string(enc))
	if result.HasDrift {
		return 1
	}
	return 0
}

func runClaimCommand(args []string, stdout, stderr io.Writer) int {
	if len(args) < 2 {
		_, _ = fmt.Fprintln(stderr, "Usage: tfastdiff claim <old-claim.yaml> <new-claim.yaml>")
		return 2
	}
	oldClaim, err := crossplane.LoadClaim(args[0])
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error loading old claim: %v\n", err)
		return 1
	}
	newClaim, err := crossplane.LoadClaim(args[1])
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error loading new claim: %v\n", err)
		return 1
	}
	result := crossplane.CompareClaims(oldClaim, newClaim)
	enc, _ := json.MarshalIndent(result, "", "  ")
	_, _ = fmt.Fprintln(stdout, string(enc))
	if result.HasDrift {
		return 1
	}
	return 0
}

func runListVersionsCommand(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("list-versions", flag.ContinueOnError)
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() < 1 {
		_, _ = fmt.Fprintln(stderr, "Usage: tfastdiff list-versions <git-repo-dir>")
		return 2
	}
	repo, err := git.PlainOpen(fs.Arg(0))
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error opening repository %s: %v\n", fs.Arg(0), err)
		return 1
	}
	tags, _ := gitops.ListSemverTags(repo)
	for _, tag := range tags {
		_, _ = fmt.Fprintln(stdout, tag)
	}
	return 0
}

func repoRoot() string {
	dir, err := os.Getwd()
	if err != nil {
		return ""
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return ""
}

// notifyHazardWebhooks sends one notification per configured URL whenever an analysis
// path found hazardous changes. Every path that computes a diff report calls this so a
// caller cannot miss a notification just because it used --fix, --fix-preview, or
// --upgrade-path.
func notifyHazardWebhooks(moduleName, summary string, report *diff.DiffReport, unsafe bool, stderr io.Writer) {
	if len(activeWebhookURLs) == 0 {
		return
	}
	breaking := 0
	if report != nil {
		breaking = report.TotalBreaking
	}
	if breaking == 0 && !unsafe {
		return
	}
	payload := webhook.Payload{ModuleName: moduleName, TotalBreaking: breaking, Summary: summary}
	for _, url := range activeWebhookURLs {
		if err := webhook.Notify(url, payload); err != nil {
			_, _ = fmt.Fprintf(stderr, "Webhook notification failed: %v\n", err)
		}
	}
}

func runPostHooks(code int, commands []string, stdout, stderr io.Writer) int {
	if len(commands) == 0 {
		return code
	}
	hooksList := make([]hooks.Hook, 0, len(commands))
	for _, c := range commands {
		hooksList = append(hooksList, hooks.Hook{Name: c, Command: "sh", Args: []string{"-c", c}, Phase: "post-analysis"})
	}
	if err := hooks.RunPhase(hooksList, "post-analysis", stdout, stderr); err != nil {
		_, _ = fmt.Fprintf(stderr, "Error running post-hook: %v\n", err)
		// A failing post-hook must not mask the analysis verdict (e.g. turn a breaking
		// change into a generic hook failure). Only use 1 when analysis itself succeeded.
		if code != 0 {
			return code
		}
		return 1
	}
	return code
}
