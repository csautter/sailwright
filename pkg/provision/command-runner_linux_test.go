package provision

import (
	"fmt"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// TestSuppressedOutputReachesRealTerminal runs a command with a sudo password
// variable set and a real pseudo-terminal as the display: the terminal shows
// the child lines, the log only the notice and the masked summary.
func TestSuppressedOutputReachesRealTerminal(t *testing.T) {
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

	terminal := terminalWriter(pts)
	if terminal == nil {
		t.Fatal("expected a pseudo-terminal to count as a terminal")
	}
	clearCredentialEnv(t)
	t.Setenv("ANSIBLE_BECOME_PASS", "synthetic-become-43")
	setSuppressedOutputTerminal(t, terminal)

	var logOutput strings.Builder
	log.SetOutput(&logOutput)
	defer log.SetOutput(os.Stderr)

	shown := make(chan string, 1)
	go func() {
		var seen strings.Builder
		buffer := make([]byte, 4096)
		for !strings.Contains(seen.String(), "preview-marker") || !strings.Contains(seen.String(), "failure-marker") {
			n, err := ptmx.Read(buffer)
			seen.Write(buffer[:n])
			if err != nil {
				break
			}
		}
		shown <- seen.String()
	}()

	if err := runCommandWithStreamingLogs(t.TempDir(), 30*time.Second, "sh", []string{"-c", "m=marker; echo preview-$m; echo failure-$m 1>&2"}, "[p]"); err != nil {
		t.Fatalf("expected command to succeed, got %v", err)
	}
	select {
	case got := <-shown:
		if !strings.Contains(got, "preview-marker") || !strings.Contains(got, "failure-marker") {
			t.Fatalf("expected both markers on the terminal, got %q", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the terminal did not show the child output")
	}
	logged := logOutput.String()
	if strings.Contains(logged, "-marker") || !strings.Contains(logged, "is not logged because a sudo password variable") {
		t.Fatalf("expected only the notice and the summary in the log, got:\n%s", logged)
	}
}
