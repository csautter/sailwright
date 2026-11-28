package deploy

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestUtmAppleScriptQueryRetry(t *testing.T) {
	commandErr := errors.New("exit status 1")
	for _, tc := range []struct {
		name   string
		output string
		err    error
		retry  bool
	}{
		{"application not running", "38:113: execution error: Das Programm läuft nicht. (-600)\n", commandErr, true},
		{"connection invalid", "execution error: (-609)", commandErr, true},
		{"Apple event timeout", "execution error: (-1712)", commandErr, true},
		{"command timeout", "", fmt.Errorf("command failed: %w", context.DeadlineExceeded), true},
		{"non-transient error", "execution error: (-1743)", commandErr, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls, sleeps := 0, 0
			stubUtmAutomation(t, func(_ string, timeout time.Duration, executable string, _ []string) (string, error) {
				calls++
				if timeout != utmQueryCommandTimeout || executable != "osascript" {
					t.Fatalf("unexpected command %s with timeout %s", executable, timeout)
				}
				if calls == 1 {
					return tc.output, tc.err
				}
				return "started", nil
			}, func(time.Duration) { sleeps++ })

			output, err := runUtmAppleScriptQuery([]string{`tell application "UTM" to get name`})
			if tc.retry {
				if err != nil || output != "started" || calls != 2 || sleeps != 1 {
					t.Fatalf("query returned (%q, %v) after %d calls and %d sleeps", output, err, calls, sleeps)
				}
			} else if !errors.Is(err, tc.err) || calls != 1 || sleeps != 0 {
				t.Fatalf("query returned %v after %d calls and %d sleeps", err, calls, sleeps)
			}
		})
	}
}

func TestUtmAppleScriptPersistentError(t *testing.T) {
	transient := errors.New("exit status 1")
	for _, tc := range []struct {
		name         string
		run          func([]string) (string, error)
		wantAttempts int
		wantTimeout  time.Duration
	}{
		{"query", runUtmAppleScriptQuery, utmQueryAttempts, 15 * time.Second},
		{"mutation", runUtmAppleScript, 1, utmAutomationCommandTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls, sleeps := 0, 0
			stubUtmAutomation(t, func(_ string, timeout time.Duration, _ string, _ []string) (string, error) {
				calls++
				if timeout != tc.wantTimeout {
					t.Fatalf("attempt %d used timeout %s, want %s", calls, timeout, tc.wantTimeout)
				}
				return "execution error: (-600)", transient
			}, func(time.Duration) { sleeps++ })
			_, err := tc.run([]string{"script"})
			if !errors.Is(err, transient) || calls != tc.wantAttempts || sleeps != tc.wantAttempts-1 {
				t.Fatalf("script returned %v after %d calls and %d sleeps", err, calls, sleeps)
			}
		})
	}
}

func stubUtmAutomation(t *testing.T, run func(string, time.Duration, string, []string) (string, error), sleep func(time.Duration)) {
	t.Helper()
	oldRun, oldSleep := runUtmAutomationCommand, sleepBeforeUtmQueryRetry
	t.Cleanup(func() { runUtmAutomationCommand, sleepBeforeUtmQueryRetry = oldRun, oldSleep })
	runUtmAutomationCommand, sleepBeforeUtmQueryRetry = run, sleep
}
