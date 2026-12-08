package build

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// Packer enforces a provisioner's timeout itself. Without a VM, run the real
// final trim command through a shell-local provisioner with a one second
// timeout against a fake fstrim that outlasts it: the build must fail, and say
// the provisioner was cancelled after a timeout. The same configuration with a
// fast fstrim must succeed, so the failure comes from the timeout alone.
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
			config := fmt.Sprintf(`source "null" "trim" {
  communicator = "none"
}

build {
  sources = ["source.null.trim"]

  provisioner "shell-local" {
    timeout = "1s"
    inline  = %s
  }
}
`, inline)

			for _, tc := range []struct {
				name, fstrim string
				wantErr      bool
			}{
				{"expired timeout", "exec sleep 5", true},
				{"finishes in time", "echo trimmed", false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					dir := t.TempDir()
					writeQemuTestFile(t, dir, "trim.pkr.hcl", config, 0o600)
					writeQemuTestFile(t, dir, "bin/sudo", "#!/bin/sh\nshift\nexec \"$@\"\n", 0o700)
					writeQemuTestFile(t, dir, "bin/fstrim", "#!/bin/sh\n"+tc.fstrim+"\n", 0o700)
					// #nosec G204 -- fixed packer subcommand with test-controlled arguments.
					cmd := exec.Command(packer, "build", "-color=false", "trim.pkr.hcl")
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
					started := time.Now()
					err = cmd.Run()
					elapsed := time.Since(started)
					output, _ := os.ReadFile(logFile.Name())
					if tc.wantErr {
						if err == nil {
							t.Fatalf("build succeeded although fstrim outlasted the timeout:\n%s", output)
						}
						assertContainsAll(t, "packer output", string(output), "Cancelling provisioner after a timeout", "errored after")
						// The fake fstrim sleeps 5 seconds; the 1 second timeout must end the step first.
						if elapsed > 4*time.Second {
							t.Errorf("the step ran for %s instead of failing at its 1 second timeout", elapsed)
						}
						return
					}
					if err != nil {
						t.Fatalf("build failed although fstrim finished in time: %v\n%s", err, output)
					}
					assertContainsAll(t, "packer output", string(output), "trimmed")
				})
			}
		})
	}
}
