package build

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// Masking running apt timers fails them, so both templates stop the timers
// first, then mask, then wait for already running apt-daily jobs.
func TestUbuntuQemuStopsAptTimersBeforeMasking(t *testing.T) {
	t.Parallel()

	const units = "apt-daily.timer apt-daily-upgrade.timer apt-daily.service apt-daily-upgrade.service unattended-upgrades.service"
	installer := evalUbuntuQemuJSON(t, "linux-amd64-tcg-server", map[string]string{"perf_mask_apt_timers": "true"}, nil,
		`{cloudinit = local.cloudinit_commands}`)
	var installerCommands []string
	for _, command := range installer["cloudinit"].([]any) {
		installerCommands = append(installerCommands, command.(string))
	}
	cloudimg := renderCloudImageTemplate(t, cloudImageTemplateVars("linux", "amd64", "amd64", map[string]string{"perf_mask_apt_timers": "true"}))
	for name, commands := range map[string][]string{"installer": installerCommands, "cloudimg": cloudimg.Cloudinit} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			stop := slices.Index(commands, "sudo -A systemctl stop apt-daily.timer apt-daily-upgrade.timer")
			mask := slices.Index(commands, "sudo -A systemctl mask --runtime "+units)
			wait := slices.IndexFunc(commands, func(command string) bool {
				return strings.Contains(command, "while systemctl is-active --quiet apt-daily.service apt-daily-upgrade.service")
			})
			if stop < 0 || mask != stop+1 || wait != mask+1 {
				t.Errorf("expected stop, then mask, then wait (stop %d, mask %d, wait %d): %q", stop, mask, wait, commands)
			}
		})
	}
}

// aptWaitShims installs systemctl, date and sleep stand-ins driven by a fake
// clock. The apt-daily units report active until the clock reaches busyUntil.
func aptWaitShims(t *testing.T, start, busyUntil int) (dir string, env []string) {
	t.Helper()

	dir = t.TempDir()
	clock := filepath.Join(dir, "clock")
	writeQemuTestFile(t, dir, "clock", fmt.Sprintf("%d\n", start), 0o600)
	const shared = `clock=$(cat "$TEST_CLOCK")
if [ "$clock" -lt "$TEST_BUSY_UNTIL" ]; then busy=1; else busy=; fi
`
	writeQemuTestFile(t, dir, "bin/systemctl", "#!/bin/sh\n"+shared+`case "$1" in
    is-active)
        shift
        if [ "$1" = --quiet ]; then [ -n "$busy" ]; exit; fi
        if [ -n "$busy" ]; then echo active; exit 0; fi
        echo inactive; exit 3 ;;
    show)
        if [ -n "$busy" ]; then printf 'active\n\nactive\n'; else printf 'inactive\n\ninactive\n'; fi ;;
    *) exit 99 ;;
esac
`, 0o700)
	writeQemuTestFile(t, dir, "bin/date", "#!/bin/sh\n[ \"$1\" = +%s ] && cat \"$TEST_CLOCK\"\n", 0o700)
	writeQemuTestFile(t, dir, "bin/sleep", "#!/bin/sh\necho $(($(cat \"$TEST_CLOCK\") + $1)) > \"$TEST_CLOCK\"\n", 0o700)
	return dir, []string{
		"PATH=" + filepath.Join(dir, "bin") + string(os.PathListSeparator) + os.Getenv("PATH"),
		"TEST_CLOCK=" + clock,
		fmt.Sprintf("TEST_BUSY_UNTIL=%d", busyUntil),
	}
}

// The apt-daily wait loops log the unit states when waiting starts and then at
// most every 30 seconds, instead of staying silent or printing per iteration.
func TestUbuntuQemuAptWaitLoopsLogAtBoundedRate(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the wait loops run in a Unix shell")
	}

	maskVars := map[string]string{"perf_mask_apt_timers": "true"}
	installer := evalUbuntuQemuJSON(t, "linux-amd64-tcg-server", maskVars, nil, `{cloudinit = local.cloudinit_commands}`)
	var installerCommands []string
	for _, command := range installer["cloudinit"].([]any) {
		installerCommands = append(installerCommands, command.(string))
	}
	cloudimg := renderCloudImageTemplate(t, cloudImageTemplateVars("linux", "amd64", "amd64", maskVars))
	loop := func(commands []string, marker string) string {
		for _, command := range commands {
			if strings.Contains(command, marker) {
				return command
			}
		}
		t.Fatalf("no command contains %q: %q", marker, commands)
		return ""
	}
	for _, tc := range []struct{ name, script string }{
		{"installer mask wait", loop(installerCommands, "while systemctl is-active --quiet")},
		{"cloudimg mask wait", loop(cloudimg.Cloudinit, "while systemctl is-active --quiet")},
		{"cloudimg batch wait", loop(cloudimg.AptBase, "systemctl show --property=ActiveState")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// Busy for 100 fake seconds, polled every 2 seconds: 50 iterations.
			dir, env := aptWaitShims(t, 1000, 1100)
			cmd := exec.Command("sh", "-e")
			cmd.Dir = dir
			cmd.Stdin = strings.NewReader(tc.script + "\n")
			cmd.Env = append(env, "HOME="+dir)
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("wait loop failed: %v\n%s", err, output)
			}
			lines := strings.Split(strings.TrimSpace(string(output)), "\n")
			// Logged at fake seconds 0, 30, 60 and 90 of the wait.
			if len(lines) != 4 {
				t.Fatalf("expected 4 log lines for a 100 second wait, got %d:\n%s", len(lines), output)
			}
			for _, line := range lines {
				if line != "Waiting for apt-daily jobs to finish: apt-daily.service=active apt-daily-upgrade.service=active" {
					t.Errorf("unexpected log line %q", line)
				}
			}
			if clock, _ := os.ReadFile(filepath.Join(dir, "clock")); strings.TrimSpace(string(clock)) != "1100" {
				t.Errorf("loop did not poll until the units went idle, clock = %s", clock)
			}

			// Idle units: no wait and no output.
			dir, env = aptWaitShims(t, 1000, 0)
			cmd = exec.Command("sh", "-e")
			cmd.Dir = dir
			cmd.Stdin = strings.NewReader(tc.script + "\n")
			cmd.Env = append(env, "HOME="+dir)
			if output, err := cmd.CombinedOutput(); err != nil || len(output) != 0 {
				t.Errorf("idle units: %v, output %q, want no output", err, output)
			}
		})
	}
}
