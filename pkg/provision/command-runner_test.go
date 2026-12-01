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

// clearCredentialEnv isolates a test from sudo credential variables set in the
// environment that runs the tests; cases set their own values afterwards.
func clearCredentialEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{"ANSIBLE_BECOME_PASSWORD_FILE", "ANSIBLE_BECOME_PASS", "ANSIBLE_SUDO_PASS"} {
		t.Setenv(name, "")
	}
}

// TestLogStreamLinesRedactsMultilineCredential: a credential containing a line
// break is logged as successive lines; each fragment is redacted.
func TestLogStreamLinesRedactsMultilineCredential(t *testing.T) {
	var logOutput strings.Builder
	log.SetOutput(&logOutput)
	defer log.SetOutput(os.Stderr)

	secret := "synthetic-first\r\nsynthetic-second"
	redactor := newCredentialEnvRedactor([]string{"ANSIBLE_BECOME_PASS=" + secret})
	var observed []string
	logStreamLinesRedacted(strings.NewReader("pass="+secret+" end\n"), "[p]", "stdout", redactor, func(line string) {
		observed = append(observed, line)
	})

	logged := logOutput.String()
	for _, leak := range []string{"synthetic-first", "synthetic-second"} {
		if strings.Contains(logged, leak) {
			t.Fatalf("log output contains %q:\n%s", leak, logged)
		}
	}
	for _, want := range []string{"stdout: pass=***REDACTED***", "stdout: ***REDACTED*** end"} {
		if !strings.Contains(logged, want) {
			t.Fatalf("expected log output to contain %q:\n%s", want, logged)
		}
	}
	if !slices.Equal(observed, []string{"pass=synthetic-first", "synthetic-second end"}) {
		t.Fatalf("the observer must get the raw lines, got %q", observed)
	}
}

// TestLogStreamLinesRedactsCredentialAtTruncation: a credential that straddles
// the line length cap leaves no prefix in the truncated log line.
func TestLogStreamLinesRedactsCredentialAtTruncation(t *testing.T) {
	secret := "synthetic-straddling-credential"
	redactor := newCredentialEnvRedactor([]string{"ANSIBLE_SUDO_PASS=" + secret})
	for _, cut := range []int{1, 4, len(secret) / 2, len(secret) - 1} {
		var logOutput strings.Builder
		log.SetOutput(&logOutput)

		line := strings.Repeat("x", scannerMaxBufferSize-cut) + secret + " tail"
		var observed string
		logStreamLinesRedacted(strings.NewReader(line+"\n"), "[p]", "stdout", redactor, func(raw string) { observed = raw })
		log.SetOutput(os.Stderr)

		logged := logOutput.String()
		if !strings.Contains(logged, "[line truncated]") || !strings.HasSuffix(strings.TrimSuffix(logged, " [line truncated]\n"), "x") {
			t.Fatalf("cut %d: expected the truncated line to end before the credential, got suffix %q", cut, logged[len(logged)-64:])
		}
		if observed != line[:scannerMaxBufferSize] {
			t.Fatalf("cut %d: the observer must get the raw truncated line", cut)
		}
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
	clearCredentialEnv(t)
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
		got := newCredentialEnvRedactor([]string{"ANSIBLE_SUDO_PASS=" + value}).redact("x " + value + " y")
		if strings.Contains(got, value) == redacted {
			t.Fatalf("value %q: got %q, want redacted=%t", value, got, redacted)
		}
	}
	if redactor := newCredentialEnvRedactor([]string{"CUSTOM_PASS=synthetic-custom", "ANSIBLE_BECOME_PASSWORD_FILE=/tmp/pw"}); redactor != nil {
		t.Fatal("only ANSIBLE_BECOME_PASS and ANSIBLE_SUDO_PASS are redacted")
	}
}
