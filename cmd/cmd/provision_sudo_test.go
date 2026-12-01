package cmd

import (
	"bytes"
	"io"
	"os"
	"runtime"
	"strings"
	"testing"

	alchemy_build "github.com/csautter/dev-alchemy/pkg/build"
	alchemy_provision "github.com/csautter/dev-alchemy/pkg/provision"
)

// TestMain keeps tests independent of the user running them and of the
// developer's controlling terminal: tests run as "root" unless they say otherwise.
func TestMain(m *testing.M) {
	isRootUser = func() bool { return true }
	hasControllingTerminal = func() bool { return true }
	ownsTerminalForeground = func() bool { return true }
	os.Exit(m.Run())
}

// isolateAnsibleBecomeEnv clears inherited credentials for one test.
func isolateAnsibleBecomeEnv(t *testing.T) {
	t.Helper()
	for _, name := range ansibleBecomeCredentialEnv {
		t.Setenv(name, "")
	}
}

// useRootUser sets whether the process counts as root for one test.
func useRootUser(t *testing.T, root bool) {
	t.Helper()
	previous := isRootUser
	isRootUser = func() bool { return root }
	t.Cleanup(func() { isRootUser = previous })
}

// useControllingTerminal sets whether the process has a usable controlling terminal.
func useControllingTerminal(t *testing.T, available bool) {
	t.Helper()
	previous := hasControllingTerminal
	hasControllingTerminal = func() bool { return available }
	t.Cleanup(func() { hasControllingTerminal = previous })
}

// useTerminalForeground sets whether the process group owns the terminal foreground.
func useTerminalForeground(t *testing.T, foreground bool) {
	t.Helper()
	previous := ownsTerminalForeground
	ownsTerminalForeground = func() bool { return foreground }
	t.Cleanup(func() { ownsTerminalForeground = previous })
}

func TestResolveLocalBecomePassword(t *testing.T) {
	noTerminal := []string{"interactive terminal", "--become-password-file", "--no-ask-become-pass"}
	missing := []string{"--become-password-file", "ANSIBLE_BECOME_PASSWORD_FILE", "ANSIBLE_BECOME_PASS", "--no-ask-become-pass", "-K", "approve-sudo"}
	tests := []struct {
		name  string
		args  []string
		ask   bool // -K on the Sailwright command line
		noAsk bool
		env   string // credential variable set to a non-empty value
		root  bool
		// wantAsk applies to interactive runs; non-interactive runs never ask.
		wantAsk      bool
		wantErr      []string // both modes
		wantNoTTYErr []string // non-interactive only
	}{
		{name: "root", root: true},
		{name: "root with other args", args: []string{"--diff"}, root: true},
		{name: "password file token", args: []string{"--become-password-file", "/p"}},
		{name: "pass file token", args: []string{"--become-pass-file", "/p"}},
		{name: "password file env", env: "ANSIBLE_BECOME_PASSWORD_FILE"},
		{name: "become pass env", env: "ANSIBLE_BECOME_PASS"},
		{name: "sudo pass env", env: "ANSIBLE_SUDO_PASS"},
		{name: "opt-out", noAsk: true},
		{name: "-K wrapper", ask: true, wantAsk: true, wantNoTTYErr: noTerminal},
		{name: "-K wrapper as root", ask: true, root: true, wantAsk: true, wantNoTTYErr: noTerminal},
		{name: "-K token", args: []string{"-K"}, wantNoTTYErr: noTerminal},
		{name: "--ask-become-pass token", args: []string{"--diff", "--ask-become-pass"}, wantNoTTYErr: noTerminal},
		{name: "-K on both sides is passed once", args: []string{"-K"}, ask: true, wantNoTTYErr: noTerminal},
		{name: "-K with password file token", args: []string{"--become-password-file", "/p"}, ask: true, wantErr: []string{"use one of them"}},
		{name: "-K token with password file token", args: []string{"-K", "--become-pass-file", "/p"}, wantErr: []string{"use one of them"}},
		// An inline spelling is ordinary passthrough, not one of the four tokens.
		{name: "-K token with inline password file", args: []string{"-K", "--become-pass-file=/p"}, wantNoTTYErr: noTerminal},
		{name: "-K with password file env", ask: true, env: "ANSIBLE_BECOME_PASSWORD_FILE", wantErr: []string{"use one of them"}},
		{name: "opt-out with -K", ask: true, noAsk: true, wantErr: []string{"--no-ask-become-pass cannot be combined"}},
		{name: "opt-out with -K token", args: []string{"-K"}, noAsk: true, wantErr: []string{"--no-ask-become-pass cannot be combined"}},
		{name: "no credential", wantAsk: true, wantNoTTYErr: missing},
		// Nothing else after -- is parsed; these stay the default case.
		{name: "short cluster is not parsed", args: []string{"-vK"}, wantAsk: true, wantNoTTYErr: missing},
		{name: "abbreviation is not parsed", args: []string{"--ask-become"}, wantAsk: true, wantNoTTYErr: missing},
		{name: "inspection mode is not parsed", args: []string{"--list-tasks"}, wantAsk: true, wantNoTTYErr: missing},
		{name: "inline password file is not parsed", args: []string{"--become-password-file=/p"}, wantAsk: true, wantNoTTYErr: missing},
		{name: "inline pass file is not parsed", args: []string{"--become-pass-file=/p"}, wantAsk: true, wantNoTTYErr: missing},
	}
	for _, tt := range tests {
		for _, interactive := range []bool{true, false} {
			name := tt.name + map[bool]string{true: "/terminal", false: "/no terminal"}[interactive]
			t.Run(name, func(t *testing.T) {
				isolateAnsibleBecomeEnv(t)
				if tt.env != "" {
					t.Setenv(tt.env, "/secret")
				}
				useRootUser(t, tt.root)
				decision, err := resolveLocalBecomePassword(becomeDecisionInput{
					extraArgs:       tt.args,
					askBecomePass:   tt.ask,
					noAskBecomePass: tt.noAsk,
					interactive:     interactive,
				})
				wantErr := tt.wantErr
				if !interactive && wantErr == nil {
					wantErr = tt.wantNoTTYErr
				}
				if len(wantErr) > 0 {
					if err == nil {
						t.Fatalf("expected an error, got %+v", decision)
					}
					for _, want := range wantErr {
						if !strings.Contains(err.Error(), want) {
							t.Fatalf("error %q lacks %q", err, want)
						}
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if decision.ask != (tt.wantAsk && interactive) || !strings.HasPrefix(decision.reason, "sudo password: ") {
					t.Fatalf("got %+v, want ask=%t", decision, tt.wantAsk && interactive)
				}
			})
		}
	}
}

// sudoRun is the result of runLocalSudoProvision.
type sudoRun struct {
	options                alchemy_provision.ProvisionOptions
	ran                    bool
	diagnosticsBeforeStart string
	err                    error
}

// runLocalSudoProvision runs `sailwright <args>` through cobra against a stubbed
// local host. Without a terminal, stdin is /dev/null as for gateway jobs.
func runLocalSudoProvision(t *testing.T, hostOs alchemy_build.HostOsType, terminal bool, args ...string) sudoRun {
	t.Helper()
	restoreAskBecomePassState(t)
	previousYes := assumeYes
	t.Cleanup(func() { assumeYes = previousYes })
	askBecomePass, noAskBecomePass, assumeYes = false, false, true
	currentHostLocalProvisionVirtualMachineFunc = func() (alchemy_build.VirtualMachineConfig, bool) {
		return alchemy_build.VirtualMachineConfig{OS: "local", Arch: "-", HostOs: hostOs, VirtualizationEngine: localProvisionVirtualizationEngine}, true
	}
	result := sudoRun{}
	var diagnostics bytes.Buffer
	runProvisionFunc = func(_ alchemy_build.VirtualMachineConfig, options alchemy_provision.ProvisionOptions) error {
		result.ran = true
		result.options = options
		result.diagnosticsBeforeStart = diagnostics.String()
		return nil
	}
	var stdin io.Reader = strings.NewReader("")
	if !terminal {
		devNull, err := os.Open(os.DevNull)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = devNull.Close() })
		stdin = devNull
	}
	rootCmd.SetArgs(args)
	rootCmd.SetIn(stdin)
	rootCmd.SetOut(io.Discard)
	rootCmd.SetErr(&diagnostics)
	result.err = rootCmd.Execute()
	return result
}

// TestProvisionLocalAsksForSudoPasswordWithoutK is the regression for "Premature
// end of stream waiting for become success": a non-root terminal run without a
// credential hands the password to Ansible for the whole run.
func TestProvisionLocalAsksForSudoPasswordWithoutK(t *testing.T) {
	isolateAnsibleBecomeEnv(t)
	useRootUser(t, false)
	run := runLocalSudoProvision(t, alchemy_build.HostOsLinux, true, "provision", "local")
	if run.err != nil || !run.ran || !run.options.AskBecomePass {
		t.Fatalf("expected an automatic prompt, got ran=%t ask=%t err=%v", run.ran, run.options.AskBecomePass, run.err)
	}
	if !strings.Contains(run.diagnosticsBeforeStart, "sudo password: asking for it") {
		t.Fatalf("expected the reason on stderr before Ansible starts, got %q", run.diagnosticsBeforeStart)
	}

	run = runLocalSudoProvision(t, alchemy_build.HostOsLinux, false, "provision", "local")
	if run.ran || run.err == nil || !strings.Contains(run.err.Error(), "approve-sudo") {
		t.Fatalf("expected an early stop without a terminal, got ran=%t err=%v", run.ran, run.err)
	}

	run = runLocalSudoProvision(t, alchemy_build.HostOsLinux, false, "provision", "local", "--no-ask-become-pass")
	if run.err != nil || !run.ran || run.options.AskBecomePass {
		t.Fatalf("expected --no-ask-become-pass to start Ansible without a prompt, got ran=%t ask=%t err=%v", run.ran, run.options.AskBecomePass, run.err)
	}
}

// TestProvisionLocalNeedsForegroundControllingTerminal: Ansible prompts on the
// controlling terminal, so terminal stdin without one, or in a background
// process group (where Ansible stops on SIGTTOU), cannot answer the sudo prompt.
func TestProvisionLocalNeedsForegroundControllingTerminal(t *testing.T) {
	isolateAnsibleBecomeEnv(t)
	useRootUser(t, false)
	for _, args := range [][]string{
		{"provision", "local"},
		{"provision", "local", "-K"},
		{"provision", "local", "--", "-K"},
	} {
		for _, missing := range []string{"controlling terminal", "foreground"} {
			t.Run(strings.Join(args[2:], " ")+"/without "+missing, func(t *testing.T) {
				useControllingTerminal(t, missing != "controlling terminal")
				useTerminalForeground(t, missing != "foreground")
				run := runLocalSudoProvision(t, alchemy_build.HostOsLinux, true, args...)
				if run.ran || run.err == nil || !strings.Contains(run.err.Error(), "--become-password-file <path>") {
					t.Fatalf("expected an early stop naming the password file, got ran=%t err=%v", run.ran, run.err)
				}

				useControllingTerminal(t, true)
				useTerminalForeground(t, true)
				run = runLocalSudoProvision(t, alchemy_build.HostOsLinux, true, args...)
				wantAsk := len(args) == 2 || args[2] == "-K"
				if run.err != nil || !run.ran || run.options.AskBecomePass != wantAsk {
					t.Fatalf("expected ran with ask=%t, got ran=%t ask=%t err=%v", wantAsk, run.ran, run.options.AskBecomePass, run.err)
				}
			})
		}
	}
}

func TestProvisionLocalWindowsRejectsBecomeFlags(t *testing.T) {
	isolateAnsibleBecomeEnv(t)
	useRootUser(t, false)
	for _, flag := range []string{"-K", "--no-ask-become-pass"} {
		run := runLocalSudoProvision(t, alchemy_build.HostOsWindows, true, "provision", "local", flag)
		if run.ran || run.err == nil || !strings.Contains(run.err.Error(), "not supported for local Windows provisioning") {
			t.Fatalf("%s: expected a Windows rejection, got ran=%t err=%v", flag, run.ran, run.err)
		}
	}
	run := runLocalSudoProvision(t, alchemy_build.HostOsWindows, false, "provision", "local")
	if run.err != nil || !run.ran || run.options.AskBecomePass || strings.Contains(run.diagnosticsBeforeStart, "sudo password") {
		t.Fatalf("expected Windows to skip the sudo decision, got ran=%t ask=%t err=%v", run.ran, run.options.AskBecomePass, run.err)
	}
}

// TestHasControllingTerminalDefault checks the real check without depending on
// the developer's terminal: it must agree with opening /dev/tty read-write.
func TestHasControllingTerminalDefault(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no /dev/tty on windows")
	}
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	want := err == nil
	if want {
		_ = tty.Close()
	}
	// TestMain replaced hasControllingTerminal; run the production default.
	if got := defaultHasControllingTerminal(); got != want {
		t.Fatalf("expected %t, got %t", want, got)
	}
}
