package provision

import (
	"fmt"
	"io"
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

// setSuppressedOutputTerminal replaces the terminal that shows unlogged child
// output for one test; nil means stderr is not a terminal.
func setSuppressedOutputTerminal(t *testing.T, writer io.Writer) {
	t.Helper()
	previous := suppressedOutputTerminal
	suppressedOutputTerminal = func() io.Writer { return writer }
	t.Cleanup(func() { suppressedOutputTerminal = previous })
}

// syncBuffer is a strings.Builder that is safe for the two stream goroutines.
type syncBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestRunCommandWithStreamingLogsShowsSuppressedOutputOnTerminal: while a sudo
// password variable is set, a terminal on stderr still shows every child line
// (with the truncation suffix), and the log gets only the notice and the
// masked command summary.
func TestRunCommandWithStreamingLogsShowsSuppressedOutputOnTerminal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sh is not available on windows")
	}
	clearCredentialEnv(t)
	t.Setenv("ANSIBLE_BECOME_PASS", "synthetic-become-41")
	var terminal syncBuffer
	setSuppressedOutputTerminal(t, &terminal)

	var logOutput strings.Builder
	log.SetOutput(&logOutput)
	defer log.SetOutput(os.Stderr)

	script := fmt.Sprintf(`m=marker; echo preview-$m; echo failure-$m 1>&2; head -c %d /dev/zero | tr '\000' x; echo`, scannerMaxBufferSize+10)
	err := runCommandWithStreamingLogsWithEnv(t.TempDir(), 30*time.Second, "sh",
		[]string{"-c", script, "sh", "synthetic-become-41"}, nil, "[p]")
	if err != nil {
		t.Fatalf("expected command to succeed, got %v", err)
	}

	shown := terminal.String()
	for _, want := range []string{"preview-marker\n", "failure-marker\n", strings.Repeat("x", scannerMaxBufferSize) + " [line truncated]\n"} {
		if !strings.Contains(shown, want) {
			t.Fatalf("expected the terminal to show %.40q, got %d bytes", want, len(shown))
		}
	}
	logged := logOutput.String()
	lines := strings.Split(strings.TrimSpace(logged), "\n")
	if len(lines) != 2 ||
		!strings.Contains(lines[0], "[p] output of this command is not logged because a sudo password variable") ||
		!strings.Contains(lines[1], "Command finished successfully: sh [-c") ||
		!strings.Contains(lines[1], "***REDACTED***") ||
		strings.Contains(logged, "-marker") || strings.Contains(logged, "synthetic-become-41") {
		t.Fatalf("expected only the notice and the masked summary in the log, got:\n%.500s", logged)
	}
}

// TestRunCommandWithStreamingLogsShowsNothingWithoutTerminal: when stderr is
// redirected (a file, a pipe or a gateway job log), suppressed output is not
// written anywhere.
func TestRunCommandWithStreamingLogsShowsNothingWithoutTerminal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sh is not available on windows")
	}
	clearCredentialEnv(t)
	t.Setenv("ANSIBLE_SUDO_PASS", "synthetic-sudo-42")

	redirected, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = redirected.Close() }()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close(); _ = writer.Close() }()
	if terminalWriter(writer) != nil || terminalWriter(nil) != nil {
		t.Fatal("a pipe is not a terminal")
	}
	setSuppressedOutputTerminal(t, terminalWriter(redirected))

	var logOutput strings.Builder
	log.SetOutput(&logOutput)
	defer log.SetOutput(os.Stderr)

	if err := runCommandWithStreamingLogs(t.TempDir(), 30*time.Second, "sh", []string{"-c", "m=marker; echo preview-$m; echo failure-$m 1>&2"}, "[p]"); err != nil {
		t.Fatalf("expected command to succeed, got %v", err)
	}
	if info, err := redirected.Stat(); err != nil || info.Size() != 0 {
		t.Fatalf("expected nothing written to a redirected stderr, got %v, %v", info, err)
	}
	if strings.Contains(logOutput.String(), "-marker") {
		t.Fatalf("log output contains child output:\n%s", logOutput.String())
	}
}

// TestRunCommandWithStreamingLogsSuppressesOutputWithCredentialEnv: a child
// that echoes a sudo password variable (as Ansible does with ANSIBLE_DEBUG=1)
// must not leak any part of it into the logs, whether the value is short,
// multiline or longer than the line cap. The command summary masks the value,
// and the line observer still gets the raw lines.
func TestRunCommandWithStreamingLogsSuppressesOutputWithCredentialEnv(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sh is not available on windows")
	}
	cases := []struct {
		name, variable, value string
		pad                   int // bytes printed before the value on its line
		viaExtraEnv           bool
	}{
		{name: "single line", variable: "ANSIBLE_BECOME_PASS", value: "synthetic two words"},
		{name: "short", variable: "ANSIBLE_SUDO_PASS", value: "ab"},
		{name: "multiline", variable: "ANSIBLE_BECOME_PASS", value: "ab\r\nsynthetic-tail"},
		{name: "crossing the line cap", variable: "ANSIBLE_SUDO_PASS", value: "synthetic-" + strings.Repeat("L", 4096), pad: scannerMaxBufferSize - 2048},
		{name: "extra env", variable: "ANSIBLE_SUDO_PASS", value: "synthetic-sudo-cred-97", viaExtraEnv: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearCredentialEnv(t)
			setSuppressedOutputTerminal(t, nil)
			var extraEnv []string
			if tc.viaExtraEnv {
				extraEnv = []string{tc.variable + "=" + tc.value}
			} else {
				t.Setenv(tc.variable, tc.value)
			}

			var logOutput strings.Builder
			log.SetOutput(&logOutput)
			defer log.SetOutput(os.Stderr)

			var mu sync.Mutex
			var observed []string
			script := fmt.Sprintf(`head -c %d /dev/zero | tr '\000' x; printf 'pass=%%s end\n' "$%s"; printf 'err=%%s\n' "$%s" 1>&2`, tc.pad, tc.variable, tc.variable)
			err := runCommandWithStreamingLogsWithEnvAndObserver(t.TempDir(), 30*time.Second, "sh",
				[]string{"-c", script, "sh", "ansible_password='" + tc.value + "'"}, extraEnv, "[p]",
				func(line string) {
					mu.Lock()
					observed = append(observed, line)
					mu.Unlock()
				})
			if err != nil {
				t.Fatalf("expected command to succeed, got %v", err)
			}
			logged := logOutput.String()
			fragments := strings.FieldsFunc(tc.value, func(r rune) bool { return r == '\r' || r == '\n' })
			for _, fragment := range fragments {
				// Short fragments occur in ordinary words; check them with their context.
				if strings.Contains(logged, "="+fragment) || len(fragment) >= 4 && strings.Contains(logged, fragment) {
					t.Fatalf("log output contains %q:\n%.300s", fragment, logged)
				}
			}
			for _, leak := range []string{"[p] stdout", "[p] stderr", "xxxx"} {
				if strings.Contains(logged, leak) {
					t.Fatalf("log output contains child output %q:\n%.300s", leak, logged)
				}
			}
			if !strings.Contains(logged, "[p] output of this command is not logged because a sudo password variable") {
				t.Fatalf("expected the notice in the log:\n%.300s", logged)
			}
			wantLine := strings.Repeat("x", tc.pad) + "pass=" + fragments[0]
			if len(fragments) == 1 {
				wantLine += " end"
			}
			wantLine = wantLine[:min(len(wantLine), scannerMaxBufferSize)]
			mu.Lock()
			defer mu.Unlock()
			if !slices.Contains(observed, wantLine) || !slices.Contains(observed, "err="+fragments[0]) {
				t.Fatalf("the observer must get the raw lines, got %d lines", len(observed))
			}
		})
	}
}

// TestRunCommandWithStreamingLogsLogsOutputWithoutCredentialEnv: without the
// sudo password variables, output is logged as before and other variables
// (such as a password file path) do not suppress it.
func TestRunCommandWithStreamingLogsLogsOutputWithoutCredentialEnv(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sh is not available on windows")
	}
	clearCredentialEnv(t)
	t.Setenv("ANSIBLE_BECOME_PASSWORD_FILE", "/synthetic/become-file")
	var terminal syncBuffer
	setSuppressedOutputTerminal(t, &terminal)

	var logOutput strings.Builder
	log.SetOutput(&logOutput)
	defer log.SetOutput(os.Stderr)

	script := `echo "file=$ANSIBLE_BECOME_PASSWORD_FILE custom=$CUSTOM_PASS"; echo oops 1>&2`
	err := runCommandWithStreamingLogsWithEnv(t.TempDir(), 30*time.Second, "sh", []string{"-c", script}, []string{"CUSTOM_PASS=synthetic-custom-13"}, "[p]")
	if err != nil {
		t.Fatalf("expected command to succeed, got %v", err)
	}
	logged := logOutput.String()
	for _, want := range []string{"[p] stdout: file=/synthetic/become-file custom=synthetic-custom-13", "[p] stderr: oops"} {
		if !strings.Contains(logged, want) {
			t.Fatalf("expected log output to contain %q:\n%s", want, logged)
		}
	}
	if strings.Contains(logged, "not logged") {
		t.Fatalf("unexpected notice:\n%s", logged)
	}
	if shown := terminal.String(); shown != "" {
		t.Fatalf("logged output must not also be written to the terminal, got %q", shown)
	}
}

// TestCommandArgsForLogsMasksCredentials: credential values of at least four
// runes are masked in command summaries before the key/value patterns run,
// so a quoted value with spaces leaves nothing behind.
func TestCommandArgsForLogsMasksCredentials(t *testing.T) {
	clearCredentialEnv(t)
	becomePass := "synthetic two words"
	credentials := credentialEnvValues([]string{
		"ANSIBLE_BECOME_PASS=" + becomePass,
		"ANSIBLE_SUDO_PASS=synthetic",
		"ANSIBLE_BECOME_PASSWORD_FILE=/tmp/pw",
		"CUSTOM_PASS=synthetic-custom",
	})
	if !slices.Equal(credentials, []string{becomePass, "synthetic"}) {
		t.Fatalf("only ANSIBLE_BECOME_PASS and ANSIBLE_SUDO_PASS count, got %q", credentials)
	}
	got := commandArgsForLogs([]string{"-e", "ansible_password='" + becomePass + "'", becomePass, "synthetic-custom", "/tmp/pw"}, credentials)
	want := []string{"-e", "ansible_password=***REDACTED***", "***REDACTED***", "***REDACTED***-custom", "/tmp/pw"}
	if !slices.Equal(got, want) {
		t.Fatalf("expected %q, got %q", want, got)
	}
	for value, masked := range map[string]bool{"abc": false, "abcd": true, "äöü": false, "äöüß": true} {
		got := commandArgsForLogs([]string{"x " + value + " y"}, []string{value})[0]
		if strings.Contains(got, value) == masked {
			t.Fatalf("value %q: got %q, want masked=%t", value, got, masked)
		}
	}

	if runtime.GOOS == "windows" {
		return
	}
	t.Setenv("ANSIBLE_BECOME_PASS", becomePass)
	err := runCommandWithStreamingLogs(t.TempDir(), 30*time.Second, "sh", []string{"-c", "exit 3", becomePass}, "[test]")
	if err == nil || strings.Contains(err.Error(), becomePass) || !strings.Contains(err.Error(), "***REDACTED***") {
		t.Fatalf("expected a masked exit summary, got %v", err)
	}
}
