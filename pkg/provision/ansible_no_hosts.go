package provision

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
)

// errAnsibleNoHostsMatched is returned when ansible-playbook printed
// "skipping: no hosts matched" and ran on no host at all. Ansible itself
// exits 0 in that case, so the streamed output must be inspected to tell a
// no-op run from a successful one.
var errAnsibleNoHostsMatched = errors.New("ansible-playbook matched no hosts")

var (
	ansibleNoHostsLine = "skipping: no hosts matched"

	// ansibleRecapHostLineRegex matches PLAY RECAP host lines such as
	// "localhost  : ok=2  changed=0  unreachable=0  failed=0  ...". Recap
	// host lines start at column 0.
	ansibleRecapHostLineRegex = regexp.MustCompile(`^\S.*\s:\s+ok=\d+\s+changed=\d+`)

	// ansiColorEscapeRegex matches ANSI color escape sequences such as
	// "\x1b[0m" and "\x1b[1;34m". They are stripped before matching so
	// colored output is detected the same way as plain output.
	ansiColorEscapeRegex = regexp.MustCompile(`\x1b\[[0-9;]*m`)
)

// ansibleNoHostsDetector inspects streamed ansible-playbook output to detect
// runs in which no host was matched. It is safe for concurrent use: observe
// may be called from multiple goroutines.
type ansibleNoHostsDetector struct {
	mu             sync.Mutex
	noHostsMatched bool
	recapHostLines int
}

func (d *ansibleNoHostsDetector) observe(line string) {
	stripped := ansiColorEscapeRegex.ReplaceAllString(line, "")

	d.mu.Lock()
	defer d.mu.Unlock()

	if strings.Contains(stripped, ansibleNoHostsLine) {
		d.noHostsMatched = true
	}
	if ansibleRecapHostLineRegex.MatchString(stripped) {
		d.recapHostLines++
	}
}

// matchedNoHosts reports whether ansible printed "skipping: no hosts matched"
// and no PLAY RECAP host line was observed, i.e. nothing ran on any host. A
// multi-play playbook in which one play is skipped but another ran on a host
// is not an error.
func (d *ansibleNoHostsDetector) matchedNoHosts() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.noHostsMatched && d.recapHostLines == 0
}

// ansibleProvisionRunResult decides the result of a finished ansible-playbook
// run. A command failure is returned unchanged; a successful run that matched
// no host fails with an error wrapping errAnsibleNoHostsMatched.
func ansibleProvisionRunResult(runErr error, detector *ansibleNoHostsDetector, args []string) error {
	if runErr != nil {
		return runErr
	}
	if detector.matchedNoHosts() {
		return ansibleNoHostsMatchedError(args)
	}
	return nil
}

// ansibleNoHostsMatchedError builds the error returned when ansible-playbook
// matched no host. It names the inventory and the host pattern from the
// ansible-playbook arguments (last occurrence wins) so the user can see why
// nothing was provisioned.
func ansibleNoHostsMatchedError(args []string) error {
	inventory := ""
	limit := ""

	for index, arg := range args {
		switch {
		case arg == "-i" || arg == "--inventory" || arg == "--inventory-file":
			if index+1 < len(args) {
				inventory = args[index+1]
			}
		case arg == "-l" || arg == "--limit":
			if index+1 < len(args) {
				limit = args[index+1]
			}
		case strings.HasPrefix(arg, "--inventory="):
			inventory = strings.TrimPrefix(arg, "--inventory=")
		case strings.HasPrefix(arg, "--limit="):
			limit = strings.TrimPrefix(arg, "--limit=")
		case strings.HasPrefix(arg, "-i") && !strings.HasPrefix(arg, "--"):
			inventory = strings.TrimPrefix(arg, "-i")
		case strings.HasPrefix(arg, "-l") && !strings.HasPrefix(arg, "--"):
			limit = strings.TrimPrefix(arg, "-l")
		}
	}

	inventoryPart := "inventory: ansible default"
	if inventory != "" {
		inventoryPart = fmt.Sprintf("inventory %q", inventory)
	}

	hostPatternPart := "host pattern: the play's hosts"
	if limit != "" {
		hostPatternPart = fmt.Sprintf("host pattern %q", limit)
	}

	return fmt.Errorf(
		"%w (%s, %s); nothing was provisioned. Check that sailwright runs from the project directory and that the inventory contains the target host",
		errAnsibleNoHostsMatched,
		inventoryPart,
		hostPatternPart,
	)
}
