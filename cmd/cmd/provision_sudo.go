package cmd

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	alchemy_provision "github.com/csautter/dev-alchemy/pkg/provision"
)

// localBecomeProbe holds the host checks behind the sudo password detection for
// local macOS and Linux provisioning. Tests replace it so they never run sudo.
type localBecomeProbe struct {
	isRoot func() bool
	// sudoPasswordless reports whether sudo runs without a password for real
	// (NOPASSWD), not merely because a cached timestamp is still valid.
	sudoPasswordless func() bool
	// rolesMayUseBecome reports whether any selected catalog role may use become
	// and names the first one.
	rolesMayUseBecome func(roles []string) (bool, string, error)
}

var localBecome = localBecomeProbe{
	isRoot:            func() bool { return os.Geteuid() == 0 },
	sudoPasswordless:  sudoIsPasswordless,
	rolesMayUseBecome: alchemy_provision.RolesMayUseBecome,
}

// sudoIsPasswordless runs `sudo -k -n true`. With a command, -k makes sudo ignore
// (without removing) the cached timestamp, and -n fails instead of prompting. So it
// succeeds only when the policy needs no password at all, e.g. NOPASSWD. A plain
// `sudo -n true` would also succeed with a timestamp that can expire mid-run and
// make Ansible fail with "Premature end of stream waiting for become success".
func sudoIsPasswordless() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "sudo", "-k", "-n", "true").Run() == nil
}

// becomeDecisionInput is what the sudo password detection needs from one local run.
type becomeDecisionInput struct {
	roles         []string
	extraArgs     []string
	inventoryPath string
	askBecomePass bool
	interactive   bool
}

// resolveLocalBecomePassword decides whether a local macOS or Linux run must hand
// the sudo password to Ansible (as with -K). It returns the decision and a one-line
// basis for the log, or an error when a password is needed but there is no terminal
// to ask for it. Check mode keeps the detection: Ansible still escalates with become
// for fact gathering and for tasks that run in check mode, so a dry run without the
// password fails the same way.
func resolveLocalBecomePassword(in becomeDecisionInput, probe localBecomeProbe) (bool, string, error) {
	if in.askBecomePass {
		return true, "", nil
	}
	if hasBecomePasswordFileArg(in.extraArgs) || hasAskBecomePassArg(in.extraArgs) {
		return false, "sudo password: supplied through the Ansible args after --", nil
	}
	if probe.isRoot() {
		return false, "sudo password: not needed, running as root", nil
	}

	need := "the playbook may use become"
	if len(in.roles) > 0 {
		if strings.TrimSpace(in.inventoryPath) != "" || extraArgsMayChangeBecome(in.extraArgs) {
			need = "--inventory-path or Ansible args after -- may enable become"
		} else {
			may, role, err := probe.rolesMayUseBecome(in.roles)
			if err != nil {
				return false, "", err
			}
			if !may {
				return false, "sudo password: not needed, the selected roles use no become", nil
			}
			need = fmt.Sprintf("role %q may use become", role)
		}
	}

	if probe.sudoPasswordless() {
		return false, "sudo password: not needed, sudo is passwordless (" + need + ")", nil
	}
	if !in.interactive {
		return false, "", fmt.Errorf("❌ local provisioning needs the sudo password (%s; sudo is not passwordless) and there is no terminal to ask for it; "+
			"run it in a terminal (Sailwright then asks, as with -K / --ask-become-pass) or pass `-- --become-password-file <path>`; "+
			"through the agent gateway, approve with approve-sudo", need)
	}
	return true, "sudo password: asking for it, as with -K (" + need + "; sudo is not passwordless)", nil
}

// hasAskBecomePassArg reports whether the passthrough Ansible args already make
// ansible-playbook prompt for the become password.
func hasAskBecomePassArg(args []string) bool {
	for _, arg := range args {
		if arg == "-K" || arg == "--ask-become-pass" || arg == "--ask-sudo-pass" {
			return true
		}
	}
	return false
}

// extraArgsMayChangeBecome reports whether the passthrough Ansible args can enable
// become or point the play at other variables: --become, extra vars and inventories.
func extraArgsMayChangeBecome(args []string) bool {
	for _, arg := range args {
		name, _, _ := strings.Cut(arg, "=")
		switch name {
		case "--become", "--extra-vars", "--inventory", "--inventory-file", "--become-user", "--become-method":
			return true
		}
		if strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && len(arg) > 1 {
			// Short flags: -e and -i take a value (attached or not); -b may be
			// clustered with other short flags such as -vb.
			if arg[1] == 'e' || arg[1] == 'i' || strings.ContainsRune(arg[1:], 'b') {
				return true
			}
		}
	}
	return false
}
