package deploy

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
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

// hypervDotfileInstanceIDPath is the Hyper-V machine id file inside a Vagrant
// dotfile directory.
func hypervDotfileInstanceIDPath(dotfile string) string {
	return filepath.Join(dotfile, "machines", "default", "hyperv", "id")
}

// hypervDestroyDotfileAbsolute reports whether destroy can use dotfile as is.
// Vagrant resolves relative and rooted paths on its own; destroy does not
// guess that resolution and requires a fully absolute path instead.
func hypervDestroyDotfileAbsolute(goos string, dotfile string) bool {
	if goos == "windows" {
		return windowsPathFullyAbsolute(dotfile)
	}
	return filepath.IsAbs(dotfile)
}

// windowsPathFullyAbsolute accepts X:\ or X:/ drive paths and \\server\share
// UNC paths. It rejects relative, root-relative (\VMs) and drive-relative
// (C:VMs) paths.
func windowsPathFullyAbsolute(path string) bool {
	isSep := func(c byte) bool { return c == '\\' || c == '/' }
	if len(path) >= 3 && path[1] == ':' && isSep(path[2]) {
		c := path[0]
		return ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z')
	}
	if len(path) < 2 || !isSep(path[0]) || !isSep(path[1]) {
		return false
	}
	parts := strings.FieldsFunc(path[2:], func(r rune) bool { return r == '\\' || r == '/' })
	return len(parts) >= 2 && !isSep(path[2])
}

// nonAbsoluteHypervDotfileError refuses a destroy whose Vagrant state dir is
// not absolute, before anything inspects or changes a VM or box.
func nonAbsoluteHypervDotfileError(vmName string, dotfile string) error {
	return fmt.Errorf(
		"the Vagrant state dir %s for Hyper-V VM %q is not an absolute path; sailwright did not inspect or destroy any VM and did not remove its box. "+
			"Set %s to an absolute path, for example `%s`, and use the same value for create and destroy",
		dotfile, vmName, hypervVagrantDirEnvVar, vagrantDirEnvAssignment(`<absolute path>`),
	)
}

// CheckHypervDestroyStateDir refuses a non-absolute Vagrant state dir when any
// of vms is a Hyper-V Vagrant target. It resolves the configured dir from the
// environment without creating any directory, so the destroy command can call
// it before managed directories are initialized or VMs are discovered.
func CheckHypervDestroyStateDir(vms []build.VirtualMachineConfig) error {
	for _, vm := range vms {
		if !isHypervVagrantTarget(vm) {
			continue
		}
		root, ok := configuredHypervVagrantDir()
		if !ok {
			// Leave unresolvable defaults to the managed directory setup.
			return nil
		}
		vmName := build.InstanceName(vm)
		dotfile := filepath.Join(root, vmName)
		if !hypervDestroyDotfileAbsolute(runtime.GOOS, dotfile) {
			return nonAbsoluteHypervDotfileError(vmName, dotfile)
		}
		// All instances share one state root.
		return nil
	}
	return nil
}

// configuredHypervVagrantDir mirrors the managed Vagrant dir policy:
// DEV_ALCHEMY_VAGRANT_DIR, else <app data dir>/.vagrant.
func configuredHypervVagrantDir() (string, bool) {
	if override := os.Getenv(hypervVagrantDirEnvVar); override != "" {
		return filepath.Clean(override), true
	}
	appData, err := build.DefaultAppDataDirForOS(runtime.GOOS, os.Getenv, os.UserHomeDir, os.UserConfigDir)
	if err != nil {
		return "", false
	}
	return filepath.Join(appData, ".vagrant"), true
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
