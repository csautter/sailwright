package cmd

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	alchemy_build "github.com/csautter/dev-alchemy/pkg/build"
	alchemy_provision "github.com/csautter/dev-alchemy/pkg/provision"
)

// TestMain keeps tests away from the real sudo and controlling terminal.
func TestMain(m *testing.M) {
	localBecome = localBecomeProbe{
		isRoot:           func() bool { return true },
		sudoPasswordless: func() bool { panic("tests must not run sudo") },
	}
	openProvisionTTY = func() (io.WriteCloser, error) { return nil, os.ErrNotExist }
	// A terminal on stdin counts as interactive unless a test removes the
	// controlling terminal; the developer's own terminal never matters.
	hasControllingTerminal = func() bool { return true }
	os.Exit(m.Run())
}

type fakeBecomeProbe struct {
	root, passwordless bool
	sudoCalls          int
}

func (f *fakeBecomeProbe) probe() localBecomeProbe {
	return localBecomeProbe{
		isRoot: func() bool { return f.root },
		sudoPasswordless: func() bool {
			f.sudoCalls++
			return f.passwordless
		},
	}
}

// isolateAnsibleBecomeEnv clears inherited credentials for one test.
func isolateAnsibleBecomeEnv(t *testing.T) {
	t.Helper()
	for _, name := range ansibleBecomeCredentialEnv {
		t.Setenv(name, "")
	}
}

func TestResolveLocalBecomePassword(t *testing.T) {
	tests := []struct {
		name        string
		in          becomeDecisionInput
		probe       fakeBecomeProbe
		wantAsk     bool
		wantErr     []string
		wantBasis   string
		wantWarning string
		wantSudo    int
	}{
		{name: "root", in: becomeDecisionInput{interactive: false}, probe: fakeBecomeProbe{root: true}, wantBasis: "running as root"},
		{name: "passwordless sudo", in: becomeDecisionInput{}, probe: fakeBecomeProbe{passwordless: true}, wantBasis: "passwordless", wantSudo: 1},
		{name: "password with terminal", in: becomeDecisionInput{interactive: true}, wantAsk: true, wantBasis: "as with -K", wantSudo: 1},
		{name: "password without terminal", in: becomeDecisionInput{}, wantErr: []string{"-K", "--ask-become-pass", "-- --become-password-file <path>", "ANSIBLE_BECOME_PASSWORD_FILE", "approve-sudo"}, wantSudo: 1},
		{name: "-K already set", in: becomeDecisionInput{askBecomePass: true, interactive: true}, wantAsk: true},
		{name: "password file after --", in: becomeDecisionInput{extraArgs: []string{"--become-password-file=/tmp/pw"}}, wantBasis: "--become-password-file"},
		// Explicit prompts still require an interactive terminal.
		{name: "-K after -- with terminal", in: becomeDecisionInput{extraArgs: []string{"-K"}, interactive: true}, wantBasis: "Ansible asks"},
		{name: "-K on both sides is passed once", in: becomeDecisionInput{extraArgs: []string{"--diff", "--ask-become-pass"}, askBecomePass: true, interactive: true}, wantBasis: "Ansible asks"},
		{name: "-K after -- without terminal", in: becomeDecisionInput{extraArgs: []string{"-K"}}, wantErr: []string{"-K", "--become-password-file <path>"}},
		{name: "-vK cluster without terminal", in: becomeDecisionInput{extraArgs: []string{"-vK"}}, wantErr: []string{"interactive terminal"}},
		{name: "K as a value is no prompt", in: becomeDecisionInput{extraArgs: []string{"-eK=1", "-t", "-K"}, interactive: true}, wantAsk: true, wantBasis: "as with -K", wantWarning: "WARNING"},
		// Check mode can still run tasks that require sudo.
		{name: "list tasks", in: becomeDecisionInput{extraArgs: []string{"--list-tasks"}}, wantBasis: "--list-tasks runs no tasks"},
		{name: "syntax check", in: becomeDecisionInput{extraArgs: []string{"--syntax-check"}}, wantBasis: "--syntax-check"},
		{name: "list hosts", in: becomeDecisionInput{extraArgs: []string{"--list-hosts"}}, wantBasis: "--list-hosts"},
		{name: "list tags", in: becomeDecisionInput{extraArgs: []string{"--list-tags"}}, wantBasis: "--list-tags"},
		{name: "check mode keeps detection", in: becomeDecisionInput{extraArgs: []string{"--check"}}, wantErr: []string{"no terminal"}, wantSudo: 1},
		// Redirects can change the recipient of the sudo password.
		{name: "custom inventory warns", in: becomeDecisionInput{inventoryPath: "inv.yml", interactive: true}, wantAsk: true, wantWarning: "--inventory-path can point the play at another host"},
		{name: "extra vars warn", in: becomeDecisionInput{extraArgs: []string{"-e", "ansible_host=10.0.0.5"}, interactive: true}, wantAsk: true, wantWarning: "args after --"},
		{name: "limit warns", in: becomeDecisionInput{extraArgs: []string{"--limit=other"}, interactive: true}, wantAsk: true, wantWarning: "receive the sudo password"},
		{name: "target-preserving args keep probe", in: becomeDecisionInput{extraArgs: []string{"--diff", "-vvC", "--tags", "debug", "--skip-tags=setup", "-tsample", "--start-at-task", "Hello", "--step", "-f", "2", "--forks=4"}, interactive: true}, wantAsk: true, wantSudo: 1},
		{name: "additional playbook warns", in: becomeDecisionInput{extraArgs: []string{"other.yml"}, interactive: true}, wantAsk: true, wantWarning: "args after --"},
		{name: "file with redirect", in: becomeDecisionInput{inventoryPath: "inv.yml", extraArgs: []string{"--become-password-file", "/tmp/pw", "-c", "ssh"}}, wantBasis: "supplied"},
		{name: "inspection with redirect", in: becomeDecisionInput{inventoryPath: "inv.yml", extraArgs: []string{"--list-tasks"}}, wantBasis: "runs no tasks"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			isolateAnsibleBecomeEnv(t)
			probe := tc.probe
			got, err := resolveLocalBecomePassword(tc.in, probe.probe())
			if len(tc.wantErr) > 0 {
				if err == nil {
					t.Fatal("expected an error")
				}
				for _, want := range tc.wantErr {
					if !strings.Contains(err.Error(), want) {
						t.Fatalf("error %q does not name %q", err, want)
					}
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if got.ask != tc.wantAsk {
				t.Fatalf("ask = %t, want %t", got.ask, tc.wantAsk)
			}
			if !strings.Contains(got.basis, tc.wantBasis) {
				t.Fatalf("basis %q does not contain %q", got.basis, tc.wantBasis)
			}
			if tc.wantWarning == "" && got.warning != "" {
				t.Fatalf("unexpected warning %q", got.warning)
			}
			if !strings.Contains(got.warning, tc.wantWarning) {
				t.Fatalf("warning %q does not contain %q", got.warning, tc.wantWarning)
			}
			if probe.sudoCalls != tc.wantSudo {
				t.Fatalf("sudo probed %d times, want %d", probe.sudoCalls, tc.wantSudo)
			}
		})
	}
}

// TestSudoIsPasswordlessProbe runs the real probe against a stand-in sudo on PATH.
func TestSudoIsPasswordlessProbe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("local Windows provisioning uses no sudo")
	}
	for _, tc := range []struct {
		name   string
		script string
		want   bool
	}{
		// A valid cached timestamp: only an invocation without -k passes.
		{"cached timestamp", `for a in "$@"; do [ "$a" = "-k" ] && exit 1; done; exit 0`, false},
		// NOPASSWD: ALL: every command passes without a password.
		{"broad NOPASSWD", `exit 0`, true},
		// NOPASSWD only for /usr/bin/true; a shell, as Ansible runs it, needs a password.
		{"command-specific NOPASSWD", `last=""; for a in "$@"; do case "$a" in -*) ;; *) last="$a"; break;; esac; done; case "$last" in true|/usr/bin/true|/bin/true) exit 0;; esac; exit 1`, false},
		{"sudo fails", `exit 1`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			logPath := filepath.Join(dir, "args")
			body := "#!/bin/sh\nprintf '%s\\n' \"$@\" > '" + logPath + "'\n" + tc.script + "\n"
			if err := os.WriteFile(filepath.Join(dir, "sudo"), []byte(body), 0o700); err != nil { // #nosec G306 -- test stand-in must be executable.
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			if got := sudoIsPasswordless(); got != tc.want {
				t.Fatalf("sudoIsPasswordless() = %t, want %t", got, tc.want)
			}
			args, err := os.ReadFile(logPath) // #nosec G304 -- test file.
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Fields(string(args)); strings.Join(got, " ") != "-k -n /bin/sh -c true" {
				t.Fatalf("probe ran sudo %q, want the shell Ansible escalates with", got)
			}
		})
	}
}

// useBecomeProbe replaces the detection probe for one test.
func useBecomeProbe(t *testing.T, probe localBecomeProbe) {
	t.Helper()
	previous := localBecome
	localBecome = probe
	t.Cleanup(func() { localBecome = previous })
}

// sudoRun is the result of runLocalSudoProvision.
type sudoRun struct {
	options                alchemy_provision.ProvisionOptions
	ran                    bool
	output                 string
	diagnostics            string
	diagnosticsBeforeStart string
	err                    error
}

// runLocalSudoProvision runs `sailwright <args>` through cobra against a stubbed
// local Linux host. Without a terminal, stdin is /dev/null as for gateway jobs.
func runLocalSudoProvision(t *testing.T, terminal bool, args ...string) sudoRun {
	t.Helper()
	restoreAskBecomePassState(t)
	previousRoles, previousInventory, previousCheck := selectedRoles, inventoryPath, check
	resetFlags := func() {
		for _, name := range []string{"role", "inventory-path", "check", "ask-become-pass"} {
			provisionCmd.Flags().Lookup(name).Changed = false
		}
	}
	t.Cleanup(func() {
		selectedRoles, inventoryPath, check = previousRoles, previousInventory, previousCheck
		resetFlags()
	})
	// Flag globals keep their values between Execute calls of one test.
	selectedRoles, inventoryPath, check, askBecomePass = nil, "", false, false
	resetFlags()
	currentHostLocalProvisionVirtualMachineFunc = linuxLocalProvisionVirtualMachine
	result := sudoRun{}
	var out, diagnostics bytes.Buffer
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
	rootCmd.SetOut(&out)
	rootCmd.SetErr(&diagnostics)
	result.err = rootCmd.Execute()
	result.output = out.String()
	result.diagnostics = diagnostics.String()
	return result
}

// usePlainRoleProject points the catalog at a project with a role that has only a
// debug task, next to default inventory group vars that enable become. Role YAML
// cannot show that this play escalates (for fact gathering).
func usePlainRoleProject(t *testing.T) {
	t.Helper()
	dirs := alchemy_build.GetDirectoriesInstance()
	previousDirs := *dirs
	t.Cleanup(func() { *dirs = previousDirs })
	root := t.TempDir()
	dirs.ProjectDir = root
	dirs.CacheDir = filepath.Join(root, "cache")
	dirs.ConfigDir = filepath.Join(root, "config")
	files := map[string]string{
		"roles/plain/tasks/main.yml":   "- name: Hello\n  ansible.builtin.debug:\n    msg: hello\n",
		"inventory/localhost.yaml":     "all:\n  hosts:\n    localhost:\n      ansible_connection: local\n",
		"inventory/group_vars/all.yml": "ansible_become: true\n",
		"playbooks/.keep":              "",
		"sources.yml":                  "{}\n",
	}
	for name, content := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("DEV_ALCHEMY_ROLE_SOURCES_CONFIG", filepath.Join(root, "sources.yml"))
}

// TestProvisionLocalPlainRoleStillDetectsSudo is the regression for a role without
// become markers whose run escalates through inventory group vars.
func TestProvisionLocalPlainRoleStillDetectsSudo(t *testing.T) {
	isolateAnsibleBecomeEnv(t)
	usePlainRoleProject(t)

	fake := &fakeBecomeProbe{}
	useBecomeProbe(t, fake.probe())
	run := runLocalSudoProvision(t, true, "provision", "local", "--role", "plain")
	if run.err != nil {
		t.Fatal(run.err)
	}
	if !run.ran || !run.options.AskBecomePass || fake.sudoCalls != 1 {
		t.Fatalf("expected an automatic prompt in a terminal, got ran=%t ask=%t sudo=%d", run.ran, run.options.AskBecomePass, fake.sudoCalls)
	}

	run = runLocalSudoProvision(t, false, "provision", "local", "--role", "plain")
	if run.err == nil || !strings.Contains(run.err.Error(), "-K") || !strings.Contains(run.err.Error(), "--become-password-file <path>") {
		t.Fatalf("expected an early abort naming -K and the password file, got: %v", run.err)
	}
	if run.ran {
		t.Fatal("Ansible must not start when the sudo password is missing")
	}
}

func TestProvisionLocalAsksForSudoPasswordWithoutK(t *testing.T) {
	isolateAnsibleBecomeEnv(t)
	fake := &fakeBecomeProbe{}
	useBecomeProbe(t, fake.probe())
	options, err := executeLocalLinuxProvision(t, "local")
	if err != nil {
		t.Fatal(err)
	}
	if !options.AskBecomePass {
		t.Fatal("expected the detection to set AskBecomePass in a terminal")
	}
}

func TestProvisionLocalPasswordFileSkipsDetection(t *testing.T) {
	isolateAnsibleBecomeEnv(t)
	fake := &fakeBecomeProbe{}
	useBecomeProbe(t, fake.probe())
	run := runLocalSudoProvision(t, false, "provision", "local", "--", "--become-password-file", "/tmp/pw")
	if run.err != nil {
		t.Fatal(run.err)
	}
	if !run.ran || run.options.AskBecomePass || fake.sudoCalls != 0 {
		t.Fatalf("expected Ansible without a prompt or sudo probe, got ran=%t ask=%t sudo=%d", run.ran, run.options.AskBecomePass, fake.sudoCalls)
	}
}

// TestProvisionLocalPassthroughPromptNeedsTerminal: -K after -- asks, it supplies nothing.
func TestProvisionLocalPassthroughPromptNeedsTerminal(t *testing.T) {
	isolateAnsibleBecomeEnv(t)
	for _, prompt := range []string{"-K", "--ask-become-pass", "-vK"} {
		fake := &fakeBecomeProbe{}
		useBecomeProbe(t, fake.probe())
		run := runLocalSudoProvision(t, false, "provision", "local", "--", prompt)
		if run.err == nil || !strings.Contains(run.err.Error(), "-K") || !strings.Contains(run.err.Error(), "--become-password-file <path>") {
			t.Fatalf("%s: expected an early abort naming -K and the password file, got: %v", prompt, run.err)
		}
		if run.ran || fake.sudoCalls != 0 {
			t.Fatalf("%s: expected no Ansible and no sudo probe, got ran=%t sudo=%d", prompt, run.ran, fake.sudoCalls)
		}

		// With a terminal, Ansible prompts itself; Sailwright adds no second prompt.
		run = runLocalSudoProvision(t, true, "provision", "local", "-K", "--", prompt)
		if run.err != nil {
			t.Fatal(run.err)
		}
		if !run.ran || run.options.AskBecomePass || fake.sudoCalls != 0 {
			t.Fatalf("%s: expected one prompt from Ansible and no probe, got ran=%t ask=%t sudo=%d", prompt, run.ran, run.options.AskBecomePass, fake.sudoCalls)
		}
	}
}

// TestProvisionLocalHonorsPasswordFileEnv: ANSIBLE_BECOME_PASSWORD_FILE reaches the
// child, so a job without a terminal runs and the file content stays unread.
func TestProvisionLocalHonorsPasswordFileEnv(t *testing.T) {
	isolateAnsibleBecomeEnv(t)
	secretFile := filepath.Join(t.TempDir(), "pw")
	if err := os.WriteFile(secretFile, []byte("s3cr3t-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANSIBLE_BECOME_PASSWORD_FILE", secretFile)
	fake := &fakeBecomeProbe{}
	useBecomeProbe(t, fake.probe())
	run := runLocalSudoProvision(t, false, "provision", "local")
	if run.err != nil {
		t.Fatal(run.err)
	}
	if !run.ran || run.options.AskBecomePass || fake.sudoCalls != 0 {
		t.Fatalf("expected Ansible without a prompt or sudo probe, got ran=%t ask=%t sudo=%d", run.ran, run.options.AskBecomePass, fake.sudoCalls)
	}
	if !strings.Contains(run.diagnostics, "ANSIBLE_BECOME_PASSWORD_FILE") {
		t.Fatal("expected a decision naming the password-file environment variable")
	}
	if strings.Contains(run.output+run.diagnostics, "s3cr3t") {
		t.Fatal("password-file contents appeared in the output")
	}
}

func TestProvisionLocalHonorsBecomePasswordEnv(t *testing.T) {
	for _, name := range []string{"ANSIBLE_BECOME_PASS", "ANSIBLE_SUDO_PASS"} {
		t.Run(name, func(t *testing.T) {
			isolateAnsibleBecomeEnv(t)
			const syntheticPassword = "test-only-become-credential"
			t.Setenv(name, syntheticPassword)
			fake := &fakeBecomeProbe{}
			useBecomeProbe(t, fake.probe())
			run := runLocalSudoProvision(t, false, "provision", "local")
			if run.err != nil || !run.ran || run.options.AskBecomePass || fake.sudoCalls != 0 {
				t.Fatal("expected detached provisioning to start without a prompt or probe")
			}
			if len(run.options.ExtraArgs) != 0 {
				t.Fatal("credential handling added unexpected Ansible arguments")
			}
			if strings.Contains(run.output+run.diagnostics, syntheticPassword) {
				t.Fatal("the credential appeared in the output")
			}
		})
	}
}

func TestProvisionLocalStopsWhenOnlyUnsupportedBecomePasswordEnvIsSet(t *testing.T) {
	isolateAnsibleBecomeEnv(t)
	const syntheticPassword = "test-only-become-credential"
	t.Setenv("ANSIBLE_BECOME_PASSWORD", syntheticPassword)
	fake := &fakeBecomeProbe{}
	useBecomeProbe(t, fake.probe())

	run := runLocalSudoProvision(t, false, "provision", "local")
	if run.err == nil || run.ran || fake.sudoCalls != 1 {
		t.Fatal("expected the detached run to stop early after checking sudo")
	}
	if strings.Contains(run.err.Error()+run.output+run.diagnostics, syntheticPassword) {
		t.Fatal("the credential appeared in diagnostics")
	}
	if !strings.Contains(run.err.Error(), "--become-password-file <path>") {
		t.Fatal("the error did not offer an explicit password file")
	}
}

func TestProvisionLocalRequiresExplicitPasswordFile(t *testing.T) {
	for _, source := range []string{"project ansible.cfg", "ANSIBLE_CONFIG override"} {
		t.Run(source, func(t *testing.T) {
			isolateAnsibleBecomeEnv(t)
			usePlainRoleProject(t)
			config := filepath.Join(alchemy_build.GetDirectoriesInstance().ProjectDir, "ansible.cfg")
			t.Setenv("ANSIBLE_CONFIG", "")
			if source == "ANSIBLE_CONFIG override" {
				config = filepath.Join(t.TempDir(), "custom.cfg")
				t.Setenv("ANSIBLE_CONFIG", config)
			}
			if err := os.WriteFile(config, []byte("[defaults]\nbecome_password_file = /run/secrets/pw\n"), 0o600); err != nil {
				t.Fatal(err)
			}

			fake := &fakeBecomeProbe{}
			useBecomeProbe(t, fake.probe())
			run := runLocalSudoProvision(t, false, "provision", "local", "--role", "plain")
			if run.ran || fake.sudoCalls != 1 || run.err == nil {
				t.Fatalf("expected an early stop after the sudo probe, got ran=%t sudo=%d err=%v", run.ran, fake.sudoCalls, run.err)
			}
			for _, hint := range []string{"ansible.cfg", "-- --become-password-file <path>", "ANSIBLE_BECOME_PASSWORD_FILE"} {
				if !strings.Contains(run.err.Error(), hint) {
					t.Fatalf("expected the error to name %q, got %v", hint, run.err)
				}
			}
		})
	}
}

func TestProvisionLocalInspectionModesSkipDetection(t *testing.T) {
	isolateAnsibleBecomeEnv(t)
	for _, mode := range []string{"--syntax-check", "--list-hosts", "--list-tasks", "--list-tags", "--version", "--help", "-h"} {
		fake := &fakeBecomeProbe{}
		useBecomeProbe(t, fake.probe())
		run := runLocalSudoProvision(t, false, "provision", "local", "--", mode)
		if run.err != nil {
			t.Fatalf("%s: %v", mode, run.err)
		}
		if !run.ran || run.options.AskBecomePass || fake.sudoCalls != 0 {
			t.Fatalf("%s: expected Ansible without a prompt or sudo probe, got ran=%t ask=%t sudo=%d", mode, run.ran, run.options.AskBecomePass, fake.sudoCalls)
		}
	}
	fake := &fakeBecomeProbe{}
	useBecomeProbe(t, fake.probe())
	run := runLocalSudoProvision(t, false, "provision", "local", "--check")
	if run.err == nil || run.ran {
		t.Fatalf("expected --check to keep the detection, got ran=%t err=%v", run.ran, run.err)
	}
}

func TestProvisionLocalRedirectsSkipControllerProbe(t *testing.T) {
	isolateAnsibleBecomeEnv(t)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"provision", "local", "--inventory-path", "inv.yml"}, "--inventory-path can point the play at another host"},
		{[]string{"provision", "local", "--", "-e", "ansible_host=10.0.0.5"}, "args after -- can point the play at another host"},
		{[]string{"provision", "local", "--", "-i", "other.yml"}, "args after --"},
		{[]string{"provision", "local", "--", "--extra-var", "x=1"}, "args after --"},
	} {
		t.Run(strings.Join(tc.args[2:], " "), func(t *testing.T) {
			fake := &fakeBecomeProbe{passwordless: true}
			useBecomeProbe(t, fake.probe())
			run := runLocalSudoProvision(t, false, tc.args...)
			if run.ran || run.err == nil || !strings.Contains(run.err.Error(), "target's sudo policy is unknown") {
				t.Fatalf("expected the detached run to stop early, got ran=%t err=%v", run.ran, run.err)
			}

			run = runLocalSudoProvision(t, true, tc.args...)
			if run.err != nil {
				t.Fatal(run.err)
			}
			if !run.ran || !run.options.AskBecomePass || fake.sudoCalls != 0 {
				t.Fatalf("expected a prompt without a controller probe, got ran=%t ask=%t sudo=%d", run.ran, run.options.AskBecomePass, fake.sudoCalls)
			}
			if !strings.Contains(run.diagnosticsBeforeStart, "WARNING: ") || !strings.Contains(run.diagnosticsBeforeStart, tc.want) ||
				!strings.Contains(run.diagnosticsBeforeStart, "receive the sudo password") {
				t.Fatalf("stderr lacked the destination warning before Ansible started: %s", run.diagnosticsBeforeStart)
			}
		})
	}
}

func TestProvisionLocalWritesSudoDiagnosticsWithStdoutRedirected(t *testing.T) {
	isolateAnsibleBecomeEnv(t)
	fake := &fakeBecomeProbe{}
	useBecomeProbe(t, fake.probe())
	for _, ttyAvailable := range []bool{false, true} {
		name := "stderr fallback"
		if ttyAvailable {
			name = "controlling terminal"
		}
		t.Run(name, func(t *testing.T) {
			var ttyPath string
			if ttyAvailable {
				tty, err := os.CreateTemp(t.TempDir(), "tty")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = tty.Close() })
				ttyPath = tty.Name()
				previous := openProvisionTTY
				openProvisionTTY = func() (io.WriteCloser, error) { return tty, nil }
				t.Cleanup(func() { openProvisionTTY = previous })
			}
			run := runLocalSudoProvision(t, true, "provision", "local", "--inventory-path", "inv.yml")
			if run.err != nil || !run.ran || !run.options.AskBecomePass {
				t.Fatalf("expected an interactive run with an automatic prompt, got ran=%t ask=%t err=%v", run.ran, run.options.AskBecomePass, run.err)
			}
			if strings.Contains(run.output, "sudo password:") || strings.Contains(run.output, "WARNING:") {
				t.Fatal("sudo diagnostics appeared in redirected stdout")
			}
			got := run.diagnosticsBeforeStart
			if ttyAvailable {
				contents, err := os.ReadFile(ttyPath)
				if err != nil {
					t.Fatal(err)
				}
				if got != "" {
					t.Fatalf("expected diagnostics only on the terminal, got stderr %q", got)
				}
				got = string(contents)
			}
			if !strings.Contains(got, "WARNING:") || !strings.Contains(got, "sudo password: asking for it") {
				t.Fatalf("expected the destination warning and decision on %s, got %q", name, got)
			}
		})
	}
}

func TestProvisionLocalWindowsSkipsDetection(t *testing.T) {
	isolateAnsibleBecomeEnv(t)
	fake := &fakeBecomeProbe{}
	useBecomeProbe(t, fake.probe())
	restoreAskBecomePassState(t)
	currentHostLocalProvisionVirtualMachineFunc = func() (alchemy_build.VirtualMachineConfig, bool) {
		return alchemy_build.VirtualMachineConfig{OS: "local", Arch: "-", HostOs: alchemy_build.HostOsWindows, VirtualizationEngine: localProvisionVirtualizationEngine}, true
	}
	var captured alchemy_provision.ProvisionOptions
	runProvisionFunc = func(_ alchemy_build.VirtualMachineConfig, options alchemy_provision.ProvisionOptions) error {
		captured = options
		return nil
	}
	previousYes := assumeYes
	assumeYes = true
	t.Cleanup(func() { assumeYes = previousYes })
	var out bytes.Buffer
	provisionCmd.SetOut(&out)
	t.Cleanup(func() { provisionCmd.SetOut(nil) })
	if err := provisionCmd.RunE(provisionCmd, []string{"local"}); err != nil {
		t.Fatal(err)
	}
	if captured.AskBecomePass || fake.sudoCalls != 0 || strings.Contains(out.String(), "sudo password") {
		t.Fatalf("expected Windows to skip the sudo detection, got ask=%t sudo=%d", captured.AskBecomePass, fake.sudoCalls)
	}
}

// useControllingTerminal sets whether the process has a usable controlling terminal.
func useControllingTerminal(t *testing.T, available bool) {
	t.Helper()
	previous := hasControllingTerminal
	hasControllingTerminal = func() bool { return available }
	t.Cleanup(func() { hasControllingTerminal = previous })
}

// TestProvisionLocalOptionValuesAreNotShortFlags: letters inside an option value,
// such as "-W %h" in an SSH option, are no inspection flags and must not skip the
// sudo detection.
func TestProvisionLocalOptionValuesAreNotShortFlags(t *testing.T) {
	isolateAnsibleBecomeEnv(t)
	for _, extra := range [][]string{
		{"--ssh-common-args", "-o ProxyCommand=ssh -W %h:%p bastion"},
		{"--ssh-common-args=-o ProxyCommand=ssh -W %h:%p bastion"},
		{"--ssh-extra-args", "-h"},
		{"-vh"},
		{"--help=x"},
	} {
		t.Run(strings.Join(extra, " "), func(t *testing.T) {
			fake := &fakeBecomeProbe{passwordless: true}
			useBecomeProbe(t, fake.probe())
			args := append([]string{"provision", "local", "--"}, extra...)
			run := runLocalSudoProvision(t, false, args...)
			if run.ran || run.err == nil || !strings.Contains(run.err.Error(), "target's sudo policy is unknown") {
				t.Fatalf("expected the detached run to stop early, got ran=%t err=%v", run.ran, run.err)
			}

			run = runLocalSudoProvision(t, true, args...)
			if run.err != nil {
				t.Fatal(run.err)
			}
			if !run.ran || !run.options.AskBecomePass || fake.sudoCalls != 0 {
				t.Fatalf("expected a prompt without a controller probe, got ran=%t ask=%t sudo=%d", run.ran, run.options.AskBecomePass, fake.sudoCalls)
			}
			if !strings.Contains(run.diagnosticsBeforeStart, "WARNING: ") || !strings.Contains(run.diagnosticsBeforeStart, "args after --") {
				t.Fatalf("stderr lacked the destination warning before Ansible started: %s", run.diagnosticsBeforeStart)
			}
		})
	}
}

// TestProvisionLocalNeedsControllingTerminal: Ansible prompts on the controlling
// terminal, so a terminal on stdin without one cannot answer the sudo prompt.
func TestProvisionLocalNeedsControllingTerminal(t *testing.T) {
	isolateAnsibleBecomeEnv(t)
	for _, args := range [][]string{
		{"provision", "local"},
		{"provision", "local", "-K"},
		{"provision", "local", "--", "-K"},
	} {
		t.Run(strings.Join(args[2:], " "), func(t *testing.T) {
			fake := &fakeBecomeProbe{}
			useBecomeProbe(t, fake.probe())

			useControllingTerminal(t, false)
			run := runLocalSudoProvision(t, true, args...)
			if run.ran || run.err == nil || !strings.Contains(run.err.Error(), "-K") ||
				!strings.Contains(run.err.Error(), "--become-password-file <path>") {
				t.Fatalf("expected an early stop naming -K and the password file, got ran=%t err=%v", run.ran, run.err)
			}

			useControllingTerminal(t, true)
			run = runLocalSudoProvision(t, true, args...)
			if run.err != nil || !run.ran {
				t.Fatalf("expected the run to start with a controlling terminal, got ran=%t err=%v", run.ran, run.err)
			}
			wantAsk := len(args) == 2 || args[2] == "-K"
			if run.options.AskBecomePass != wantAsk {
				t.Fatalf("expected ask=%t, got %t", wantAsk, run.options.AskBecomePass)
			}
		})
	}

	// A password file needs no terminal at all.
	useControllingTerminal(t, false)
	fake := &fakeBecomeProbe{}
	useBecomeProbe(t, fake.probe())
	run := runLocalSudoProvision(t, true, "provision", "local", "--", "--become-password-file", "/tmp/pw")
	if run.err != nil || !run.ran || run.options.AskBecomePass || fake.sudoCalls != 0 {
		t.Fatalf("expected the password-file run to start without a prompt, got ran=%t ask=%t sudo=%d err=%v", run.ran, run.options.AskBecomePass, fake.sudoCalls, run.err)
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

// TestProvisionLocalHelpWinsOverPassthroughPrompt: ansible-playbook prints help or
// version before it prompts for -K, so these runs need no terminal.
func TestProvisionLocalHelpWinsOverPassthroughPrompt(t *testing.T) {
	isolateAnsibleBecomeEnv(t)
	for _, extra := range [][]string{{"-K", "--help"}, {"-K", "--version"}, {"--ask-become-pass", "-h"}} {
		fake := &fakeBecomeProbe{}
		useBecomeProbe(t, fake.probe())
		args := append([]string{"provision", "local", "--"}, extra...)
		run := runLocalSudoProvision(t, false, args...)
		if run.err != nil || !run.ran || run.options.AskBecomePass || fake.sudoCalls != 0 {
			t.Fatalf("%v: expected Ansible without a prompt or sudo probe, got ran=%t ask=%t sudo=%d err=%v", extra, run.ran, run.options.AskBecomePass, fake.sudoCalls, run.err)
		}
	}
	// Other inspection modes still prompt with -K, so they keep the validation.
	run := runLocalSudoProvision(t, false, "provision", "local", "--", "-K", "--list-tasks")
	if run.ran || run.err == nil {
		t.Fatalf("expected -K --list-tasks without a terminal to stop, got ran=%t err=%v", run.ran, run.err)
	}
}
