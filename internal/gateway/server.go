package gateway

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	infoTimeout        = defaultInfoTimeout
	shutdownTimeout    = 5 * time.Second
	readHeaderTimeout  = 10 * time.Second
	idleTimeout        = 2 * time.Minute
	maxHeaderBytes     = 64 << 10
	maxInfoOutputBytes = 1 << 20
	auditFileName      = "audit.jsonl"
)

// Options configures a Gateway.
type Options struct {
	Config   Config
	Pinned   PinnedBinary
	Token    string
	Approver Approver
	Console  io.Writer
	// FollowOutput mirrors job output to Console.
	FollowOutput bool
	// LiveTail shows the newest lines of the running job on the terminal; FollowOutput
	// takes precedence.
	LiveTail LiveTail
	Version  string
	Getenv   func(string) string
}

// Gateway wires policy, execution, jobs and the MCP server together.
type Gateway struct {
	instanceMu       sync.Mutex
	pendingInstances map[string]bool
	cfg              Config
	dirs             ManagedDirs
	pinned           PinnedBinary
	runner           *Runner
	catalog          *TargetCatalog
	jobs             *JobManager
	approver         Approver
	audit            *AuditLog
	redactor         *Redactor
	vmResolver       ManagedVMResolver
	ownership        *vmOwnership
	workspaces       *workspaceRegistry
	tunnelSlots      chan struct{}
	tunnelDial       func(context.Context, string, string) (net.Conn, error)
	token            string
	viewToken        string
	console          io.Writer
	version          string
	server           *mcp.Server

	backgroundMu     sync.Mutex
	background       sync.WaitGroup
	backgroundCtx    context.Context
	backgroundCancel context.CancelFunc
	closed           bool

	// targetsLoad.done is closed when the startup refresh of LoadTargetsInBackground
	// ends; nil when no background load was started (tests refresh synchronously).
	targetsLoad struct {
		sync.Mutex
		done chan struct{}
	}
	// tunnelStartupWait, when set (tests), runs when a tunnel starts waiting for
	// the startup refresh.
	tunnelStartupWait func()

	playbooksMu sync.RWMutex
	playbooks   []string
}

// New builds a gateway. The config must already be resolved.
func New(opts Options) (*Gateway, error) {
	cfg := opts.Config
	if opts.Getenv == nil {
		opts.Getenv = os.Getenv
	}
	if opts.Console == nil {
		opts.Console = io.Discard
	}
	if opts.Approver == nil {
		opts.Approver = DisabledApprover{}
	}
	if opts.Token == "" {
		return nil, errors.New("a bearer token is required")
	}

	if err := ensurePrivateDir(cfg.StateDir); err != nil {
		return nil, fmt.Errorf("create state dir: %w", err)
	}
	dirs := NewManagedDirs(cfg)
	if err := dirs.Ensure(); err != nil {
		return nil, fmt.Errorf("create managed dirs: %w", err)
	}
	// Frames of a previous run belong to jobs that no longer exist.
	if err := os.RemoveAll(dirs.Screens); err != nil {
		return nil, fmt.Errorf("clear screens dir: %w", err)
	}
	if err := ensurePrivateDir(dirs.Screens); err != nil {
		return nil, fmt.Errorf("create screens dir: %w", err)
	}
	if root := findGitRoot(cfg.StateDir); root != "" {
		return nil, fmt.Errorf("the gateway state dir %s is inside the git checkout %s; sailwright would use that checkout's playbooks. Choose a state dir outside any repository", cfg.StateDir, root)
	}

	// The live view has its own token, so neither token opens the other surface.
	viewToken, err := newViewToken()
	if err != nil {
		return nil, err
	}
	redactor := NewRedactor(append(PassthroughSecrets(cfg.EnvPassthrough, opts.Getenv), opts.Token, viewToken, defaultGuestPassword)...)
	audit, err := OpenAuditLog(filepath.Join(cfg.StateDir, auditFileName), redactor)
	if err != nil {
		return nil, err
	}

	g := &Gateway{
		cfg:       cfg,
		dirs:      dirs,
		pinned:    opts.Pinned,
		runner:    &Runner{Binary: opts.Pinned, Env: BuildChildEnv(dirs, cfg.EnvPassthrough, opts.Getenv)},
		catalog:   NewTargetCatalog(),
		approver:  opts.Approver,
		audit:     audit,
		redactor:  redactor,
		token:     opts.Token,
		viewToken: viewToken,
		console:   opts.Console,
		version:   opts.Version,
	}
	g.ownership, err = loadVMOwnership(cfg.GateForeignVMs, cfg.StateDir)
	if err != nil {
		return nil, err
	}
	g.workspaces, err = loadWorkspaceRegistry(cfg, opts.Console)
	if err != nil {
		return nil, err
	}
	g.tunnelSlots = make(chan struct{}, cfg.MaxTunnels)
	g.tunnelDial = (&net.Dialer{}).DialContext
	g.backgroundCtx, g.backgroundCancel = context.WithCancel(context.Background())
	g.vmResolver = &CLIManagedVMResolver{Context: g.backgroundCtx, Runner: g.runner, Work: dirs.Work, Redactor: redactor, Console: opts.Console}
	g.jobs = NewJobManager(JobManagerOptions{
		Runner:      g.runner,
		Approver:    g.approver,
		Audit:       audit,
		Redactor:    redactor,
		LogsDir:     dirs.Logs,
		StagingDir:  dirs.Staging,
		DataDir:     dirs.Cache,
		MinFreeGB:   cfg.MinFreeDiskGB,
		OutputLimit: cfg.OutputLimitBytes,
		BinarySHA:   opts.Pinned.SHA256,
		OnFinish:    g.refreshTargetsAsync,
		Console:     opts.Console,
		Follow:      followWriter(opts.FollowOutput, opts.Console),
		Live:        opts.LiveTail,
		CacheDir:    dirs.Cache,
		ScreensDir:  dirs.Screens,
		StuckAfter:  cfg.ScreenStuckAfterValue,
	})
	g.server = g.newMCPServer()
	return g, nil
}

// Close releases resources.
// Close cancels running jobs and background refreshes and waits for them, so no
// child process outlives the gateway.
func (g *Gateway) Close() error {
	g.backgroundMu.Lock()
	g.closed = true
	g.backgroundMu.Unlock()
	g.backgroundCancel()
	if resolver, ok := g.vmResolver.(io.Closer); ok {
		_ = resolver.Close()
	}
	g.jobs.CancelAll()
	g.jobs.WaitAll()
	g.background.Wait()
	return g.audit.Close()
}

// Jobs exposes the job manager (tests and shutdown).
func (g *Gateway) Jobs() *JobManager { return g.jobs }

// Handler returns the HTTP handler with all security checks applied.
func (g *Gateway) Handler() http.Handler {
	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return g.server }, &mcp.StreamableHTTPOptions{
		Stateless:    true,
		JSONResponse: true,
		// The security middleware checks Host against an explicit allowlist, which also
		// covers host.docker.internal; the SDK's localhost-only check would reject it.
		DisableLocalhostProtection: true,
		MaxRequestBodyBytes:        maxRequestBodyBytes,
	})
	return NewHTTPHandler(SecurityPolicy{
		Token:          g.token,
		SourcePrefixes: g.cfg.SourcePrefixes,
		AllowedHosts:   g.cfg.AllowedHosts,
		AllowedOrigins: g.cfg.AllowedOrigins,
		Audit:          g.audit,
	}, mcpHandler, http.HandlerFunc(g.serveTunnel))
}

// Serve opens all listeners and serves until ctx is cancelled.
func (g *Gateway) Serve(ctx context.Context) error {
	listeners, err := g.Listen()
	if err != nil {
		return err
	}
	defer listeners.Close()
	return g.ServeListeners(ctx, listeners)
}

// ServeListener serves on a single TCP listener (tests).
func (g *Gateway) ServeListener(ctx context.Context, listener net.Listener) error {
	return g.ServeListeners(ctx, &Listeners{TCP: listener})
}

// RefreshTargets asks the pinned binary for every `<command> list --json`.
// The individual commands are not audited; one event records the refresh.
func (g *Gateway) RefreshTargets(ctx context.Context) {
	sequence := g.catalog.beginRefresh()
	ctx, cancel := context.WithTimeout(ctx, infoTimeout)
	defer cancel()
	ctx = context.WithValue(ctx, quietInfoKey{}, true)
	// Give every listing the refresh deadline. A slow lifecycle listing should
	// leave the remaining commands time to populate the catalog.
	var listings sync.WaitGroup
	failures := make([]bool, len(listCommands))
	for i, command := range listCommands {
		listings.Go(func() {
			targets, err := g.listTargets(ctx, command)
			failures[i] = err != nil
			g.catalog.setRefresh(sequence, command, targets, err)
		})
	}
	listings.Wait()

	var failed []string
	for i, command := range listCommands {
		if failures[i] {
			failed = append(failed, command)
		}
	}
	g.refreshPlaybooks()
	event := AuditEvent{Event: "targets_refreshed", BinarySHA256: g.pinned.SHA256}
	if len(failed) > 0 {
		event.Error = fmt.Sprintf("%d of %d listings failed: %s", len(failed), len(listCommands), strings.Join(failed, ", "))
	}
	_ = g.audit.Record(event)
}

// LoadTargetsInBackground starts the first target refresh without waiting for it,
// so the gateway can listen at once. The CLI listings take several seconds, on
// Hyper-V hosts more than ten. Until this refresh ends, tool calls that resolve
// targets get a retryable error (refuseDuringStartupMiddleware), tunnels wait for
// it with their request (waitForTargets), and gateway_info reports
// targets_loading.
func (g *Gateway) LoadTargetsInBackground() {
	done := make(chan struct{})
	g.targetsLoad.Lock()
	g.targetsLoad.done = done
	g.targetsLoad.Unlock()

	g.backgroundMu.Lock()
	defer g.backgroundMu.Unlock()
	if g.closed {
		close(done)
		return
	}
	g.background.Add(1)
	go func() {
		defer g.background.Done()
		defer close(done)
		started := time.Now()
		g.RefreshTargets(g.backgroundCtx)
		if g.backgroundCtx.Err() != nil {
			return
		}
		message := fmt.Sprintf("targets loaded after %.1fs", time.Since(started).Seconds())
		if failed := len(g.catalog.Errors()); failed > 0 {
			message += fmt.Sprintf("; %d of %d listings failed (see gateway_info target_errors)", failed, len(listCommands))
		}
		fmt.Fprintln(g.console, message)
	}()
}

func (g *Gateway) targetsLoadDone() chan struct{} {
	g.targetsLoad.Lock()
	defer g.targetsLoad.Unlock()
	return g.targetsLoad.done
}

// TargetsLoading reports whether the startup refresh is still running.
func (g *Gateway) TargetsLoading() bool {
	done := g.targetsLoadDone()
	if done == nil {
		return false
	}
	select {
	case <-done:
		return false
	default:
		return true
	}
}

// waitForTargets blocks until the startup refresh has ended, so a tunnel opened
// right after the gateway started does not reject a target as "not listed".
// Only for requests whose ctx ends with the HTTP request: they cannot act after
// the client gave up.
func (g *Gateway) waitForTargets(ctx context.Context) error {
	done := g.targetsLoadDone()
	if done == nil {
		return nil
	}
	select {
	case <-done:
		// Both may be ready at once; select picks either, so a request that
		// already ended must not go on.
		if err := ctx.Err(); err != nil {
			return err
		}
		return nil
	case <-ctx.Done():
		return fmt.Errorf("the gateway is still loading targets from the pinned sailwright binary; retry in a few seconds: %w", ctx.Err())
	}
}

// namedDiscoveryFailedMarker is the CLI warning printed when provider
// enumeration of named VM instances fails but default rows are still listed.
const namedDiscoveryFailedMarker = "cannot discover named VM instances"

// quietInfoKey marks info commands whose audit line is replaced by a summary event.
type quietInfoKey struct{}

func (g *Gateway) refreshTargetsAsync() {
	g.backgroundMu.Lock()
	defer g.backgroundMu.Unlock()
	if g.closed {
		return
	}
	g.background.Add(1)
	go func() {
		defer g.background.Done()
		g.RefreshTargets(g.backgroundCtx)
	}()
}

func (g *Gateway) listTargets(ctx context.Context, command string) ([]Target, error) {
	listedAt := time.Now().UTC()
	output, code, err := g.runInfo(ctx, []string{command, "list", "--json"})
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, fmt.Errorf("`sailwright %s list --json` exited with %d: %s", command, code, errorSummary(output.text))
	}
	// The CLI still exits 0 with only default rows when named discovery fails.
	// Accepting that would erase known names and ownership; keep the last listing.
	if output.namedDiscoveryFailed {
		return nil, fmt.Errorf("`sailwright %s list --json` could not discover named VM instances; keeping the previous listing", command)
	}
	if output.truncated {
		return nil, fmt.Errorf("`sailwright %s list --json` exceeded the output limit", command)
	}
	targets, err := ParseTargetListing([]byte(output.text))
	if err != nil {
		return nil, err
	}
	if command == string(OpCreate) {
		checked := g.identifyUnlistedNamedVMs(ctx, targets, listedAt)
		if err := g.ownership.prune(checked, listedAt); err != nil {
			return nil, fmt.Errorf("reconcile VM ownership: %w", err)
		}
	}
	return targets, nil
}

type infoOutput struct {
	text                 string
	truncated            bool
	namedDiscoveryFailed bool
}

// runInfo runs a short, read-only command outside the job slot.
func (g *Gateway) runInfo(ctx context.Context, argv []string) (infoOutput, int, error) {
	ctx, cancel := context.WithTimeout(ctx, infoTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return infoOutput{}, -1, err
	}
	var buf limitedBuffer
	buf.limit = maxInfoOutputBytes
	var output infoOutput
	writer := newLineRedactingWriter(g.redactor, &buf)
	writer.observe = func(line string) {
		// Remember the warning before redaction can mask part of it, without
		// retaining or returning any of its unredacted text.
		output.namedDiscoveryFailed = output.namedDiscoveryFailed || strings.Contains(line, namedDiscoveryFailedMarker)
	}
	code, err := g.runner.Run(ctx, argv, g.dirs.Work, writer)
	_ = writer.Flush()
	if quiet, _ := ctx.Value(quietInfoKey{}).(bool); !quiet {
		_ = g.audit.Record(AuditEvent{Event: "info_command", Argv: argv, ExitCode: &code, BinarySHA256: g.pinned.SHA256})
	}
	output.text, output.truncated = buf.String(), buf.truncated
	return output, code, err
}

func (g *Gateway) refreshPlaybooks() {
	entries, err := os.ReadDir(g.dirs.PlaybookDir())
	var names []string
	if err == nil {
		for _, entry := range entries {
			name := strings.TrimSuffix(entry.Name(), ".yml")
			if entry.Type().IsRegular() && name != entry.Name() && playbookPattern.MatchString(name) {
				names = append(names, name)
			}
		}
	}
	sort.Strings(names)
	g.playbooksMu.Lock()
	g.playbooks = names
	g.playbooksMu.Unlock()
}

func (g *Gateway) grammar() GrammarContext {
	g.playbooksMu.RLock()
	defer g.playbooksMu.RUnlock()
	return GrammarContext{
		Catalog:       g.catalog,
		PlaybookDir:   g.dirs.PlaybookDir(),
		Playbooks:     append([]string(nil), g.playbooks...),
		PullAllowlist: g.cfg.PullAllowlist,
	}
}

// limitedBuffer keeps at most limit bytes and drops the rest.
type limitedBuffer struct {
	buffer    bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	kept := max(0, min(len(p), b.limit-b.buffer.Len()))
	if kept < len(p) {
		b.truncated = true
	}
	_, _ = b.buffer.Write(p[:kept])
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	return b.buffer.String()
}

// errorSummary returns the cobra "Error:" line of CLI output, or its last lines.
func errorSummary(output string) string {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	for _, line := range lines {
		if strings.HasPrefix(line, "Error: ") {
			return strings.TrimPrefix(line, "Error: ")
		}
	}
	if len(lines) > 3 {
		lines = lines[len(lines)-3:]
	}
	return strings.Join(lines, " | ")
}

func followWriter(enabled bool, console io.Writer) io.Writer {
	if !enabled {
		return nil
	}
	return console
}
