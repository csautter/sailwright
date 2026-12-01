package provision

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

const ansibleNoHostsOutput = `[WARNING]: Could not match supplied host pattern, ignoring: localhost

PLAY [all] *********************************************************************
skipping: no hosts matched

PLAY RECAP *********************************************************************
`

func feedDetectorLines(t *testing.T, detector *ansibleNoHostsDetector, output string) {
	t.Helper()
	for _, line := range strings.Split(output, "\n") {
		detector.observe(line)
	}
}

// ansibleColoredLine wraps text the way ansible's stringc does when
// ANSIBLE_FORCE_COLOR is set.
func ansibleColoredLine(colorCode, text string) string {
	return "\x1b[" + colorCode + "m" + text + "\x1b[0m"
}

// ansibleColoredRecapLine builds a PLAY RECAP host line in the format of the
// default callback with color enabled: the host is colored first and then
// padded to 37 characters (hostcolor), and non-zero counters are colored
// including their padding (colorize).
func ansibleColoredRecapLine(host string, ok int) string {
	hostPart := fmt.Sprintf("%-37s", ansibleColoredLine("0;32", host))
	okPart := ansibleColoredLine("0;32", fmt.Sprintf("ok=%-4d", ok))
	return hostPart + " : " + okPart + " changed=0    unreachable=0    failed=0    skipped=0    rescued=0    ignored=0   "
}

func TestAnsibleNoHostsDetector_MatchedNoHosts(t *testing.T) {
	normalOutput := `PLAY [all] *********************************************************************

TASK [Gathering Facts] *********************************************************
ok: [localhost]

PLAY RECAP *********************************************************************
localhost                  : ok=2    changed=0    unreachable=0    failed=0    skipped=0    rescued=0    ignored=0
`

	multiPlayOutput := `PLAY [first] *******************************************************************
skipping: no hosts matched

PLAY [second] ******************************************************************

TASK [Do something] ************************************************************
ok: [localhost]

PLAY RECAP *********************************************************************
localhost                  : ok=1    changed=0    unreachable=0    failed=0    skipped=0    rescued=0    ignored=0
`

	coloredNoHostsOutput := "\x1b[1;35m[WARNING]: Could not match supplied host pattern, ignoring: localhost\x1b[0m\n" +
		"\n" +
		"PLAY [all] *********************************************************************\n" +
		ansibleColoredLine("0;36", "skipping: no hosts matched") + "\n" +
		"\n" +
		"PLAY RECAP *********************************************************************\n"

	coloredMultiPlayOutput := "PLAY [first] *******************************************************************\n" +
		ansibleColoredLine("0;36", "skipping: no hosts matched") + "\n" +
		"\n" +
		"PLAY [second] ******************************************************************\n" +
		"\n" +
		"TASK [Do something] ************************************************************\n" +
		ansibleColoredLine("0;32", "ok: [localhost]") + "\n" +
		"\n" +
		"PLAY RECAP *********************************************************************\n" +
		ansibleColoredRecapLine("localhost", 1) + "\n"

	tests := []struct {
		name        string
		output      string
		wantNoHosts bool
	}{
		// Check mode (--check) prints identical lines, so it needs no separate case.
		{name: "run with no matched host", output: ansibleNoHostsOutput, wantNoHosts: true},
		{name: "normal run with matched host", output: normalOutput, wantNoHosts: false},
		{name: "multi-play run with one skipped play and one matched host", output: multiPlayOutput, wantNoHosts: false},
		{name: "colored run with no matched host", output: coloredNoHostsOutput, wantNoHosts: true},
		{name: "colored multi-play run with one skipped play and one matched host", output: coloredMultiPlayOutput, wantNoHosts: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			detector := &ansibleNoHostsDetector{}
			feedDetectorLines(t, detector, test.output)

			if got := detector.matchedNoHosts(); got != test.wantNoHosts {
				t.Fatalf("matchedNoHosts() = %v, want %v", got, test.wantNoHosts)
			}
		})
	}
}

func TestAnsibleNoHostsDetector_ObserveIsConcurrentSafe(t *testing.T) {
	detector := &ansibleNoHostsDetector{}

	recapLine := "localhost                  : ok=2    changed=0    unreachable=0    failed=0    skipped=0    rescued=0    ignored=0"
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 1000 {
				detector.observe("skipping: no hosts matched")
				detector.observe(recapLine)
			}
		}()
	}
	wg.Wait()

	if detector.matchedNoHosts() {
		t.Fatal("expected recap host lines to suppress the no-hosts verdict")
	}
}

func TestAnsibleProvisionRunResult(t *testing.T) {
	args := []string{"playbooks/setup.yml", "-i", "./inventory/localhost.yaml", "-l", "localhost"}
	commandErr := errors.New("exit status 2")

	tests := []struct {
		name         string
		runErr       error
		output       string
		wantErr      error
		wantNoHosts  bool
		wantNilError bool
	}{
		{name: "command failure wins over no matched host", runErr: commandErr, output: ansibleNoHostsOutput, wantErr: commandErr},
		{name: "command failure with matched host", runErr: commandErr, output: ansibleColoredRecapLine("localhost", 1), wantErr: commandErr},
		{name: "successful run with no matched host", output: ansibleNoHostsOutput, wantNoHosts: true},
		{name: "successful run with matched host", output: ansibleColoredRecapLine("localhost", 2), wantNilError: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			detector := &ansibleNoHostsDetector{}
			feedDetectorLines(t, detector, test.output)

			err := ansibleProvisionRunResult(test.runErr, detector, args)

			switch {
			case test.wantNilError:
				if err != nil {
					t.Fatalf("expected nil error, got %v", err)
				}
			case test.wantNoHosts:
				if !errors.Is(err, errAnsibleNoHostsMatched) {
					t.Fatalf("expected error wrapping errAnsibleNoHostsMatched, got %v", err)
				}
			default:
				if err != test.wantErr {
					t.Fatalf("expected command error %v returned unchanged, got %v", test.wantErr, err)
				}
			}
		})
	}
}

func TestAnsibleNoHostsMatchedError(t *testing.T) {
	t.Run("inventory and limit from args", func(t *testing.T) {
		err := ansibleNoHostsMatchedError([]string{
			"playbooks/setup.yml", "-i", "./inventory/localhost.yaml", "-l", "localhost", "--check",
		})

		if !errors.Is(err, errAnsibleNoHostsMatched) {
			t.Fatalf("expected error to wrap errAnsibleNoHostsMatched, got %v", err)
		}

		message := err.Error()
		for _, want := range []string{
			`inventory "./inventory/localhost.yaml"`,
			`host pattern "localhost"`,
			"nothing was provisioned",
		} {
			if !strings.Contains(message, want) {
				t.Fatalf("expected message to contain %q, got %q", want, message)
			}
		}
	})

	t.Run("attached short flag values", func(t *testing.T) {
		err := ansibleNoHostsMatchedError([]string{
			"playbooks/setup.yml", "-iinv.yml", "-llocalhost",
		})

		message := err.Error()
		for _, want := range []string{`inventory "inv.yml"`, `host pattern "localhost"`} {
			if !strings.Contains(message, want) {
				t.Fatalf("expected message to contain %q, got %q", want, message)
			}
		}
	})

	t.Run("long flag inventory without limit", func(t *testing.T) {
		err := ansibleNoHostsMatchedError([]string{
			"playbooks/setup.yml", "--inventory=custom.yml",
		})

		if !errors.Is(err, errAnsibleNoHostsMatched) {
			t.Fatalf("expected error to wrap errAnsibleNoHostsMatched, got %v", err)
		}

		message := err.Error()
		for _, want := range []string{"custom.yml", "the play's hosts"} {
			if !strings.Contains(message, want) {
				t.Fatalf("expected message to contain %q, got %q", want, message)
			}
		}
	})
}

func TestRunCommandWithStreamingLogsWithEnvAndObserver(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sh is not available on windows")
	}

	var mu sync.Mutex
	var observed []string
	observer := func(line string) {
		mu.Lock()
		observed = append(observed, line)
		mu.Unlock()
	}

	err := runCommandWithStreamingLogsWithEnvAndObserver(
		t.TempDir(),
		30*time.Second,
		"sh",
		[]string{"-c", "echo out-line; echo err-line 1>&2"},
		nil,
		"[test]",
		observer,
	)
	if err != nil {
		t.Fatalf("expected command to succeed, got %v", err)
	}

	mu.Lock()
	defer mu.Unlock()

	joined := strings.Join(observed, "\n")
	for _, want := range []string{"out-line", "err-line"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected observer to see %q, saw %q", want, joined)
		}
	}
}

func TestNoHostsDetectorSeesRawLinesThroughRedactingRunner(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sh is not available on windows")
	}
	// A credential value that collides with the no-hosts marker text.
	t.Setenv("ANSIBLE_BECOME_PASS", "hosts")

	detector := &ansibleNoHostsDetector{}
	runErr := runCommandWithStreamingLogsWithEnvAndObserver(
		t.TempDir(),
		30*time.Second,
		"sh",
		[]string{"-c", `printf '%s' "$1"`, "sh", ansibleNoHostsOutput},
		nil,
		"[test]",
		detector.observe,
	)
	err := ansibleProvisionRunResult(runErr, detector, []string{"playbook.yml"})
	if !errors.Is(err, errAnsibleNoHostsMatched) {
		t.Fatalf("expected errAnsibleNoHostsMatched, got %v", err)
	}
}
