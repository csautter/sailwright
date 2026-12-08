package build

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// Packer enforces a provisioner's timeout itself. Without a VM, run the real
// final trim command through a shell-local provisioner with a one second
// timeout against a fake fstrim that outlasts it: the build must fail, say the
// provisioner was cancelled after a timeout, and stop the fake before it
// finishes. The same command with a fast fstrim and a generous timeout must
// succeed, so the failure comes from the timeout and not from the shims.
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

			for _, tc := range []struct {
				name, timeout, work string
				wantErr             bool
			}{
				// The fake trim would run for a minute; only the timeout can end it sooner.
				{"expired timeout", "1s", "sleep 60", true},
				{"finishes in time", "60s", "echo trimmed", false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					dir := t.TempDir()
					started, done := filepath.Join(dir, "fstrim-started"), filepath.Join(dir, "fstrim-done")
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
					writeQemuTestFile(t, dir, "bin/fstrim", fmt.Sprintf("#!/bin/sh\n: > %q\n%s\n: > %q\n", started, tc.work, done), 0o700)
					// A hang guard only, far above any expected run time.
					ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
					defer cancel()
					// #nosec G204 -- fixed packer subcommand with test-controlled arguments.
					cmd := exec.CommandContext(ctx, packer, "build", "-color=false", "trim.pkr.hcl")
					cmd.Dir = dir
					cmd.Env = append(packerConsoleEnv(t, nil), "PATH="+filepath.Join(dir, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
					// Write to a file: the cancelled fake fstrim may linger and
					// would hold a pipe open until it exits.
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
							t.Errorf("the fake fstrim finished before the timeout cancelled it: %v", doneErr)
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
