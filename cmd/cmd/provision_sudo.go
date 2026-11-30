package cmd

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// localBecomeProbe holds the host checks behind the sudo password detection for
// local macOS and Linux provisioning. Tests replace it so they never run sudo.
type localBecomeProbe struct {
	isRoot func() bool
	// sudoPasswordless reports whether sudo runs the way Ansible escalates
	// without a password for real (NOPASSWD), not merely because a cached
	// timestamp is still valid.
	sudoPasswordless func() bool
}

var localBecome = localBecomeProbe{
	isRoot:           func() bool { return os.Geteuid() == 0 },
	sudoPasswordless: sudoIsPasswordless,
}

// sudoPasswordlessProbeArgs mirror how Ansible's sudo become plugin escalates: it
// runs a shell through sudo (`sudo ... /bin/sh -c '<module command>'`). -k makes
// sudo ignore (without removing) the cached timestamp for this command, and -n
// fails instead of prompting. So the probe succeeds only when the policy lets this
// user run a shell as root without any password, e.g. NOPASSWD: ALL or NOPASSWD
// for /bin/sh. A NOPASSWD rule for a single program such as /usr/bin/true does not
// count, because Ansible never runs that program directly.
//
// Remaining limit: a sudoers rule that allows exactly `/bin/sh -c true` but not
// the arguments Ansible passes, or a become_exe, become_flags or
// ansible_shell_executable override in the inventory, can still differ from this
// probe. Such policies are unusual; operators who have them pass -K.
var sudoPasswordlessProbeArgs = []string{"-k", "-n", "/bin/sh", "-c", "true"}

// sudoIsPasswordless runs the sudo found on PATH with sudoPasswordlessProbeArgs.
// Any failure, including a missing sudo or a timeout, counts as "needs a password".
func sudoIsPasswordless() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "sudo", sudoPasswordlessProbeArgs...).Run() == nil // #nosec G204 -- fixed arguments.
}

// becomeDecisionInput is what the sudo password detection needs from one local run.
type becomeDecisionInput struct {
	extraArgs     []string
	inventoryPath string
	askBecomePass bool
	interactive   bool
	// projectDir is where ansible-playbook runs, so an ansible.cfg there applies.
	projectDir string
}

// becomeDecision is the outcome of the sudo password detection for one local run.
type becomeDecision struct {
	// ask makes Sailwright pass --ask-become-pass to Ansible.
	ask bool
	// basis is a one-line reason for the log, or "".
	basis string
	// warning names a possible remote recipient of the password, or "".
	warning string
}

// sudoPasswordRemedies names every way to supply the sudo password when a run needs
// it and has no terminal to ask for it.
const sudoPasswordRemedies = "run it in a terminal (Sailwright then asks, as with -K / --ask-become-pass), " +
	"pass `-- --become-password-file <path>` or set ANSIBLE_BECOME_PASSWORD_FILE; " +
	"through the agent gateway, approve with approve-sudo"

// resolveLocalBecomePassword decides whether a local macOS or Linux run must hand
// the sudo password to Ansible (as with -K). Every non-root run without a supplied
// password counts as possibly needing it: the generated play gathers facts, and
// inventory or role variables can enable become, so no cheap scan can rule it out.
// Asking when no task escalates is the accepted cost. Check mode keeps the
// detection, because Ansible still escalates for fact gathering and for tasks that
// run in check mode; the inspection-only modes such as --list-tasks skip it.
func resolveLocalBecomePassword(in becomeDecisionInput, probe localBecomeProbe) (becomeDecision, error) {
	if ansibleArgsPromptForBecomePass(in.extraArgs) {
		if !in.interactive {
			return becomeDecision{}, errors.New("❌ -K / --ask-become-pass after -- needs an interactive terminal; " +
				"pass `-- --become-password-file <path>` or set ANSIBLE_BECOME_PASSWORD_FILE instead")
		}
		// ansible-playbook prompts itself; a second --ask-become-pass is not needed.
		return becomeDecision{basis: "sudo password: Ansible asks for it (-K after --)"}, nil
	}
	if in.askBecomePass {
		return becomeDecision{ask: true}, nil
	}
	if hasBecomePasswordFileArg(in.extraArgs) {
		return becomeDecision{basis: "sudo password: supplied through --become-password-file after --"}, nil
	}
	if strings.TrimSpace(os.Getenv("ANSIBLE_BECOME_PASSWORD_FILE")) != "" {
		return becomeDecision{basis: "sudo password: supplied through ANSIBLE_BECOME_PASSWORD_FILE"}, nil
	}
	if cfg := ansibleConfigWithBecomePasswordFile(in.projectDir); cfg != "" {
		return becomeDecision{basis: "sudo password: supplied through become_password_file in " + cfg}, nil
	}
	if mode := ansibleInspectionMode(in.extraArgs); mode != "" {
		return becomeDecision{basis: "sudo password: not needed, " + mode + " runs no tasks"}, nil
	}
	if probe.isRoot() {
		return becomeDecision{basis: "sudo password: not needed, running as root"}, nil
	}
	if probe.sudoPasswordless() {
		return becomeDecision{basis: "sudo password: not needed, sudo is passwordless"}, nil
	}
	if !in.interactive {
		return becomeDecision{}, errors.New("❌ local provisioning may need the sudo password (Ansible escalates with become for fact gathering " +
			"and tasks; sudo is not passwordless) and there is no terminal to ask for it; " + sudoPasswordRemedies)
	}
	return becomeDecision{
		ask:     true,
		basis:   "sudo password: asking for it, as with -K (the play may use become; sudo is not passwordless)",
		warning: becomeRedirectWarning(in.inventoryPath, in.extraArgs),
	}, nil
}

// becomeRedirectWarning explains why the sudo password asked for a local run may go
// to another host, or returns "". A custom inventory and the passthrough inventory,
// limit and extra-vars args (e.g. -e ansible_host=...) can point the play away from
// this machine; Ansible then sends the password to whatever host the inventory
// targets. It follows the gateway's approval warning.
func becomeRedirectWarning(inventoryPath string, extraArgs []string) string {
	var reasons []string
	if strings.TrimSpace(inventoryPath) != "" {
		reasons = append(reasons, "--inventory-path")
	}
	if ansibleArgsMayRedirect(extraArgs) {
		reasons = append(reasons, "inventory, limit or extra-vars args after --")
	}
	if len(reasons) == 0 {
		return ""
	}
	return "⚠️  WARNING: " + strings.Join(reasons, " and ") + " can point the play at another host, which would then receive the sudo password. " +
		"Enter the password of the host the inventory targets, and only if you trust that host."
}

// ansibleShortValueFlags are the ansible-playbook short options that take a value,
// so the rest of a short-option cluster (or the next arg) is that value.
const ansibleShortValueFlags = "ietlucfMT"

// scanAnsibleArgs calls visit with each option name of the passthrough args: long
// options without their =value, and each letter of a short-option cluster such as
// -vK as "-v" and "-K". Values of options are skipped where the syntax shows them.
func scanAnsibleArgs(args []string, visit func(name string)) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if strings.HasPrefix(arg, "--") {
			name, _, _ := strings.Cut(arg, "=")
			visit(name)
			continue
		}
		if !strings.HasPrefix(arg, "-") || len(arg) < 2 {
			continue
		}
		for j := 1; j < len(arg); j++ {
			letter := arg[j]
			visit("-" + string(letter))
			if strings.IndexByte(ansibleShortValueFlags, letter) >= 0 {
				if j == len(arg)-1 {
					i++ // the value is the next arg
				}
				break
			}
		}
	}
}

// ansibleArgsPromptForBecomePass reports whether the passthrough args make
// ansible-playbook prompt for the become password, including clusters such as -vK.
func ansibleArgsPromptForBecomePass(args []string) bool {
	found := false
	scanAnsibleArgs(args, func(name string) {
		switch name {
		case "-K", "--ask-become-pass", "--ask-sudo-pass":
			found = true
		}
	})
	return found
}

// ansibleInspectionMode returns the first passthrough inspection-only mode, which
// makes ansible-playbook run no task, or "".
func ansibleInspectionMode(args []string) string {
	mode := ""
	scanAnsibleArgs(args, func(name string) {
		switch name {
		case "--syntax-check", "--list-hosts", "--list-tasks", "--list-tags":
			if mode == "" {
				mode = name
			}
		}
	})
	return mode
}

// ansibleArgsMayRedirect reports whether the passthrough args can change which host
// the play targets: inventories, limits and extra vars such as ansible_host.
func ansibleArgsMayRedirect(args []string) bool {
	found := false
	scanAnsibleArgs(args, func(name string) {
		switch name {
		case "-i", "--inventory", "--inventory-file", "-l", "--limit", "-e", "--extra-vars":
			found = true
		}
	})
	return found
}

// ansibleConfigWithBecomePasswordFile returns the effective ansible.cfg when its
// [defaults] section sets become_password_file, or "". It follows Ansible's lookup
// order (ANSIBLE_CONFIG, ansible.cfg in the directory the play runs in,
// ~/.ansible.cfg, /etc/ansible/ansible.cfg) and only reads the config, never the
// password file itself.
func ansibleConfigWithBecomePasswordFile(projectDir string) string {
	var candidates []string
	if env := strings.TrimSpace(os.Getenv("ANSIBLE_CONFIG")); env != "" {
		if info, err := os.Stat(env); err == nil && info.IsDir() { // #nosec G703 -- ANSIBLE_CONFIG is the operator's own Ansible config path.
			env = filepath.Join(env, "ansible.cfg")
		}
		candidates = append(candidates, env)
	}
	if projectDir != "" {
		candidates = append(candidates, filepath.Join(projectDir, "ansible.cfg"))
	}
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, filepath.Join(home, ".ansible.cfg"))
	}
	candidates = append(candidates, "/etc/ansible/ansible.cfg")
	for _, path := range candidates {
		data, err := os.ReadFile(path) // #nosec G304 G703 -- Ansible config files from Ansible's own lookup order.
		if err != nil {
			continue
		}
		// Ansible uses the first config file it finds.
		if ansibleConfigSetsBecomePasswordFile(data) {
			return path
		}
		return ""
	}
	return ""
}

func ansibleConfigSetsBecomePasswordFile(data []byte) bool {
	section := ""
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.ToLower(strings.TrimSpace(line[1 : len(line)-1]))
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			key, value, ok = strings.Cut(line, ":")
		}
		if ok && section == "defaults" && strings.EqualFold(strings.TrimSpace(key), "become_password_file") && strings.TrimSpace(value) != "" {
			return true
		}
	}
	return false
}
