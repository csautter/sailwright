package deploy

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	build "github.com/csautter/dev-alchemy/pkg/build"
)

func hasHypervVagrantInstanceState(vm build.VirtualMachineConfig) bool {
	_, err := os.Stat(hypervVagrantInstanceIDPath(vm))
	return err == nil
}

// hypervVagrantInstanceIDPath is the file in which Vagrant's Hyper-V provider
// records the id of the VM it manages for the instance.
func hypervVagrantInstanceIDPath(vm build.VirtualMachineConfig) string {
	return filepath.Join(hypervVagrantDotfilePath(build.InstanceName(vm)), "machines", "default", "hyperv", "id")
}

// hypervEffectiveDotfilePath resolves a Vagrant dotfile directory the way
// Vagrant does: an absolute path stays as is, a relative one is taken
// relative to the Vagrantfile root (the directory vagrant runs in).
func hypervEffectiveDotfilePath(vagrantfileRoot string, dotfile string) (string, error) {
	if !filepath.IsAbs(dotfile) {
		dotfile = filepath.Join(vagrantfileRoot, dotfile)
	}
	abs, err := filepath.Abs(dotfile)
	if err != nil {
		return "", fmt.Errorf("resolve Vagrant state dir %s: %w", dotfile, err)
	}
	return abs, nil
}

// hypervDotfileInstanceIDPath is the Hyper-V machine id file inside a Vagrant
// dotfile directory.
func hypervDotfileInstanceIDPath(dotfile string) string {
	return filepath.Join(dotfile, "machines", "default", "hyperv", "id")
}

// hypervEnvWithEntry returns a copy of env with key set to value.
func hypervEnvWithEntry(env []string, key string, value string) []string {
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if !strings.HasPrefix(entry, key+"=") {
			out = append(out, entry)
		}
	}
	return append(out, key+"="+value)
}

// hypervDestroyInstanceStateExists reports whether the Vagrant machine id file
// exists. Unlike hasHypervVagrantInstanceState it fails when the file cannot
// be inspected, so that failure is not mistaken for missing state.
func hypervDestroyInstanceStateExists(idPath string) (bool, error) {
	_, err := hypervDestroyStateStat(idPath)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	default:
		return false, fmt.Errorf("could not inspect the local Vagrant state %s (%w); sailwright did not run vagrant destroy and did not remove the VM or its box", idPath, err)
	}
}

// Named VMs discovered from another app-data directory must not be recreated by
// vagrant up, or silently skipped by vagrant destroy. Address them by provider name.
func runNamedHypervAction(vm build.VirtualMachineConfig, action string) error {
	if vm.Name == "" {
		return fmt.Errorf("direct Hyper-V actions require a named instance")
	}
	if err := build.ValidateInstance(vm); err != nil {
		return err
	}
	script, err := namedHypervActionScript(vm, action)
	if err != nil {
		return err
	}
	_, err = runHypervCommandWithCombinedOutput(build.GetDirectoriesInstance().ProjectDir, 2*time.Minute, "powershell", []string{"-NoProfile", "-NonInteractive", "-Command", script})
	if err != nil {
		return fmt.Errorf("Hyper-V %s %s: %w", action, build.InstanceName(vm), err)
	}
	return nil
}

func namedHypervActionScript(vm build.VirtualMachineConfig, action string) (string, error) {
	prefix := "$ErrorActionPreference='Stop'; $vm = Get-VM -Name " + powershellSingleQuote(build.InstanceName(vm)) + " -ErrorAction SilentlyContinue; "
	switch action {
	case "start":
		return prefix + "if ($null -eq $vm) { throw 'VM is missing' }; Start-VM -VM $vm", nil
	case "stop":
		return prefix + "if ($null -ne $vm -and $vm.State -ne 'Off') { Stop-VM -VM $vm -TurnOff -Force }", nil
	case "destroy":
		return prefix + `if ($null -ne $vm) {
 $disks = @(Get-VMHardDiskDrive -VM $vm | Select-Object -ExpandProperty Path)
 if ($vm.State -ne 'Off') { Stop-VM -VM $vm -TurnOff -Force }
 Remove-VM -VM $vm -Force
 foreach ($disk in $disks) {
  $users = @(Get-VM | Get-VMHardDiskDrive | Where-Object { $_.Path -eq $disk })
  if ($users.Count -eq 0 -and (Test-Path -LiteralPath $disk)) { Remove-Item -LiteralPath $disk -Force }
 }
}`, nil
	default:
		return "", fmt.Errorf("unsupported Hyper-V action %q", action)
	}
}
