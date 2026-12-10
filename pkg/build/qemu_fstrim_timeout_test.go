package build

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// killFakeProcesses kills the processes whose PIDs the fake fstrim recorded
// in pidFile and reports any that are still running afterwards. Packer only
// kills the shell it started, so the fake and its sleep outlive the build.
func killFakeProcesses(t *testing.T, pidFile string) {
	t.Helper()

	data, err := os.ReadFile(pidFile)
	if os.IsNotExist(err) {
		return
	}
	if err != nil {
		t.Errorf("read the fake fstrim PIDs: %v", err)
		return
	}
	var pids []int
	for _, field := range strings.Fields(string(data)) {
		pid, err := strconv.Atoi(field)
		if err != nil || pid <= 1 {
			t.Errorf("unexpected fake fstrim PID %q", field)
			continue
		}
		pids = append(pids, pid)
		// The fake runs far longer than the test, so the PID is still its own.
		if process, err := os.FindProcess(pid); err == nil {
			_ = process.Kill()
		}
	}
	// A killed orphan may stay a zombie until its new parent reaps it; it no
	// longer runs, so count it as gone.
	running := func() []int {
		var left []int
		for _, pid := range pids {
			// #nosec G204 -- fixed ps arguments with a numeric PID.
			out, _ := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
			if state := strings.TrimSpace(string(out)); state != "" && !strings.HasPrefix(state, "Z") {
				left = append(left, pid)
			}
		}
		return left
	}
	deadline := time.Now().Add(10 * time.Second)
	for left := running(); len(left) > 0; left = running() {
		if time.Now().After(deadline) {
			t.Errorf("fake fstrim processes still running after the test: %v", left)
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Packer enforces a provisioner's timeout itself. Without a VM, run the real
// final trim command through a shell-local provisioner with a short timeout
// against a fake fstrim that outlasts it: the build must fail while the trim
// is unfinished and say the provisioner was cancelled after a timeout. The
// same command with a fast fstrim and a generous timeout must succeed, so the
// failure comes from the timeout and not from the shims. The fake and its
// sleep are killed after each run, and none may remain.
func TestUbuntuQemuFstrimProvisionerTimeoutFailsTheBuild(t *testing.T) {
	t.Parallel()

	packer := requirePacker(t)
	for _, source := range []struct{ name, path string }{
		{"installer", ubuntuQemuTemplatePath},
		{"cloudimg", ubuntuCloudImageTemplatePath},
	} {
		t.Run(source.name, func(t *testing.T) {
			t.Parallel()
			template, provisioners := ubuntuQemuProvisioners(t, source.path)
			inline := qemuProvisionerExpression(t, template, provisioners[len(provisioners)-1], "inline")
			if inline != `["sudo -A fstrim -av"]` {
				t.Fatalf("unexpected final trim command %s", inline)
			}

			// The fake trim would run for ten minutes and records its PID and
			// its sleep's for teardown. The timeout leaves the fake time to
			// start on a loaded runner.
			const slowTrim = "echo $$ >> \"$TEST_FSTRIM_PIDS\"\nsleep 600 &\necho $! >> \"$TEST_FSTRIM_PIDS\"\nwait $!"
			for _, tc := range []struct {
				name, timeout, work string
				// subdir, when set, is created in the temp dir and holds the
				// build, so its name appears in every marker path.
				subdir  string
				wantErr bool
			}{
				{"expired timeout", "5s", slowTrim, "", true},
				{"finishes in time", "60s", "echo trimmed", "", false},
				// The marker paths reach the fake only through the environment,
				// so a shell-special name cannot change them.
				{"expired timeout with $ in the path", "5s", slowTrim, "trim $HOME `x` $(y)", true},
				{"finishes in time with $ in the path", "60s", "echo trimmed", "trim $HOME `x` $(y)", false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					dir := t.TempDir()
					if tc.subdir != "" {
						dir = filepath.Join(dir, tc.subdir)
						if err := os.Mkdir(dir, 0o700); err != nil {
							t.Fatal(err)
						}
					}
					started, done := filepath.Join(dir, "fstrim-started"), filepath.Join(dir, "fstrim-done")
					pidFile := filepath.Join(dir, "fstrim-pids")
					t.Cleanup(func() { killFakeProcesses(t, pidFile) })
					config := fmt.Sprintf(`source "null" "trim" {
  communicator = "none"
}

build {
  sources = ["source.null.trim"]

  provisioner "shell-local" {
    timeout = %q
    inline  = %s
  }
}
`, tc.timeout, inline)
					writeQemuTestFile(t, dir, "trim.pkr.hcl", config, 0o600)
					writeQemuTestFile(t, dir, "bin/sudo", "#!/bin/sh\nshift\nexec \"$@\"\n", 0o700)
					writeQemuTestFile(t, dir, "bin/fstrim", "#!/bin/sh\n: > \"$TEST_FSTRIM_STARTED\"\n"+tc.work+"\n: > \"$TEST_FSTRIM_DONE\"\n", 0o700)
					// A hang guard only, far above any expected run time.
					ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
					defer cancel()
					// #nosec G204 -- fixed packer subcommand with test-controlled arguments.
					cmd := exec.CommandContext(ctx, packer, "build", "-color=false", "trim.pkr.hcl")
					cmd.Dir = dir
					cmd.Env = append(packerConsoleEnv(t, nil), "PATH="+filepath.Join(dir, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"),
						"TEST_FSTRIM_PIDS="+pidFile, "TEST_FSTRIM_STARTED="+started, "TEST_FSTRIM_DONE="+done)
					// Write to a file: the cancelled fake fstrim lingers until the
					// cleanup kills it and would hold a pipe open.
					logFile, err := os.Create(filepath.Join(dir, "packer.log"))
					if err != nil {
						t.Fatal(err)
					}
					defer logFile.Close()
					cmd.Stdout, cmd.Stderr = logFile, logFile
					err = cmd.Run()
					output, _ := os.ReadFile(logFile.Name())
					if ctx.Err() != nil {
						t.Fatalf("packer build did not finish within the hang guard:\n%s", output)
					}
					if _, statErr := os.Stat(started); statErr != nil {
						t.Fatalf("the fake fstrim never started: %v\n%s", statErr, output)
					}
					_, doneErr := os.Stat(done)
					if tc.wantErr {
						if err == nil {
							t.Fatalf("build succeeded although fstrim outlasted the timeout:\n%s", output)
						}
						assertContainsAll(t, "packer output", string(output), "Cancelling provisioner after a timeout", "errored after")
						if !os.IsNotExist(doneErr) {
							t.Errorf("the build failed only after the fake fstrim finished: %v", doneErr)
						}
						// The cleanup can only prove teardown for PIDs it knows.
						if pids, _ := os.ReadFile(pidFile); len(strings.Fields(string(pids))) != 2 {
							t.Errorf("the fake fstrim recorded PIDs %q, want its own and its sleep's", pids)
						}
						return
					}
					if err != nil {
						t.Fatalf("build failed although fstrim finished in time: %v\n%s", err, output)
					}
					if doneErr != nil {
						t.Errorf("the fake fstrim did not finish: %v", doneErr)
					}
					assertContainsAll(t, "packer output", string(output), "trimmed")
				})
			}
		})
	}
}
