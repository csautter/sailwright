package provision

import (
	"log"
	"os"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSanitizeCommandArgsForLogsRedactsURLCredentials(t *testing.T) {
	args := []string{
		"clone",
		"https://token@example.test/org/private.git",
		"ssh://git:secret@example.test/org/private.git",
		"https://example.test/org/public.git",
	}

	got := sanitizeCommandArgsForLogs(args)
	want := []string{
		"clone",
		"https://***REDACTED***@example.test/org/private.git",
		"ssh://***REDACTED***@example.test/org/private.git",
		"https://example.test/org/public.git",
	}

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("expected sanitized args %v, got %v", want, got)
	}
}

func TestLogStreamLines_TruncatesOverlongLinesAndKeepsReading(t *testing.T) {
	var logOutput strings.Builder
	log.SetOutput(&logOutput)
	defer log.SetOutput(os.Stderr)

	long := strings.Repeat("x", scannerMaxBufferSize*2)
	logStreamLines(strings.NewReader("before\n"+long+"\nafter\n"), "[p]", "stdout", nil)

	out := logOutput.String()
	for _, want := range []string{"[p] stdout: before", "[line truncated]", "[p] stdout: after"} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected log output to contain %q", want)
		}
	}
	if strings.Contains(out, "scanner error") || len(out) > scannerMaxBufferSize+1024 {
		t.Fatalf("unexpected log output size %d", len(out))
	}
}

// TestRunCommandWithStreamingLogsRedactsCredentialEnv: a child that echoes the raw
// sudo password variables (as Ansible does with ANSIBLE_DEBUG=1) must not leak them
// into the logs or the line observer.
func TestRunCommandWithStreamingLogsRedactsCredentialEnv(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sh is not available on windows")
	}
	becomePass := "synthetic-become-cred-41"
	sudoPass := "synthetic-sudo-cred-97"
	extraPass := "synthetic-extra-cred-13"
	t.Setenv("ANSIBLE_BECOME_PASS", becomePass)
	t.Setenv("ANSIBLE_SUDO_PASS", sudoPass)

	var logOutput strings.Builder
	log.SetOutput(&logOutput)
	defer log.SetOutput(os.Stderr)

	var mu sync.Mutex
	var observed []string
	err := runCommandWithStreamingLogsWithEnvAndObserver(
		t.TempDir(),
		30*time.Second,
		"sh",
		[]string{"-c", `echo "become=$ANSIBLE_BECOME_PASS"; echo "sudo=$ANSIBLE_SUDO_PASS" 1>&2; echo "extra=$CUSTOM_PASS"`},
		[]string{"CUSTOM_PASS=" + extraPass},
		"[local:debian:provision]",
		func(line string) {
			mu.Lock()
			observed = append(observed, line)
			mu.Unlock()
		},
	)
	if err != nil {
		t.Fatalf("expected command to succeed, got %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	captured := logOutput.String() + "\n" + strings.Join(observed, "\n")
	for name, secret := range map[string]string{"ANSIBLE_BECOME_PASS": becomePass, "ANSIBLE_SUDO_PASS": sudoPass, "CUSTOM_PASS": extraPass} {
		if strings.Contains(captured, secret) {
			t.Fatalf("captured output contains the value of %s", name)
		}
	}
	for _, want := range []string{"stdout: become=***REDACTED***", "stderr: sudo=***REDACTED***", "stdout: extra=***REDACTED***"} {
		if !strings.Contains(logOutput.String(), want) {
			t.Fatalf("expected log output to contain %q", want)
		}
	}
}
