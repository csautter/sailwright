// Command sailwright-gateway is the host-side gateway that lets an agent in a
// local process or devcontainer drive a pinned sailwright binary over MCP. See docs/agent-gateway.md.
//
// The name follows the sailwright extension contract (sailwright-<name> on PATH), but
// the gateway runs standalone and does not depend on the extension interface.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/csautter/dev-alchemy/internal/gateway"
	"github.com/csautter/dev-alchemy/internal/gateway/client"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if err := newRootCommand().Execute(); err != nil {
		os.Exit(1)
	}
}

type serveFlags struct {
	stateDir     string
	configPath   string
	binary       string
	binarySHA256 string
	listen       string
	noApprovals  bool
	bypass       bool
	follow       bool
	liveLines    int
	// liveLinesSet is true when --live-lines was given on the command line.
	liveLinesSet bool
}

func newRootCommand() *cobra.Command {
	var stateDir string
	root := &cobra.Command{
		Use:           "sailwright-gateway",
		Short:         "Host-side MCP gateway that lets agents drive a pinned sailwright binary",
		SilenceUsage:  true,
		SilenceErrors: false,
		Version:       version,
	}
	root.PersistentFlags().StringVar(&stateDir, "state-dir", "", "Gateway state directory (default: <user config dir>/sailwright-gateway)")

	root.AddCommand(newVMCommand())
	root.AddCommand(newServeCommand(&stateDir), newTokenCommand(&stateDir), newCleanCommand(&stateDir), newWorkspaceCommand(&stateDir), newConnectCommand())
	return root
}

func resolveStateDir(flagValue string) (string, error) {
	if flagValue != "" {
		return flagValue, nil
	}
	return gateway.DefaultStateDir()
}

func newServeCommand(stateDir *string) *cobra.Command {
	flags := serveFlags{}
	command := &cobra.Command{
		Use:   "serve",
		Short: "Pin a sailwright binary and serve the MCP gateway in the foreground",
		Long: `Pins the given sailwright binary, then serves MCP over HTTP.

Run it in a foreground terminal: requests outside the safe set are shown there and
need "approve <id>" from you. Agents cannot approve their own requests.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if flags.liveLines > maxLiveLines {
				return fmt.Errorf("--live-lines must be at most %d, got %d", maxLiveLines, flags.liveLines)
			}
			flags.stateDir = *stateDir
			flags.liveLinesSet = cmd.Flags().Changed("live-lines")
			return runServe(cmd.Context(), flags)
		},
	}
	command.Flags().StringVar(&flags.configPath, "config", "", "Config file (default: <state-dir>/gateway.yaml if present)")
	command.Flags().StringVar(&flags.binary, "binary", "", "sailwright binary to pin (overrides the config)")
	command.Flags().StringVar(&flags.binarySHA256, "binary-sha256", "", "Expected SHA-256 of the binary; skips the interactive confirmation")
	command.Flags().StringVar(&flags.listen, "listen", "", "Listen address, an IP literal with port, or \"off\" (default 127.0.0.1:7391; off on Linux)")
	command.Flags().BoolVar(&flags.noApprovals, "no-approvals", false, "Disable the approval console; only the safe set is available")
	command.Flags().BoolVar(&flags.bypass, "bypass-approvals", false, "DANGEROUS, disposable test hosts only: approve every request and VM access automatically and pin the binary without asking")
	command.MarkFlagsMutuallyExclusive("no-approvals", "bypass-approvals")
	command.Flags().BoolVar(&flags.follow, "follow", false, "Mirror job output to this terminal (approval prompts still appear)")
	command.Flags().IntVar(&flags.liveLines, "live-lines", defaultLiveLines, fmt.Sprintf("Show the last N lines (at most %d) of the running job at the bottom of this terminal; 0 turns it off", maxLiveLines))
	return command
}

const (
	defaultLiveLines = 8
	// maxLiveLines keeps a mistyped value from filling the terminal; the region
	// is also cut to the terminal height when it is drawn.
	maxLiveLines = 100
)

// newLiveConsole returns the terminal with a live job tail, or nil when it is off or
// stdout cannot redraw in place (not a terminal, or no VT support). Close the
// console, then call restore before the process exits.
func newLiveConsole(flags serveFlags) (live *gateway.LiveConsole, restore func()) {
	fd := int(os.Stdout.Fd()) // #nosec G115 -- file descriptors fit in int.
	show, restore, reason := liveTailState(flags,
		func() bool { return term.IsTerminal(fd) },
		func() (func(), bool) { return gateway.EnableVirtualTerminal(os.Stdout) })
	if !show {
		if reason != "" && flags.liveLinesSet {
			fmt.Printf("note: --live-lines is ignored: %s\n", reason)
		}
		return nil, restore
	}
	return gateway.NewLiveConsole(os.Stdout, flags.liveLines, gateway.TerminalSize(fd)), restore
}

// liveTailState decides whether the live job tail is shown. reason says why not,
// unless the tail is turned off with --live-lines 0.
func liveTailState(flags serveFlags, isTerminal func() bool, enableVT func() (restore func(), ok bool)) (show bool, restore func(), reason string) {
	restore = func() {}
	switch {
	case flags.liveLines <= 0:
		return false, restore, ""
	case flags.follow:
		return false, restore, "--follow mirrors all job output instead"
	case !isTerminal():
		return false, restore, "stdout is not a terminal"
	}
	restore, ok := enableVT()
	if !ok {
		return false, restore, "the terminal cannot process VT sequences"
	}
	return true, restore, ""
}

func newTokenCommand(stateDir *string) *cobra.Command {
	var rotate bool
	command := &cobra.Command{
		Use:   "token",
		Short: "Print the bearer token agents must send (creates one if missing)",
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, err := resolveStateDir(*stateDir)
			if err != nil {
				return err
			}
			var token string
			if rotate {
				token, err = gateway.RotateToken(dir)
			} else {
				token, err = gateway.LoadOrCreateToken(dir)
			}
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), token)
			return nil
		},
	}
	command.Flags().BoolVar(&rotate, "rotate", false, "Replace the token with a new random one")
	return command
}

// gatewayStillLoadingTargets asks gateway_info whether the startup refresh still
// runs. An older gateway without the field counts as ready. An error means the
// status is unknown; the connection itself was already confirmed.
func gatewayStillLoadingTargets(ctx context.Context, session *mcp.ClientSession) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "gateway_info"})
	if err != nil {
		return false, err
	}
	if result.IsError || result.StructuredContent == nil {
		return false, errors.New("gateway_info returned no status")
	}
	data, err := json.Marshal(result.StructuredContent)
	if err != nil {
		return false, err
	}
	// Only a recognizable gateway status counts: it names the gateway version, and
	// targets_loading is either omitted (false) or a real boolean.
	var info map[string]json.RawMessage
	if err := json.Unmarshal(data, &info); err != nil {
		return false, fmt.Errorf("gateway_info returned an unreadable status: %w", err)
	}
	var gatewayVersion string
	if raw, ok := info["gateway_version"]; !ok || json.Unmarshal(raw, &gatewayVersion) != nil || gatewayVersion == "" {
		return false, errors.New("gateway_info returned a status without gateway_version")
	}
	raw, ok := info["targets_loading"]
	if !ok {
		return false, nil
	}
	var loading bool
	if string(bytes.TrimSpace(raw)) == "null" || json.Unmarshal(raw, &loading) != nil {
		return false, fmt.Errorf("gateway_info returned an invalid targets_loading %s", raw)
	}
	return loading, nil
}

// errGatewayNotReady is returned by `connect --check --ready` while the gateway
// cannot serve VM tools yet; the reason is printed before it.
var errGatewayNotReady = errors.New("the gateway is not ready yet")

func newConnectCommand() *cobra.Command {
	var check, ready bool
	command := &cobra.Command{
		Use:   "connect",
		Short: "Bridge MCP over stdio to a gateway on this machine or a container host",
		Long: `Serves the gateway's tools over stdio so any agent harness can start it as an
MCP server. The gateway is found automatically:

  1. SAILWRIGHT_GATEWAY_URL (http://... or unix:///path/to/gateway.sock)
  2. the socket in SAILWRIGHT_GATEWAY_DIR (default /run/sailwright-gateway)
  3. ~/.sailwright-gateway when no mounted token is present

The selected directory supplies the socket and token. Container directories fall
back to http://host.docker.internal:7391/mcp; the local user directory falls back
to http://127.0.0.1:7391/mcp. SAILWRIGHT_GATEWAY_TOKEN overrides the file token.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if ready && !check {
				return errors.New("--ready only works together with --check")
			}
			endpoint, err := client.Discover(os.Getenv)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			if ctx == nil {
				ctx = context.Background()
			}
			if check {
				session, err := client.Connect(ctx, endpoint, &mcp.Implementation{Name: "sailwright-gateway-connect", Version: version})
				if err != nil {
					return err
				}
				defer session.Close()
				fmt.Fprintf(cmd.OutOrStdout(), "connected to %s (%s)\n", endpoint, endpoint.Source)
				switch loading, err := gatewayStillLoadingTargets(ctx, session); {
				case err != nil:
					fmt.Fprintf(cmd.OutOrStdout(), "note: could not read the gateway status, so it may still be loading targets: %v\n", err)
					if ready {
						return errGatewayNotReady
					}
				case loading:
					fmt.Fprintln(cmd.OutOrStdout(), "the gateway is still starting: it is loading targets from the pinned binary, VM tools ask to retry until that is done")
					if ready {
						return errGatewayNotReady
					}
				}
				return nil
			}
			bridge := &client.Bridge{Endpoint: endpoint, Version: version}
			return bridge.Run(ctx, &mcp.StdioTransport{})
		},
	}
	command.Flags().BoolVar(&check, "check", false, "Only test the connection and print where the gateway was found")
	command.Flags().BoolVar(&ready, "ready", false, "With --check, also fail while the gateway is still loading its targets or its status cannot be read (for scripts that wait for a usable gateway)")
	return command
}

func runServe(parent context.Context, flags serveFlags) error {
	if parent == nil {
		parent = context.Background()
	}
	cfg, err := loadConfig(flags.stateDir, flags.configPath, func(cfg *gateway.Config) {
		if flags.binary != "" {
			cfg.Binary = flags.binary
		}
		if flags.binarySHA256 != "" {
			cfg.BinarySHA256 = flags.binarySHA256
		}
		if flags.listen != "" {
			cfg.Listen = flags.listen
		}
	})
	if err != nil {
		return err
	}
	if legacy := cfg.LegacyDataDir(); legacy != "" {
		fmt.Printf("note: %s is no longer used (data dir is now %s); remove it to free disk space\n", legacy, cfg.DataDir)
	}

	token, err := gateway.LoadOrCreateToken(cfg.StateDir)
	if err != nil {
		return err
	}

	stdin := bufio.NewReader(os.Stdin)
	interactive := term.IsTerminal(int(os.Stdin.Fd())) // #nosec G115 -- file descriptors fit in int.

	pinned, err := gateway.PinBinary(cfg.Binary, cfg.StateDir, cfg.BinarySHA256)
	if err != nil {
		return err
	}
	if cfg.BinarySHA256 == "" && flags.bypass {
		fmt.Printf("pinning %s (sha256 %s) without confirmation (--bypass-approvals)\n", pinned.Source, pinned.SHA256)
	} else if cfg.BinarySHA256 == "" {
		if !interactive {
			return errors.New("cannot confirm the binary without a terminal; pass --binary-sha256")
		}
		confirmed, err := gateway.ConfirmPin(pinned, stdin, os.Stdout)
		if err != nil {
			return err
		}
		if !confirmed {
			return errors.New("binary not pinned")
		}
	}

	dirs := gateway.NewManagedDirs(cfg)
	if err := dirs.Ensure(); err != nil {
		return err
	}
	// The installed CLI is probed without passthrough secrets; it is not the pinned copy.
	installedEnv := gateway.BuildChildEnv(dirs, nil, os.Getenv)
	if err := gateway.CheckCompatibility(parent, pinned, dirs, gateway.BuildChildEnv(dirs, cfg.EnvPassthrough, os.Getenv), installedEnv, cfg.StateIsolation == "shared", os.Stdout); err != nil {
		return err
	}
	if cfg.SharedCacheDir != "" {
		fmt.Println("warning: shared_cache_dir is deprecated; state_isolation: shared reuses the CLI cache without it")
	}
	if cfg.LegacyIsolation {
		fmt.Printf("note: keeping isolated VM state in %s from an older gateway; set state_isolation: shared to share VMs and caches with the CLI after destroying those VMs\n", filepath.Join(cfg.DataDir, "app"))
	}
	note, err := gateway.IsolatedOwnershipNotice(cfg)
	if err != nil {
		return err
	}
	if note != "" {
		fmt.Println(note)
	}
	if cfg.StateIsolation == "shared" {
		old := filepath.Join(cfg.DataDir, "app")
		marker := filepath.Join(cfg.StateDir, ".shared-data-notice")
		if _, err := os.Stat(old); err == nil {
			if _, err := os.Stat(marker); os.IsNotExist(err) {
				fmt.Printf("note: %s is no longer used (including its extracted project/ directory); after destroying old VMs remove it to free space, or set state_isolation: isolated to keep using it\n", old)
				if err := os.WriteFile(marker, []byte("shown\n"), 0o600); err != nil {
					return err
				}
			}
		}
	}
	// From here on, every terminal write goes through out, so the live job tail at the
	// bottom of the terminal can be redrawn in place.
	var out io.Writer = os.Stdout
	var liveTail gateway.LiveTail
	var hold func(bool)
	live, restoreTerminal := newLiveConsole(flags)
	defer restoreTerminal()
	if live != nil {
		defer live.Close()
		out, liveTail, hold = live, live, live.Hold
	}
	var approver gateway.Approver = gateway.DisabledApprover{}
	switch {
	case flags.noApprovals:
	case flags.bypass:
		approver = gateway.AutoApprover{Out: out}
	case !interactive:
		fmt.Println("stdin is not a terminal: the approval console is disabled, only the safe set is available")
	default:
		console := gateway.NewConsoleApprover(stdin, out, cfg.ApprovalTTLValue).
			HideInputWith(gateway.TerminalInputHider(int(os.Stdin.Fd()))) // #nosec G115 -- file descriptors fit in int.
		if hold != nil {
			console.WithPromptHook(hold)
		}
		approver = console
	}

	// The shutdown question is read by the approval console when it runs, so the two
	// never compete for stdin.
	var confirmer gateway.Confirmer
	if console, ok := approver.(*gateway.ConsoleApprover); ok {
		confirmer = console
	} else if interactive {
		confirmer = gateway.LineConfirmer{In: stdin, Out: out}
	}

	g, err := gateway.New(gateway.Options{
		Config:       cfg,
		Pinned:       pinned,
		Token:        token,
		Approver:     approver,
		Console:      out,
		Version:      version,
		FollowOutput: flags.follow,
		LiveTail:     liveTail,
	})
	if err != nil {
		return err
	}
	closed := false
	defer func() {
		if !closed {
			_ = g.Close()
		}
	}()

	// Signals stay captured until runServe returns, so a second Ctrl+C while jobs are
	// cancelled does not leave their process trees behind.
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	var interrupted atomic.Bool
	go func() {
		select {
		case sig := <-signals:
			interrupted.Store(sig == os.Interrupt)
			cancel()
		case <-ctx.Done():
		}
	}()

	// The CLI listings take several seconds (about ten on Hyper-V hosts), so the
	// gateway listens right away. The refresh is marked pending before Listen, so
	// every early request sees the startup state: target tools return a retryable
	// error, tunnels wait, and gateway_info reports targets_loading with a partial
	// catalog.
	fmt.Fprintln(out, "loading targets from the pinned binary; VM tools ask to retry until they are loaded")
	g.LoadTargetsInBackground()

	// Bind before printing the banner so a failed bind is not reported as listening.
	listeners, err := g.Listen()
	if err != nil {
		return err
	}
	defer listeners.Close()
	printBanner(cfg, pinned, listeners.SocketPath, listeners.ViewURL, approver)
	if flags.bypass {
		fmt.Fprintln(out, "WARNING: --bypass-approvals is set: every request and VM access is approved automatically. Use it only on disposable test hosts.")
	}
	serveErr := g.ServeListeners(ctx, listeners)
	listeners.Close()
	closed = true
	_ = g.Close()
	if serveErr == nil && interrupted.Load() && confirmer != nil {
		offerClean(cfg, confirmer, signals)
	}
	return serveErr
}

// loadConfig loads and resolves the gateway config; override runs before Resolve.
func loadConfig(stateDirFlag string, configPath string, override func(*gateway.Config)) (gateway.Config, error) {
	stateDir, err := resolveStateDir(stateDirFlag)
	if err != nil {
		return gateway.Config{}, err
	}
	cfg, err := gateway.LoadConfig(stateDir, configPath)
	if err != nil {
		return gateway.Config{}, err
	}
	if override != nil {
		override(&cfg)
	}
	// An explicit --state-dir keeps everything below it, so instances do not share data.
	if stateDirFlag == "" && cfg.DataDir == "" {
		if cfg.DataDir, err = gateway.DefaultDataDir(); err != nil {
			return gateway.Config{}, err
		}
	}
	if err := cfg.Resolve(); err != nil {
		return gateway.Config{}, err
	}
	return cfg, nil
}

// offerClean asks after a Ctrl+C shutdown whether to delete a large gateway cache.
// Another Ctrl+C, before or during the question, exits and keeps the cache.
func offerClean(cfg gateway.Config, confirmer gateway.Confirmer, signals <-chan os.Signal) {
	threshold := cfg.CleanPromptThreshold()
	if threshold == 0 {
		return
	}
	select {
	case <-signals:
		return
	default:
	}
	usage, err := gateway.MeasureCache(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cannot measure the gateway cache: %v\n", err)
		return
	}
	if usage.Total < threshold {
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-signals:
			cancel()
		case <-ctx.Done():
		}
	}()
	fmt.Println()
	if !confirmer.Confirm(ctx, usage.CleanQuestion()) {
		fmt.Println("cache kept (\"sailwright-gateway clean\" deletes it later)")
		return
	}
	if err := clearCache(cfg, usage); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
}

func clearCache(cfg gateway.Config, usage gateway.CacheUsage) error {
	if err := gateway.ClearCache(cfg); err != nil {
		return fmt.Errorf("the cache was only partly deleted: %w", err)
	}
	fmt.Printf("deleted %s of cache\n", gateway.FormatGB(usage.Total))
	return nil
}

func newCleanCommand(stateDir *string) *cobra.Command {
	var configPath string
	var yes bool
	command := &cobra.Command{
		Use:   "clean",
		Short: "Delete the gateway's download and build cache",
		Long: `Deletes the contents of the gateway's cache and Packer cache below its data dir.
Created VMs, their Vagrant and libvirt state and a shared_cache_dir are not touched.
The gateway must be stopped.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := loadConfig(*stateDir, configPath, nil)
			if err != nil {
				return err
			}
			lock, err := gateway.AcquireStateLock(cfg.StateDir)
			if err != nil {
				return fmt.Errorf("%w; stop it before cleaning", err)
			}
			defer lock.Release()
			if cfg.ListenAddr.IsValid() {
				if conn, err := net.DialTimeout("tcp", cfg.ListenAddr.String(), time.Second); err == nil {
					_ = conn.Close()
					return fmt.Errorf("a gateway is listening on %s; stop it before cleaning", cfg.ListenAddr)
				}
			}
			if socket := filepath.Join(cfg.AgentDir, gateway.AgentSocketName); cfg.AgentDir != "" {
				if conn, err := net.DialTimeout("unix", socket, time.Second); err == nil {
					_ = conn.Close()
					return fmt.Errorf("a gateway is listening on %s; stop it before cleaning", socket)
				}
			}
			usage, err := gateway.MeasureCache(cfg)
			if err != nil {
				return err
			}
			if usage.Total == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "the gateway cache is empty")
				return nil
			}
			if !yes {
				if !term.IsTerminal(int(os.Stdin.Fd())) { // #nosec G115 -- file descriptors fit in int.
					return errors.New("cannot ask without a terminal; pass --yes")
				}
				ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
				defer stop()
				confirmer := gateway.LineConfirmer{In: bufio.NewReader(os.Stdin), Out: cmd.OutOrStdout()}
				if !confirmer.Confirm(ctx, usage.CleanQuestion()) {
					fmt.Fprintln(cmd.OutOrStdout(), "cache kept")
					return nil
				}
			}
			return clearCache(cfg, usage)
		},
	}
	command.Flags().StringVar(&configPath, "config", "", "Config file (default: <state-dir>/gateway.yaml if present)")
	command.Flags().BoolVar(&yes, "yes", false, "Delete without asking")
	return command
}

func printBanner(cfg gateway.Config, pinned gateway.PinnedBinary, socketPath string, viewURL string, approver gateway.Approver) {
	writeBanner(os.Stdout, cfg, pinned, socketPath, viewURL, approver)
}

func bannerApprovalState(approver gateway.Approver) string {
	switch {
	case approver == nil || !approver.Enabled():
		return "disabled (safe set only)"
	case isAutoApprover(approver):
		return "BYPASSED (--bypass-approvals approves everything automatically)"
	default:
		return "enabled on this terminal"
	}
}

func isAutoApprover(approver gateway.Approver) bool {
	switch approver.(type) {
	case gateway.AutoApprover, *gateway.AutoApprover:
		return true
	}
	return false
}

func writeBanner(out io.Writer, cfg gateway.Config, pinned gateway.PinnedBinary, socketPath string, viewURL string, approver gateway.Approver) {
	approvalState := bannerApprovalState(approver)
	socket := "not available on this OS (use TCP)"
	if socketPath != "" {
		socket = socketPath
	}
	tcpURL := "TCP off (agent socket only; set listen: to enable)"
	if cfg.ListenAddr.IsValid() {
		tcpURL = fmt.Sprintf("http://%s/mcp", cfg.ListenAddr)
	}
	liveView := "off"
	if viewURL != "" {
		liveView = viewURL + "  (build console, open in a browser on this host)"
	}
	fmt.Fprintf(out, `
sailwright-gateway %s
  listening:  %s
  socket:     %s
  agent dir:  %s  (mount read-only into the devcontainer at /run/sailwright-gateway)
  binary:     %s (sha256 %s)
  data dir:   %s
  approvals:  %s
  live view:  %s
  token file: %s
  audit log:  %s

Agents on this machine or in the configured devcontainer connect with: sailwright-gateway connect
Press Ctrl+C to stop.
`, version, tcpURL, socket, cfg.AgentDir, pinned.Source, pinned.SHA256, cfg.DataDir, approvalState, liveView,
		gateway.TokenPath(cfg.StateDir), cfg.StateDir+string(os.PathSeparator)+"audit.jsonl")
}
