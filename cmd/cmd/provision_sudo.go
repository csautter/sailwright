package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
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
}

// becomeDecision is the outcome of the sudo password detection for one local run.
type becomeDecision struct {
	// ask makes Sailwright pass --ask-become-pass to Ansible.
	ask bool
	// basis is a one-line reason for the decision.
	basis string
	// warning names a possible remote recipient of the password, or "".
	warning string
}

const sudoPasswordFileHint = "Pass `-- --become-password-file <path>` or set ANSIBLE_BECOME_PASSWORD_FILE, " +
	"including when become_password_file is already set in ansible.cfg."

var ansibleBecomeCredentialEnv = [...]string{
	"ANSIBLE_BECOME_PASSWORD_FILE",
	"ANSIBLE_BECOME_PASS",
	"ANSIBLE_BECOME_PASSWORD",
	"ANSIBLE_SUDO_PASS",
}

// resolveLocalBecomePassword decides whether a local macOS or Linux run must hand
// the sudo password to Ansible (as with -K). Every non-root run without a supplied
// password counts as possibly needing it: the generated play gathers facts, and
// inventory or role variables can enable become, so no cheap scan can rule it out.
// Asking when no task escalates is the accepted cost. Check mode keeps the
// detection, because Ansible still escalates for fact gathering and for tasks that
// run in check mode; the inspection-only modes such as --list-tasks skip it.
func resolveLocalBecomePassword(in becomeDecisionInput, probe localBecomeProbe) (becomeDecision, error) {
	args := classifyAnsibleBecomeArgs(in.extraArgs)
	if in.askBecomePass {
		if !in.interactive {
			return becomeDecision{}, errors.New("❌ --ask-become-pass needs an interactive terminal. " + sudoPasswordFileHint)
		}
		if args.hasPasswordFile {
			return becomeDecision{}, errors.New("❌ --ask-become-pass cannot be combined with --become-password-file. Use one of them.")
		}
	}
	warning := becomeRedirectWarning(in.inventoryPath, args.mayRedirect)
	if args.asks {
		if !in.interactive {
			return becomeDecision{}, errors.New("❌ -K / --ask-become-pass after -- needs an interactive terminal. " + sudoPasswordFileHint)
		}
		// ansible-playbook prompts itself; a second --ask-become-pass is not needed.
		return becomeDecision{basis: "sudo password: Ansible asks for it (-K after --)", warning: warning}, nil
	}
	if in.askBecomePass {
		return becomeDecision{ask: true, basis: "sudo password: asking for it (-K / --ask-become-pass)", warning: warning}, nil
	}
	if args.hasPasswordFile {
		return becomeDecision{basis: "sudo password: supplied through --become-password-file after --"}, nil
	}
	for _, name := range ansibleBecomeCredentialEnv {
		if os.Getenv(name) != "" {
			return becomeDecision{basis: "sudo password: supplied through " + name}, nil
		}
	}
	if mode := args.inspectionMode; mode != "" {
		return becomeDecision{basis: "sudo password: not needed, " + mode + " runs no tasks"}, nil
	}
	if probe.isRoot() {
		return becomeDecision{basis: "sudo password: not needed, running as root"}, nil
	}

	reason := "the play may use become and sudo is not passwordless"
	if warning != "" {
		reason = "the play may use become and the target's sudo policy is unknown"
	} else if probe.sudoPasswordless() {
		return becomeDecision{basis: "sudo password: not needed, sudo is passwordless"}, nil
	}
	if !in.interactive {
		return becomeDecision{}, fmt.Errorf("❌ local provisioning may need the sudo password (%s), but there is no terminal to ask for it. "+
			"Run it in a terminal to be prompted as with -K / --ask-become-pass. %s "+
			"Through the agent gateway, approve with approve-sudo", reason, sudoPasswordFileHint)
	}
	return becomeDecision{
		ask:     true,
		basis:   "sudo password: asking for it, as with -K (" + reason + ")",
		warning: warning,
	}, nil
}

// becomeRedirectWarning identifies options that can change the password recipient.
func becomeRedirectWarning(inventoryPath string, argsMayRedirect bool) string {
	var reasons []string
	if strings.TrimSpace(inventoryPath) != "" {
		reasons = append(reasons, "--inventory-path")
	}
	if argsMayRedirect {
		reasons = append(reasons, "Ansible args after --")
	}
	if len(reasons) == 0 {
		return ""
	}
	return "⚠️  WARNING: " + strings.Join(reasons, " and ") + " can point the play at another host, which would then receive the sudo password. " +
		"Enter the password of the host the inventory targets, and only if you trust that host."
}

var openProvisionTTY = func() (io.WriteCloser, error) {
	return os.OpenFile("/dev/tty", os.O_WRONLY, 0)
}

func writeBecomeDecision(stderr io.Writer, interactive bool, decision becomeDecision) {
	message := decision.basis + "\n"
	if decision.warning != "" {
		message += decision.warning + "\n"
	}
	// Ansible prompts on the controlling terminal even if stdout is redirected.
	if interactive {
		if tty, err := openProvisionTTY(); err == nil {
			_, writeErr := io.WriteString(tty, message)
			_ = tty.Close()
			if writeErr == nil {
				return
			}
		}
	}
	_, _ = io.WriteString(stderr, message)
}

type ansibleBecomeArgs struct {
	asks            bool
	hasPasswordFile bool
	inspectionMode  string
	mayRedirect     bool
}

func classifyAnsibleBecomeArgs(args []string) ansibleBecomeArgs {
	var options ansibleBecomeArgs
	scanAnsibleArgs(args, func(name, value string) {
		switch name {
		case "-K", "--ask-become-pass", "--ask-sudo-pass":
			options.asks = true
		case "--become-password-file", "--become-pass-file":
			options.hasPasswordFile = options.hasPasswordFile || value != ""
		case "--syntax-check", "--list-hosts", "--list-tasks", "--list-tags", "--version", "--help", "-h":
			if options.inspectionMode == "" {
				options.inspectionMode = name
			}
		case "-v", "--verbose", "-C", "--check", "-D", "--diff", "-t", "--tags", "--skip-tags", "--start-at-task", "--step", "-f", "--forks":
			// These options preserve the target.
		default:
			// Treat other spellings (including long-option abbreviations) and
			// extra positional args as potentially changing the target.
			options.mayRedirect = true
		}
	})
	return options
}

// ansibleShortValueFlags are the ansible-playbook short options that take a value,
// so the rest of a short-option cluster (or the next arg) is that value.
const ansibleShortValueFlags = "ietlucfMT"

// scanAnsibleArgs visits exact option names (including each flag in a short
// cluster). It separates known values and marks positional arguments with "".
func scanAnsibleArgs(args []string, visit func(name, value string)) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			visit("", "")
			return
		}
		if strings.HasPrefix(arg, "--") {
			name, value, inline := strings.Cut(arg, "=")
			switch name {
			case "--become-password-file", "--become-pass-file", "--tags", "--skip-tags", "--start-at-task", "--forks":
				if !inline && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
					i++
					value = args[i]
				}
			}
			visit(name, value)
			continue
		}
		if !strings.HasPrefix(arg, "-") || len(arg) < 2 {
			visit("", "")
			continue
		}
		for j := 1; j < len(arg); j++ {
			letter := arg[j]
			visit("-"+string(letter), "")
			if strings.IndexByte(ansibleShortValueFlags, letter) >= 0 {
				if j == len(arg)-1 {
					i++ // the value is the next arg
				}
				break
			}
		}
	}
}
