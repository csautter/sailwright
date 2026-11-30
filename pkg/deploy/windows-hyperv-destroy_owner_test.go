package deploy

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	alchemy_build "github.com/csautter/dev-alchemy/pkg/build"
)

func writeHypervTestMachineState(t *testing.T, vagrantRoot string, vmName string) {
	t.Helper()
	dir := filepath.Join(vagrantRoot, vmName, "machines", "default", "hyperv")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "id"), []byte("00000000-0000-0000-0000-000000000000"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func hypervDestroyTestConfig(guestOS string, ubuntuType string) alchemy_build.VirtualMachineConfig {
	return alchemy_build.VirtualMachineConfig{
		OS:                   guestOS,
		UbuntuType:           ubuntuType,
		Arch:                 "amd64",
		HostOs:               alchemy_build.HostOsWindows,
		VirtualizationEngine: alchemy_build.VirtualizationEngineHyperv,
	}
}

// failOnHypervDestroySideEffects makes any vagrant command or box inspection fail the test.
func failOnHypervDestroySideEffects(t *testing.T) {
	t.Helper()
	runHypervVagrantCommandWithEnv = func(_ string, _ time.Duration, executable string, args []string, _ []string, _ string) error {
		t.Fatalf("did not expect %s %v", executable, args)
		return nil
	}
	hypervVagrantBoxInstalledChecker = func(string, string) (bool, error) {
		t.Fatal("did not expect the Vagrant box to be inspected or removed")
		return false, nil
	}
}

func TestRunHypervVagrantDestroyOnWindows_RefusesDefaultVMOwnedByAnotherAppDataDir(t *testing.T) {
	restore := stubHypervStopDependencies(t)
	defer restore()
	_ = setHypervTestVagrantRoot(t)
	failOnHypervDestroySideEffects(t)
	hypervVagrantMachineExistsChecker = func(string, []string) (bool, error) { return true, nil }

	gatewayAppData := `C:\Users\dev\AppData\Local\sailwright-gateway\app`
	hypervVMFilePathsLookup = func(_ string, vmName string) ([]string, error) {
		if vmName != "win11-packer" {
			t.Fatalf("expected owner lookup for win11-packer, got %q", vmName)
		}
		return []string{
			gatewayAppData + `\.vagrant\win11-packer\machines\default\hyperv`,
			gatewayAppData + `\.vagrant\win11-packer\machines\default\hyperv\Virtual Hard Disks\win11.vhdx`,
		}, nil
	}

	err := RunHypervVagrantDestroyOnWindows(hypervDestroyTestConfig("windows11", ""))
	if err == nil {
		t.Fatal("expected destroy to fail for a VM owned by another app data dir")
	}
	msg := err.Error()
	for _, want := range []string{
		`"win11-packer"`,
		alchemy_build.GetDirectoriesInstance().AppDataDir,
		hypervVagrantDotfilePath("win11-packer"),
		"belongs to app data dir " + gatewayAppData,
		"DEV_ALCHEMY_APP_DATA_DIR=" + gatewayAppData,
		"sailwright destroy windows11 --arch amd64",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("expected error to contain %q, got %q", want, msg)
		}
	}
}

func TestRunHypervVagrantDestroyOnWindows_ForeignUbuntuServerVMFallsBackToGenericHint(t *testing.T) {
	restore := stubHypervStopDependencies(t)
	defer restore()
	_ = setHypervTestVagrantRoot(t)
	failOnHypervDestroySideEffects(t)
	hypervVagrantMachineExistsChecker = func(_ string, env []string) (bool, error) {
		assertEnvContainsEntry(t, env, "VAGRANT_VM_NAME=linux-ubuntu-server-packer")
		return true, nil
	}
	hypervVMFilePathsLookup = func(string, string) ([]string, error) {
		return nil, errors.New("Get-VM: access denied")
	}

	err := RunHypervVagrantDestroyOnWindows(hypervDestroyTestConfig("ubuntu", "server"))
	if err == nil {
		t.Fatal("expected destroy to fail when the owner lookup fails")
	}
	msg := err.Error()
	for _, want := range []string{
		`"linux-ubuntu-server-packer"`,
		"no Vagrant machine",
		"sailwright-gateway",
		"Get-VMHardDiskDrive -VMName 'linux-ubuntu-server-packer'",
		"DEV_ALCHEMY_APP_DATA_DIR=<app data dir>",
		"sailwright destroy ubuntu --type server --arch amd64",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("expected error to contain %q, got %q", want, msg)
		}
	}
}

func TestRunHypervVagrantDestroyOnWindows_FailsWhenVMSurvivesVagrantDestroy(t *testing.T) {
	restore := stubHypervStopDependencies(t)
	defer restore()
	vagrantRoot := setHypervTestVagrantRoot(t)
	writeHypervTestMachineState(t, vagrantRoot, "linux-ubuntu-server-packer")
	failOnHypervDestroySideEffects(t)

	destroyCalls := 0
	runHypervVagrantCommandWithEnv = func(_ string, _ time.Duration, _ string, args []string, _ []string, _ string) error {
		if len(args) != 2 || args[0] != "destroy" || args[1] != "-f" {
			t.Fatalf("unexpected vagrant args: %v", args)
		}
		destroyCalls++
		return nil
	}
	hypervVagrantMachineExistsChecker = func(string, []string) (bool, error) { return true, nil }
	hypervVMFilePathsLookup = func(string, string) ([]string, error) {
		return []string{`D:\other\.vagrant\linux-ubuntu-server-packer\machines\default\hyperv\Virtual Hard Disks\disk.vhdx`}, nil
	}

	err := RunHypervVagrantDestroyOnWindows(hypervDestroyTestConfig("ubuntu", "server"))
	if err == nil {
		t.Fatal("expected destroy to fail when the VM is still in Hyper-V")
	}
	if destroyCalls != 1 {
		t.Fatalf("expected one vagrant destroy call, got %d", destroyCalls)
	}
	msg := err.Error()
	for _, want := range []string{"still exists in Hyper-V after vagrant destroy", `DEV_ALCHEMY_APP_DATA_DIR=D:\other`} {
		if !strings.Contains(msg, want) {
			t.Errorf("expected error to contain %q, got %q", want, msg)
		}
	}
}

func TestRunHypervVagrantDestroyOnWindows_FailsWhenPostDestroyCheckFails(t *testing.T) {
	restore := stubHypervStopDependencies(t)
	defer restore()
	vagrantRoot := setHypervTestVagrantRoot(t)
	writeHypervTestMachineState(t, vagrantRoot, "win11-packer")
	failOnHypervDestroySideEffects(t)
	runHypervVagrantCommandWithEnv = func(string, time.Duration, string, []string, []string, string) error { return nil }
	checks := 0
	hypervVagrantMachineExistsChecker = func(string, []string) (bool, error) {
		checks++
		if checks == 1 {
			return true, nil
		}
		return false, errors.New("powershell unavailable")
	}

	err := RunHypervVagrantDestroyOnWindows(hypervDestroyTestConfig("windows11", ""))
	if err == nil || !strings.Contains(err.Error(), "powershell unavailable") {
		t.Fatalf("expected the failed post-destroy check to be reported, got %v", err)
	}
}

func TestRunHypervVagrantDestroyOnWindows_DestroysLocalVMAndRemovesBox(t *testing.T) {
	restore := stubHypervStopDependencies(t)
	defer restore()
	vagrantRoot := setHypervTestVagrantRoot(t)
	writeHypervTestMachineState(t, vagrantRoot, "win11-packer")
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	hypervVMFilePathsLookup = func(string, string) ([]string, error) {
		t.Fatal("did not expect an owner lookup for a locally managed VM")
		return nil, nil
	}

	destroyCalls := 0
	runHypervVagrantCommandWithEnv = func(_ string, _ time.Duration, _ string, args []string, env []string, _ string) error {
		if len(args) != 2 || args[0] != "destroy" || args[1] != "-f" {
			t.Fatalf("unexpected vagrant args: %v", args)
		}
		assertEnvContainsEntry(t, env, "VAGRANT_DOTFILE_PATH="+filepath.Join(vagrantRoot, "win11-packer"))
		destroyCalls++
		return nil
	}
	checks := 0
	hypervVagrantMachineExistsChecker = func(string, []string) (bool, error) {
		checks++
		return checks == 1, nil
	}
	boxChecked := false
	hypervVagrantBoxInstalledChecker = func(_ string, boxName string) (bool, error) {
		if boxName != "win11-packer" {
			t.Fatalf("expected win11-packer box, got %q", boxName)
		}
		boxChecked = true
		return false, nil
	}

	if err := RunHypervVagrantDestroyOnWindows(hypervDestroyTestConfig("windows11", "")); err != nil {
		t.Fatalf("expected destroy to succeed, got %v", err)
	}
	if destroyCalls != 1 || checks != 2 || !boxChecked {
		t.Fatalf("expected destroy, post-destroy check and box step; got destroy=%d checks=%d box=%v", destroyCalls, checks, boxChecked)
	}
}

func TestRunHypervVagrantDestroyOnWindows_AbsentVMOnlyRemovesBox(t *testing.T) {
	restore := stubHypervStopDependencies(t)
	defer restore()
	_ = setHypervTestVagrantRoot(t)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	failOnHypervDestroySideEffects(t)
	hypervVMFilePathsLookup = func(string, string) ([]string, error) {
		t.Fatal("did not expect an owner lookup for an absent VM")
		return nil, nil
	}
	checks := 0
	hypervVagrantMachineExistsChecker = func(string, []string) (bool, error) { checks++; return false, nil }
	boxChecked := false
	hypervVagrantBoxInstalledChecker = func(string, string) (bool, error) { boxChecked = true; return false, nil }

	if err := RunHypervVagrantDestroyOnWindows(hypervDestroyTestConfig("ubuntu", "server")); err != nil {
		t.Fatalf("expected destroy to succeed, got %v", err)
	}
	if checks != 1 || !boxChecked {
		t.Fatalf("expected one existence check and the box step, got checks=%d box=%v", checks, boxChecked)
	}
}

func TestHypervVMOwnerFromPaths(t *testing.T) {
	tests := []struct {
		name        string
		paths       []string
		wantDotfile string
		wantAppData string
	}{
		{
			name:        "gateway app data dir",
			paths:       []string{`C:\VMs\unrelated.vhdx`, `C:\Users\dev\AppData\Local\sailwright-gateway\app\.vagrant\win11-packer\machines\default\hyperv\Virtual Hard Disks\a.vhdx`},
			wantDotfile: `C:\Users\dev\AppData\Local\sailwright-gateway\app\.vagrant\win11-packer`,
			wantAppData: `C:\Users\dev\AppData\Local\sailwright-gateway\app`,
		},
		{
			name:        "case-insensitive configuration location",
			paths:       []string{`c:\data\.Vagrant\WIN11-PACKER\Machines\default\HyperV`},
			wantDotfile: `c:\data\.Vagrant\WIN11-PACKER`,
			wantAppData: `c:\data`,
		},
		{
			name:        "overridden Vagrant directory",
			paths:       []string{`E:\vagrant-state\win11-packer\machines\default\hyperv\disk.vhdx`},
			wantDotfile: `E:\vagrant-state\win11-packer`,
		},
		{
			name:  "other VM name",
			paths: []string{`C:\app\.vagrant\linux-ubuntu-server-packer\machines\default\hyperv\disk.vhdx`},
		},
		{
			name:  "no Vagrant layout",
			paths: []string{`C:\ProgramData\Microsoft\Windows\Hyper-V`, `C:\VMs\win11-packer.vhdx`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dotfile, appData := hypervVMOwnerFromPaths(tt.paths, "win11-packer")
			if dotfile != tt.wantDotfile || appData != tt.wantAppData {
				t.Fatalf("got (%q, %q), want (%q, %q)", dotfile, appData, tt.wantDotfile, tt.wantAppData)
			}
		})
	}
}

func TestHypervVMFilePathsParsesPowerShellOutput(t *testing.T) {
	restore := stubHypervStopDependencies(t)
	defer restore()
	runHypervCommandWithCombinedOutput = func(_ string, _ time.Duration, executable string, args []string) (string, error) {
		if executable != "powershell" || len(args) != 4 || !strings.Contains(args[3], "Get-VM -Name 'win11-packer'") {
			t.Fatalf("unexpected command %q %v", executable, args)
		}
		return "C:\\a\\.vagrant\\win11-packer\\machines\\default\\hyperv\r\n\r\nC:\\a\\disk.vhdx\r\n", nil
	}
	paths, err := hypervVMFilePaths("dir", "win11-packer")
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 2 || paths[0] != `C:\a\.vagrant\win11-packer\machines\default\hyperv` || paths[1] != `C:\a\disk.vhdx` {
		t.Fatalf("unexpected paths %q", paths)
	}
}
