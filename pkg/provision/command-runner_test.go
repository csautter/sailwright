package provision

import (
	"log"
	"os"
	"reflect"
	"runtime"
	"slices"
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
// into the logs, including the command summary; the line observer gets raw lines.
func TestRunCommandWithStreamingLogsRedactsCredentialEnv(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sh is not available on windows")
	}
	becomePass := "synthetic two words"
	sudoPass := "synthetic-sudo-cred-97"
	t.Setenv("ANSIBLE_BECOME_PASS", becomePass)
	t.Setenv("ANSIBLE_BECOME_PASSWORD_FILE", "/synthetic/become-file")

	var logOutput strings.Builder
	log.SetOutput(&logOutput)
	defer log.SetOutput(os.Stderr)

	var mu sync.Mutex
	var observed []string
	script := `echo "become=$ANSIBLE_BECOME_PASS"; echo "sudo=$ANSIBLE_SUDO_PASS" 1>&2; echo "custom=$CUSTOM_PASS file=$ANSIBLE_BECOME_PASSWORD_FILE"`
	// The quoted key/value extra var must not leave "words'" behind in the summary.
	extraVar := "ansible_password='" + becomePass + "'"
	err := runCommandWithStreamingLogsWithEnvAndObserver(
		t.TempDir(),
		30*time.Second,
		"sh",
		[]string{"-c", script, "sh", "-e", extraVar, sudoPass},
		[]string{"ANSIBLE_SUDO_PASS=" + sudoPass, "CUSTOM_PASS=synthetic-custom-13"},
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
	logged := logOutput.String()
	for _, leak := range []string{"two words", "words'", sudoPass} {
		if strings.Contains(logged, leak) {
			t.Fatalf("log output contains %q:\n%s", leak, logged)
		}
	}
	for _, want := range []string{
		"stdout: become=***REDACTED***",
		"stderr: sudo=***REDACTED***",
		// Only the two sudo password variables are redacted; a path is no secret.
		"stdout: custom=synthetic-custom-13 file=/synthetic/become-file",
		"Command finished successfully: sh [-c " + script + " sh -e ansible_password=***REDACTED*** ***REDACTED***]",
	} {
		if !strings.Contains(logged, want) {
			t.Fatalf("expected log output to contain %q:\n%s", want, logged)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Contains(observed, "become="+becomePass) {
		t.Fatalf("the observer must get the raw line, got %q", observed)
	}

	err = runCommandWithStreamingLogsWithEnv(t.TempDir(), 30*time.Second, "sh", []string{"-c", "exit 3", becomePass}, nil, "[test]")
	if err == nil || strings.Contains(err.Error(), becomePass) || !strings.Contains(err.Error(), "***REDACTED***") {
		t.Fatalf("expected a redacted exit summary, got %v", err)
	}
}

// TestNewCredentialEnvRedactorMinimumLength: values shorter than four characters,
// counted in runes, are not redacted.
func TestNewCredentialEnvRedactorMinimumLength(t *testing.T) {
	for value, redacted := range map[string]bool{"abc": false, "abcd": true, "äöü": false, "äöüß": true} {
		redact := newCredentialEnvRedactor([]string{"ANSIBLE_SUDO_PASS=" + value})
		got := "x " + value + " y"
		if redact != nil {
			got = redact(got)
		}
		if strings.Contains(got, value) == redacted {
			t.Fatalf("value %q: got %q, want redacted=%t", value, got, redacted)
		}
	}
	if redact := newCredentialEnvRedactor([]string{"CUSTOM_PASS=synthetic-custom", "ANSIBLE_BECOME_PASSWORD_FILE=/tmp/pw"}); redact != nil {
		t.Fatal("only ANSIBLE_BECOME_PASS and ANSIBLE_SUDO_PASS are redacted")
	}
}
