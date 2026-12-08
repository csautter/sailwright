package build

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

const ubuntuQemuDpkgRecovery = "sudo -A env DEBIAN_FRONTEND=noninteractive dpkg --configure -a --force-confdef --force-confold"

// ubuntuQemuAptBaseCommands renders the apt_base commands of both QEMU Ubuntu
// templates, keyed by a short template name.
func ubuntuQemuAptBaseCommands(t *testing.T) map[string][]string {
	t.Helper()

	installer := evalUbuntuQemuJSON(t, "linux-amd64-tcg-server", nil, nil, `{apt_base = local.apt_base_commands}`)
	var installerCommands []string
	for _, command := range installer["apt_base"].([]any) {
		installerCommands = append(installerCommands, command.(string))
	}
	cloudimg := renderCloudImageTemplate(t, cloudImageTemplateVars("linux", "amd64", "amd64", nil))
	return map[string][]string{"installer": installerCommands, "cloudimg": cloudimg.AptBase}
}

// A shell provisioner retry after an interrupted dpkg run must repair dpkg
// before the first apt-get call, which would otherwise fail again.
func TestUbuntuQemuAptBaseRepairsInterruptedDpkgBeforeApt(t *testing.T) {
	t.Parallel()

	for name, commands := range ubuntuQemuAptBaseCommands(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repair := slices.IndexFunc(commands, func(command string) bool { return strings.Contains(command, ubuntuQemuDpkgRecovery) })
			firstApt := slices.IndexFunc(commands, func(command string) bool { return strings.Contains(command, "apt-get") })
			if repair != 1 || firstApt < 0 || repair > firstApt {
				t.Errorf("dpkg --configure -a must follow the phase marker and precede the first apt-get (repair %d, apt-get %d): %q",
					repair, firstApt, commands)
			}
		})
	}
}

// dpkgRecoveryShims installs sudo, dpkg, date and sleep stand-ins driven by a
// fake clock. dpkg reports the frontend lock as held until the clock reaches
// lockedUntil; with fail set it fails with an unrelated error instead.
func dpkgRecoveryShims(t *testing.T, start, lockedUntil int, fail bool) (dir string, env []string) {
	t.Helper()

	dir = t.TempDir()
	writeQemuTestFile(t, dir, "clock", fmt.Sprintf("%d\n", start), 0o600)
	writeQemuTestFile(t, dir, "bin/sudo", "#!/bin/sh\n[ \"$1\" = -A ] || exit 99\nshift\nexec \"$@\"\n", 0o700)
	writeQemuTestFile(t, dir, "bin/dpkg", `#!/bin/sh
printf '%s %s\n' "$DEBIAN_FRONTEND" "$*" >> "$TEST_DPKG_CALLS"
if [ -n "$TEST_DPKG_FAIL" ]; then
    echo "dpkg: error: parsing file '/var/lib/dpkg/status' near line 1: corrupt" >&2
    exit 2
fi
if [ "$(cat "$TEST_CLOCK")" -lt "$TEST_LOCKED_UNTIL" ]; then
    echo "dpkg: error: dpkg frontend lock was locked by another process with pid 4242" >&2
    echo "Note: removing the lock file is always wrong, and can end up damaging the" >&2
    exit 2
fi
echo "configured"
`, 0o700)
	writeQemuTestFile(t, dir, "bin/date", "#!/bin/sh\n[ \"$1\" = +%s ] && cat \"$TEST_CLOCK\"\n", 0o700)
	writeQemuTestFile(t, dir, "bin/sleep", "#!/bin/sh\necho $(($(cat \"$TEST_CLOCK\") + $1)) > \"$TEST_CLOCK\"\n", 0o700)
	failValue := ""
	if fail {
		failValue = "1"
	}
	return dir, []string{
		"PATH=" + filepath.Join(dir, "bin") + string(os.PathListSeparator) + os.Getenv("PATH"),
		"HOME=" + dir,
		"TEST_CLOCK=" + filepath.Join(dir, "clock"),
		"TEST_DPKG_CALLS=" + filepath.Join(dir, "dpkg-calls"),
		"TEST_DPKG_FAIL=" + failValue,
		fmt.Sprintf("TEST_LOCKED_UNTIL=%d", lockedUntil),
	}
}

// The apt timers can hold the dpkg lock when apt_base starts. The dpkg repair
// waits for the lock within the same attempt, logging at a bounded rate, and
// fails at once on any other dpkg error.
func TestUbuntuQemuDpkgRecoveryRetriesOnlyWhileLocked(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the dpkg repair runs in a Unix shell")
	}

	const waiting = "Waiting for another process to release the dpkg lock..."
	const call = "noninteractive --configure -a --force-confdef --force-confold"
	for name, commands := range ubuntuQemuAptBaseCommands(t) {
		index := slices.IndexFunc(commands, func(command string) bool { return strings.Contains(command, ubuntuQemuDpkgRecovery) })
		if index < 0 {
			t.Fatalf("%s: no dpkg repair command in %q", name, commands)
		}
		script := commands[index]
		run := func(t *testing.T, lockedUntil int, fail bool) (stdout, stderr, clock string, calls []string, err error) {
			t.Helper()
			dir, env := dpkgRecoveryShims(t, 1000, lockedUntil, fail)
			// The provisioner runs the commands with sh -e; the marker proves the
			// script continues to the next command after a successful repair.
			cmd := exec.Command("sh", "-e")
			cmd.Dir = dir
			cmd.Stdin = strings.NewReader(script + "\necho next-command\n")
			cmd.Env = env
			var out, errOut strings.Builder
			cmd.Stdout, cmd.Stderr = &out, &errOut
			err = cmd.Run()
			data, _ := os.ReadFile(filepath.Join(dir, "clock"))
			callData, _ := os.ReadFile(filepath.Join(dir, "dpkg-calls"))
			return out.String(), errOut.String(), strings.TrimSpace(string(data)),
				strings.Split(strings.TrimSpace(string(callData)), "\n"), err
		}
		t.Run(name+"/free lock", func(t *testing.T) {
			t.Parallel()
			stdout, stderr, clock, calls, err := run(t, 0, false)
			if err != nil || stdout != "configured\nnext-command\n" || stderr != "" || clock != "1000" || !slices.Equal(calls, []string{call}) {
				t.Errorf("free lock: err %v, stdout %q, stderr %q, clock %s, calls %q", err, stdout, stderr, clock, calls)
			}
		})
		t.Run(name+"/transient contention", func(t *testing.T) {
			t.Parallel()
			// Locked for 100 fake seconds, retried every 2 seconds: 51 calls.
			stdout, stderr, clock, calls, err := run(t, 1100, false)
			want := strings.Repeat(waiting+"\n", 4) + "configured\nnext-command\n"
			if err != nil || stdout != want || stderr != "" || clock != "1100" || len(calls) != 51 {
				t.Errorf("transient contention: err %v, stdout %q, stderr %q, clock %s, %d calls", err, stdout, stderr, clock, len(calls))
			}
		})
		t.Run(name+"/lock never released", func(t *testing.T) {
			t.Parallel()
			stdout, stderr, clock, _, err := run(t, 1<<30, false)
			if err == nil || strings.Contains(stdout, "next-command") || clock != "1600" ||
				!strings.Contains(stderr, "The dpkg lock is still held after 600 seconds.") ||
				strings.Count(stdout, waiting) != 20 {
				t.Errorf("held lock: err %v, stdout %q, stderr %q, clock %s", err, stdout, stderr, clock)
			}
		})
		t.Run(name+"/other dpkg error", func(t *testing.T) {
			t.Parallel()
			stdout, stderr, clock, calls, err := run(t, 0, true)
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != 2 || stdout != "" || clock != "1000" || len(calls) != 1 ||
				!strings.Contains(stderr, "parsing file '/var/lib/dpkg/status'") {
				t.Errorf("other error: err %v, stdout %q, stderr %q, clock %s, calls %q", err, stdout, stderr, clock, calls)
			}
		})
	}
}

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
