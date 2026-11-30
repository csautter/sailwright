package provision

import (
	"errors"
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

	ansiColoredOutput := `PLAY [all] *********************************************************************

TASK [Gathering Facts] *********************************************************
ok: [localhost]

PLAY RECAP *********************************************************************
\x1b[1;34mlocalhost\x1b[0m                  : \x1b[1;32mok=2\x1b[0m    \x1b[1;33mchanged=0\x1b[0m    unreachable=0    failed=0    skipped=0    rescued=0    ignored=0
`

	tests := []struct {
		name        string
		output      string
		wantNoHosts bool
	}{
		{name: "real run with no matched host", output: ansibleNoHostsOutput, wantNoHosts: true},
		{name: "check mode with no matched host", output: ansibleNoHostsOutput, wantNoHosts: true},
		{name: "normal run with matched host", output: normalOutput, wantNoHosts: false},
		{name: "multi-play run with one skipped play and one matched host", output: multiPlayOutput, wantNoHosts: false},
		{name: "ansi colored recap host line", output: ansiColoredOutput, wantNoHosts: false},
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
