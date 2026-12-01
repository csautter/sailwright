package cmd

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

const foregroundHelperEnv = "SAILWRIGHT_TEST_FOREGROUND_HELPER"

// TestDefaultOwnsTerminalForegroundOnPTY runs the production check in a new
// session on a pseudo-terminal: the session leader owns the foreground, a
// process in another process group of that session (a background job) does not.
func TestDefaultOwnsTerminalForegroundOnPTY(t *testing.T) {
	ptmx, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pseudo-terminal: %v", err)
	}
	defer func() { _ = ptmx.Close() }()
	fd := int(ptmx.Fd()) // #nosec G115 -- file descriptors fit in int.
	if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		t.Skipf("unlockpt: %v", err)
	}
	ptn, err := unix.IoctlGetInt(fd, unix.TIOCGPTN)
	if err != nil {
		t.Skipf("ptsname: %v", err)
	}
	pts, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", ptn), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("open pts: %v", err)
	}
	defer func() { _ = pts.Close() }()

	// #nosec G204,G702 -- re-runs the test binary itself.
	cmd := exec.Command(os.Args[0], "-test.run=^TestDefaultOwnsTerminalForegroundHelper$")
	cmd.Env = append(os.Environ(), foregroundHelperEnv+"=leader")
	cmd.Stdin, cmd.Stderr = pts, pts
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("helper failed: %v, output %q", err, output)
	}
	if got := firstLine(string(output)); got != "leader=true background=false" {
		t.Fatalf("expected the foreground leader and a non-foreground background group, got %q", got)
	}
}

// TestDefaultOwnsTerminalForegroundHelper is the child process of
// TestDefaultOwnsTerminalForegroundOnPTY; it does nothing in a normal run.
func TestDefaultOwnsTerminalForegroundHelper(t *testing.T) {
	switch os.Getenv(foregroundHelperEnv) {
	case "leader":
		// #nosec G204,G702 -- re-runs the test binary itself.
		cmd := exec.Command(os.Args[0], "-test.run=^TestDefaultOwnsTerminalForegroundHelper$")
		cmd.Env = append(os.Environ(), foregroundHelperEnv+"=background")
		cmd.Stdin = os.Stdin
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		background, err := cmd.Output()
		if err != nil {
			t.Fatalf("background helper failed: %v", err)
		}
		fmt.Printf("leader=%t background=%s\n", defaultOwnsTerminalForeground(), firstLine(string(background)))
	case "background":
		fmt.Printf("%t\n", defaultOwnsTerminalForeground())
	}
}

func firstLine(text string) string {
	lines := strings.SplitN(strings.TrimSpace(text), "\n", 2)
	return lines[0]
}
