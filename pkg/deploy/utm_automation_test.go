package deploy

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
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

// Consecutive slow registration, path and status queries each time out once
// before succeeding. Together they would take about 49 seconds; the shared
// inspection budget stops the inspection at 40 seconds with an error that
// listings report as an unknown row.
func TestUtmInspectionSharesOneQueryBudget(t *testing.T) {
	vm, bundle, _ := mockMacOSLifecycle(t)
	writeMacFixture(t, filepath.Join(bundle, "config.plist"), newUtmID)
	now := time.Unix(1_700_000_000, 0)
	oldNow := utmQueryNow
	t.Cleanup(func() { utmQueryNow = oldNow })
	utmQueryNow = func() time.Time { return now }

	var queries []string
	slow := true
	stubUtmAutomation(t, func(_ string, timeout time.Duration, _ string, args []string) (string, error) {
		script := strings.Join(args, " ")
		if timeout <= 0 || timeout > utmQueryCommandTimeout {
			t.Fatalf("query timeout %s outside (0, %s]", timeout, utmQueryCommandTimeout)
		}
		if slow {
			slow = false
			now = now.Add(timeout)
			return "", fmt.Errorf("command timed out: %w", context.DeadlineExceeded)
		}
		slow = true
		now = now.Add(time.Second)
		switch {
		case strings.Contains(script, "every virtual machine whose name"):
			queries = append(queries, "registrations")
			return newUtmID + "\n", nil
		case strings.Contains(script, "POSIX path of (file of virtual machine"):
			queries = append(queries, "path")
			return bundle + "\n", nil
		case strings.Contains(script, "status of targetVM"):
			queries = append(queries, "status")
			return "started\n", nil
		}
		t.Fatalf("unexpected query %s", script)
		return "", nil
	}, func(d time.Duration) { now = now.Add(d) })

	start := now
	state, err := inspectUtmStartTarget(vm)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "budget exhausted") {
		t.Fatalf("inspection = %+v, %v; want budget exhaustion", state, err)
	}
	if elapsed := now.Sub(start); elapsed > utmInspectionBudget {
		t.Fatalf("inspection took %s, budget %s", elapsed, utmInspectionBudget)
	}
	if want := "registrations,path"; strings.Join(queries, ",") != want {
		t.Fatalf("completed queries %v, want %s", queries, want)
	}

	// An enclosing listing budget that is already spent stops the next target
	// before it queries UTM at all.
	queries = nil
	err = WithUtmQueryBudget(time.Second, func() error {
		now = now.Add(2 * time.Second)
		_, err := inspectUtmStartTarget(vm)
		return err
	})
	if !errors.Is(err, context.DeadlineExceeded) || len(queries) != 0 {
		t.Fatalf("spent listing budget: %v after queries %v", err, queries)
	}

	// Without an active budget a later inspection is unaffected.
	if _, err := inspectUtmStartTarget(vm); err != nil {
		t.Fatalf("budget leaked into a later inspection: %v", err)
	}
}

func TestUtmQueryBudgetOverlappingScopes(t *testing.T) {
	oldNow := utmQueryNow
	t.Cleanup(func() { utmQueryNow = oldNow })
	utmQueryNow = func() time.Time { return time.Unix(1_700_000_000, 0) }

	startBudget := func(budget time.Duration) func() {
		started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
		go func() {
			defer close(done)
			_ = WithUtmQueryBudget(budget, func() error {
				close(started)
				<-release
				return nil
			})
		}()
		<-started
		return sync.OnceFunc(func() {
			close(release)
			<-done
		})
	}
	check := func(t *testing.T, want time.Duration) {
		t.Helper()
		if got, ok := utmQueryTimeout(time.Hour); !ok || got != want {
			t.Errorf("timeout = %s, %t, want %s", got, ok, want)
		}
	}
	for _, firstExitsFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("first scope exits first=%t", firstExitsFirst), func(t *testing.T) {
			endFirst := startBudget(time.Second)
			defer endFirst()
			endSecond := startBudget(2 * time.Second)
			defer endSecond()
			check(t, time.Second)
			if firstExitsFirst {
				endFirst()
				check(t, 2*time.Second)
				endSecond()
			} else {
				endSecond()
				check(t, time.Second)
				endFirst()
			}
			check(t, time.Hour)
		})
	}
}

func TestBinaryUtmNetworkInspectionUsesRemainingListingBudget(t *testing.T) {
	vm, bundle, _ := mockMacOSLifecycle(t)
	writeMacFixture(t, filepath.Join(bundle, "config.plist"), "bplist00fixture")
	now := time.Unix(1_700_000_000, 0)
	oldNow, oldRun := utmQueryNow, runNetworkCommand
	t.Cleanup(func() { utmQueryNow, runNetworkCommand = oldNow, oldRun })
	utmQueryNow = func() time.Time { return now }
	var timeouts []time.Duration
	runNetworkCommand = func(_ string, timeout time.Duration, _ string, _ []string) (string, error) {
		timeouts = append(timeouts, timeout)
		now = now.Add(timeout)
		return `<plist><dict><key>Network</key><array><dict><key>Mode</key><string>Shared</string></dict></array></dict></plist>`, nil
	}

	_ = WithUtmQueryBudget(2*time.Second, func() error {
		if got := InspectNetworkMode(vm, false); got.Mode != "nat" {
			t.Errorf("first row = %+v, want nat", got)
		}
		if got := InspectNetworkMode(vm, false); got.Mode != "unknown" || !strings.Contains(got.Detail, "budget exhausted") {
			t.Errorf("late row = %+v, want exhausted budget", got)
		}
		return nil
	})
	if len(timeouts) != 1 || timeouts[0] != 2*time.Second {
		t.Fatalf("conversion timeouts = %v, want one two-second conversion", timeouts)
	}
}
