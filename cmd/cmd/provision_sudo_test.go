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

// TestMain keeps every test in this package away from the real sudo: by default the
// detection sees root, so local runs need no password unless a test says otherwise.
func TestMain(m *testing.M) {
	localBecome = localBecomeProbe{
		isRoot:           func() bool { return true },
		sudoPasswordless: func() bool { panic("tests must not run sudo") },
	}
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

// isolateAnsibleBecomeEnv hides password files that the developer's environment or
// Ansible config may set, so the detection sees none unless a test adds one.
func isolateAnsibleBecomeEnv(t *testing.T) {
	t.Helper()
	t.Setenv("ANSIBLE_BECOME_PASSWORD_FILE", "")
	emptyConfig := filepath.Join(t.TempDir(), "ansible.cfg")
	if err := os.WriteFile(emptyConfig, []byte("[defaults]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANSIBLE_CONFIG", emptyConfig)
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
		{name: "-K already set", in: becomeDecisionInput{askBecomePass: true}, wantAsk: true},
		{name: "password file after --", in: becomeDecisionInput{extraArgs: []string{"--become-password-file=/tmp/pw"}}, wantBasis: "--become-password-file"},
		// R-02: a prompt is not a supplied password.
		{name: "-K after -- with terminal", in: becomeDecisionInput{extraArgs: []string{"-K"}, interactive: true}, wantBasis: "Ansible asks"},
		{name: "-K on both sides is passed once", in: becomeDecisionInput{extraArgs: []string{"--diff", "--ask-become-pass"}, askBecomePass: true, interactive: true}, wantBasis: "Ansible asks"},
		{name: "-K after -- without terminal", in: becomeDecisionInput{extraArgs: []string{"-K"}}, wantErr: []string{"-K", "--become-password-file <path>"}},
		{name: "-vK cluster without terminal", in: becomeDecisionInput{extraArgs: []string{"-vK"}}, wantErr: []string{"interactive terminal"}},
		{name: "K as a value is no prompt", in: becomeDecisionInput{extraArgs: []string{"-eK=1", "-t", "-K"}, interactive: true}, wantAsk: true, wantBasis: "as with -K", wantWarning: "WARNING", wantSudo: 1},
		// R-05: inspection-only modes run no task; check mode still does.
		{name: "list tasks", in: becomeDecisionInput{extraArgs: []string{"--list-tasks"}}, wantBasis: "--list-tasks runs no tasks"},
		{name: "syntax check", in: becomeDecisionInput{extraArgs: []string{"--syntax-check"}}, wantBasis: "--syntax-check"},
		{name: "list hosts", in: becomeDecisionInput{extraArgs: []string{"--list-hosts"}}, wantBasis: "--list-hosts"},
		{name: "list tags", in: becomeDecisionInput{extraArgs: []string{"--list-tags"}}, wantBasis: "--list-tags"},
		{name: "check mode keeps detection", in: becomeDecisionInput{extraArgs: []string{"--check"}}, wantErr: []string{"no terminal"}, wantSudo: 1},
		// R-06: redirects name the possible remote recipient before the prompt.
		{name: "custom inventory warns", in: becomeDecisionInput{inventoryPath: "inv.yml", interactive: true}, wantAsk: true, wantWarning: "--inventory-path can point the play at another host", wantSudo: 1},
		{name: "extra vars warn", in: becomeDecisionInput{extraArgs: []string{"-e", "ansible_host=10.0.0.5"}, interactive: true}, wantAsk: true, wantWarning: "args after --", wantSudo: 1},
		{name: "limit warns", in: becomeDecisionInput{extraArgs: []string{"--limit=other"}, interactive: true}, wantAsk: true, wantWarning: "receive the sudo password", wantSudo: 1},
		{name: "no warning without redirect", in: becomeDecisionInput{extraArgs: []string{"--diff", "-vv"}, interactive: true}, wantAsk: true, wantSudo: 1},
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

func TestAnsibleConfigWithBecomePasswordFile(t *testing.T) {
	project := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ANSIBLE_CONFIG", "")
	if got := ansibleConfigWithBecomePasswordFile(project); got != "" {
		t.Fatalf("expected no config, got %q", got)
	}
	projectConfig := filepath.Join(project, "ansible.cfg")
	if err := os.WriteFile(projectConfig, []byte("[privilege_escalation]\nbecome_password_file = /x\n[defaults]\nroles_path = ./roles\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ansibleConfigWithBecomePasswordFile(project); got != "" {
		t.Fatalf("only [defaults] counts, got %q", got)
	}
	if err := os.WriteFile(projectConfig, []byte("[defaults]\n# become_password_file = /x\nBecome_Password_File = /run/pw\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ansibleConfigWithBecomePasswordFile(project); got != projectConfig {
		t.Fatalf("expected the project config, got %q", got)
	}
	// ANSIBLE_CONFIG wins over the project config, as in Ansible.
	envConfig := filepath.Join(t.TempDir(), "custom.cfg")
	if err := os.WriteFile(envConfig, []byte("[defaults]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANSIBLE_CONFIG", envConfig)
	if got := ansibleConfigWithBecomePasswordFile(project); got != "" {
		t.Fatalf("ANSIBLE_CONFIG must take precedence, got %q", got)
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
	options alchemy_provision.ProvisionOptions
	ran     bool
	output  string
	err     error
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
	runProvisionFunc = func(_ alchemy_build.VirtualMachineConfig, options alchemy_provision.ProvisionOptions) error {
		result.ran = true
		result.options = options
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
	var out bytes.Buffer
	rootCmd.SetArgs(args)
	rootCmd.SetIn(stdin)
	rootCmd.SetOut(&out)
	rootCmd.SetErr(io.Discard)
	result.err = rootCmd.Execute()
	result.output = out.String()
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
	if !strings.Contains(run.output, "ANSIBLE_BECOME_PASSWORD_FILE") || strings.Contains(run.output, "s3cr3t") {
		t.Fatalf("unexpected output: %s", run.output)
	}
}

func TestProvisionLocalHonorsAnsibleConfigPasswordFile(t *testing.T) {
	isolateAnsibleBecomeEnv(t)
	config := filepath.Join(t.TempDir(), "ansible.cfg")
	if err := os.WriteFile(config, []byte("[defaults]\nbecome_password_file = /run/secrets/pw\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANSIBLE_CONFIG", config)
	fake := &fakeBecomeProbe{}
	useBecomeProbe(t, fake.probe())
	run := runLocalSudoProvision(t, false, "provision", "local")
	if run.err != nil {
		t.Fatal(run.err)
	}
	if !run.ran || run.options.AskBecomePass || fake.sudoCalls != 0 {
		t.Fatalf("expected Ansible without a prompt or sudo probe, got ran=%t ask=%t sudo=%d", run.ran, run.options.AskBecomePass, fake.sudoCalls)
	}
}

// TestProvisionLocalInspectionModesSkipDetection: listing and syntax checks run no
// task, so a job without a terminal needs no sudo credential; --check still does.
func TestProvisionLocalInspectionModesSkipDetection(t *testing.T) {
	isolateAnsibleBecomeEnv(t)
	for _, mode := range []string{"--syntax-check", "--list-hosts", "--list-tasks", "--list-tags"} {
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

// TestProvisionLocalWarnsBeforePromptWhenRedirected: the operator learns before
// typing the password that it may go to the host the inventory targets.
func TestProvisionLocalWarnsBeforePromptWhenRedirected(t *testing.T) {
	isolateAnsibleBecomeEnv(t)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"provision", "local", "--inventory-path", "inv.yml"}, "--inventory-path can point the play at another host"},
		{[]string{"provision", "local", "--", "-e", "ansible_host=10.0.0.5"}, "args after -- can point the play at another host"},
		{[]string{"provision", "local", "--", "-i", "other.yml"}, "args after --"},
	} {
		fake := &fakeBecomeProbe{}
		useBecomeProbe(t, fake.probe())
		run := runLocalSudoProvision(t, true, tc.args...)
		if run.err != nil {
			t.Fatal(run.err)
		}
		if !run.options.AskBecomePass {
			t.Fatalf("%v: expected the automatic prompt", tc.args)
		}
		if !strings.Contains(run.output, "WARNING: ") || !strings.Contains(run.output, tc.want) || !strings.Contains(run.output, "receive the sudo password") {
			t.Fatalf("%v: output lacks the redirect warning: %s", tc.args, run.output)
		}
	}
	fake := &fakeBecomeProbe{}
	useBecomeProbe(t, fake.probe())
	run := runLocalSudoProvision(t, true, "provision", "local", "--", "--diff")
	if run.err != nil {
		t.Fatal(run.err)
	}
	if strings.Contains(run.output, "WARNING") {
		t.Fatalf("unexpected warning without a redirect: %s", run.output)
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
