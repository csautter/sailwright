package cmd

import (
	"errors"
	"io"
	"os"
)

// isRootUser reports whether Sailwright runs as root. Tests replace it.
var isRootUser = func() bool { return os.Geteuid() == 0 }

// becomeDecisionInput is what the sudo password decision needs from one local
// macOS or Linux run.
type becomeDecisionInput struct {
	extraArgs       []string
	askBecomePass   bool // -K / --ask-become-pass on the Sailwright command line
	noAskBecomePass bool // --no-ask-become-pass
	interactive     bool
}

// becomeDecision is the outcome: ask makes Sailwright pass --ask-become-pass to
// Ansible, and reason is the one line printed to stderr.
type becomeDecision struct {
	ask    bool
	reason string
}

// ansibleBecomeCredentialEnv are the environment variables that supply the sudo
// password to Ansible.
var ansibleBecomeCredentialEnv = [...]string{
	"ANSIBLE_BECOME_PASSWORD_FILE",
	"ANSIBLE_BECOME_PASS",
	"ANSIBLE_SUDO_PASS",
}

const sudoPasswordOptionsHint = "pass `-- --become-password-file <path>` or set ANSIBLE_BECOME_PASSWORD_FILE or ANSIBLE_BECOME_PASS, " +
	"or use --no-ask-become-pass if no task needs the sudo password"

// resolveLocalBecomePassword decides by mode, not by predicting what the play
// does: an explicit -K, root, a supplied password or --no-ask-become-pass decide
// first; otherwise a non-root run asks in a terminal and stops without one.
// Ansible args after -- are only checked for the whole tokens -K,
// --ask-become-pass, --become-password-file and --become-pass-file; any other
// spelling (such as --become-pass-file=<path>) is ordinary passthrough.
func resolveLocalBecomePassword(in becomeDecisionInput) (becomeDecision, error) {
	tokenAsks, tokenFile := false, false
	for _, arg := range in.extraArgs {
		switch arg {
		case "-K", "--ask-become-pass":
			tokenAsks = true
		case "--become-password-file", "--become-pass-file":
			tokenFile = true
		}
	}
	asks := in.askBecomePass || tokenAsks
	if asks && (tokenFile || os.Getenv("ANSIBLE_BECOME_PASSWORD_FILE") != "") {
		return becomeDecision{}, errors.New("❌ -K / --ask-become-pass cannot be combined with --become-password-file or ANSIBLE_BECOME_PASSWORD_FILE; use one of them")
	}
	if asks && in.noAskBecomePass {
		return becomeDecision{}, errors.New("❌ --no-ask-become-pass cannot be combined with -K / --ask-become-pass; use one of them")
	}
	if asks {
		if !in.interactive {
			return becomeDecision{}, errors.New("❌ -K / --ask-become-pass needs an interactive terminal (stdin and a controlling terminal in the foreground); without one, " + sudoPasswordOptionsHint)
		}
		if tokenAsks {
			// ansible-playbook prompts itself; a second --ask-become-pass is not needed.
			return becomeDecision{reason: "sudo password: Ansible asks for it (-K after --)"}, nil
		}
		return becomeDecision{ask: true, reason: "sudo password: asking for it (-K / --ask-become-pass)"}, nil
	}
	if isRootUser() {
		return becomeDecision{reason: "sudo password: not needed, running as root"}, nil
	}
	if tokenFile {
		return becomeDecision{reason: "sudo password: supplied through --become-password-file"}, nil
	}
	for _, name := range ansibleBecomeCredentialEnv {
		if os.Getenv(name) != "" {
			return becomeDecision{reason: "sudo password: supplied through " + name}, nil
		}
	}
	if in.noAskBecomePass {
		return becomeDecision{reason: "sudo password: not asked (--no-ask-become-pass)"}, nil
	}
	if !in.interactive {
		return becomeDecision{}, errors.New("❌ local provisioning as a non-root user may need the sudo password, but there is no interactive terminal to ask for it; " +
			sudoPasswordOptionsHint + ", or run it in a terminal (-K or the automatic prompt); through the agent gateway, approve with approve-sudo")
	}
	return becomeDecision{ask: true, reason: "sudo password: asking for it (non-root run without a supplied password; use --no-ask-become-pass to skip)"}, nil
}

// hasControllingTerminal reports whether this process can open its controlling
// terminal for reading and writing. Ansible prompts for -K there, not on stdin, so
// a terminal on stdin alone (for example in a new session without a controlling
// terminal) is not enough. Tests replace it.
var hasControllingTerminal = defaultHasControllingTerminal

func defaultHasControllingTerminal() bool {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return false
	}
	_ = tty.Close()
	return true
}

// ownsTerminalForeground reports whether this process group is in the
// foreground of the controlling terminal. Tests replace it.
var ownsTerminalForeground = defaultOwnsTerminalForeground

// canPromptForBecomePassword reports whether a local run is interactive for the
// sudo password decision: stdin is a terminal and the controlling terminal is
// usable and in the foreground (a background job counts as non-interactive).
func canPromptForBecomePassword(stdin io.Reader) bool {
	return isInteractiveInput(stdin) && hasControllingTerminal() && ownsTerminalForeground()
}
