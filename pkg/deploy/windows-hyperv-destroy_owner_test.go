package deploy

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	alchemy_build "github.com/csautter/dev-alchemy/pkg/build"
)

// hypervTestVMID is the Hyper-V VM id that writeHypervTestMachineState records.
const hypervTestVMID = "8e2d4a3c-1f0b-4c5d-9a7e-0123456789ab"

func writeHypervTestMachineState(t *testing.T, vagrantRoot string, vmName string) {
	t.Helper()
	writeHypervTestMachineID(t, vagrantRoot, vmName, hypervTestVMID)
}

func writeHypervTestMachineID(t *testing.T, vagrantRoot string, vmName string, id string) {
	t.Helper()
	dir := filepath.Join(vagrantRoot, vmName, "machines", "default", "hyperv")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "id"), []byte(id), 0o600); err != nil {
		t.Fatal(err)
	}
}

// presentHypervTestVM reports one Hyper-V VM with the id that
// writeHypervTestMachineState records.
func presentHypervTestVM(string, []string) ([]string, error) {
	return []string{hypervTestVMID}, nil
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
	hypervDestroyVMIDsProbe = presentHypervTestVM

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
		"`$env:DEV_ALCHEMY_APP_DATA_DIR = '" + gatewayAppData + "'; sailwright destroy windows11 --arch amd64`",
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
	hypervDestroyVMIDsProbe = func(_ string, env []string) ([]string, error) {
		assertEnvContainsEntry(t, env, "VAGRANT_VM_NAME=linux-ubuntu-server-packer")
		return []string{hypervTestVMID}, nil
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
		"`$env:DEV_ALCHEMY_APP_DATA_DIR = '<app data dir>'; sailwright destroy ubuntu --type server --arch amd64`",
		"sailwright destroy ubuntu --type server --arch amd64",
		"could not determine which app data dir owns it",
		"looking up its files failed: Get-VM: access denied",
		"<app data dir>\\.vagrant\\linux-ubuntu-server-packer",
		"<Vagrant state dir>\\linux-ubuntu-server-packer (a custom DEV_ALCHEMY_VAGRANT_DIR root)",
		"`$env:DEV_ALCHEMY_VAGRANT_DIR = '<Vagrant state dir>'; sailwright destroy ubuntu --type server --arch amd64`",
		hypervVagrantDotfilePath("linux-ubuntu-server-packer"),
		"interrupted `vagrant up`",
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
	hypervDestroyVMIDsProbe = presentHypervTestVM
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
	for _, want := range []string{"still exists in Hyper-V after vagrant destroy", `$env:DEV_ALCHEMY_APP_DATA_DIR = 'D:\other'`} {
		if !strings.Contains(msg, want) {
			t.Errorf("expected error to contain %q, got %q", want, msg)
		}
	}
}

func TestRunHypervVagrantDestroyOnWindows_QuotesAppDataDirInHint(t *testing.T) {
	for _, tt := range []struct {
		name       string
		appDataDir string
		want       string
	}{
		{"space", `C:\Users\John Doe\AppData\Local\sailwright-gateway\app`, `$env:DEV_ALCHEMY_APP_DATA_DIR = 'C:\Users\John Doe\AppData\Local\sailwright-gateway\app'`},
		{"single quote", `C:\Users\O'Brien\app`, `$env:DEV_ALCHEMY_APP_DATA_DIR = 'C:\Users\O''Brien\app'`},
		{"typographic apostrophe", "D:\\O\u2019Brien\\app", "$env:DEV_ALCHEMY_APP_DATA_DIR = 'D:\\O\u2019\u2019Brien\\app'"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			restore := stubHypervStopDependencies(t)
			defer restore()
			_ = setHypervTestVagrantRoot(t)
			failOnHypervDestroySideEffects(t)
			hypervDestroyVMIDsProbe = presentHypervTestVM
			hypervVMFilePathsLookup = func(string, string) ([]string, error) {
				return []string{tt.appDataDir + `\.vagrant\win11-packer\machines\default\hyperv`}, nil
			}

			err := RunHypervVagrantDestroyOnWindows(hypervDestroyTestConfig("windows11", ""))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("expected error to contain %q, got %v", tt.want, err)
			}
		})
	}
}

func TestRunHypervVagrantDestroyOnWindows_RefusesVMFilesUnderThisAppDataDirWithoutMachineID(t *testing.T) {
	restore := stubHypervStopDependencies(t)
	defer restore()
	_ = setHypervTestVagrantRoot(t)
	failOnHypervDestroySideEffects(t)
	hypervDestroyVMIDsProbe = presentHypervTestVM
	expectedDotfile := hypervVagrantDotfilePath("win11-packer")
	hypervVMFilePathsLookup = func(string, string) ([]string, error) {
		return []string{filepath.Join(expectedDotfile, "machines", "default", "hyperv", "Virtual Hard Disks", "win11.vhdx")}, nil
	}

	err := RunHypervVagrantDestroyOnWindows(hypervDestroyTestConfig("windows11", ""))
	if err == nil {
		t.Fatal("expected destroy to fail when Vagrant has no machine id for the VM")
	}
	msg := err.Error()
	for _, want := range []string{"no Vagrant machine", "Vagrant has no machine id", "interrupted `vagrant up`", "Remove-VM -Name 'win11-packer'", "sailwright destroy windows11 --arch amd64"} {
		if !strings.Contains(msg, want) {
			t.Errorf("expected error to contain %q, got %q", want, msg)
		}
	}
	assertNoForeignAppDataDirHint(t, msg)
}

func assertNoForeignAppDataDirHint(t *testing.T, msg string) {
	t.Helper()
	for _, unwanted := range []string{"another app data dir", "sailwright-gateway", "DEV_ALCHEMY_APP_DATA_DIR"} {
		if strings.Contains(msg, unwanted) {
			t.Errorf("did not expect error to contain %q, got %q", unwanted, msg)
		}
	}
}

// stubHypervSurvivingVM stubs a default win11-packer instance with local
// Vagrant state whose VM survives vagrant destroy, and returns the number of
// vagrant destroy calls.
func stubHypervSurvivingVM(t *testing.T, lookup func(expectedDotfile string) ([]string, error)) *int {
	t.Helper()
	writeHypervTestMachineState(t, alchemy_build.GetDirectoriesInstance().VagrantDir, "win11-packer")
	failOnHypervDestroySideEffects(t)
	destroyCalls := 0
	runHypervVagrantCommandWithEnv = func(_ string, _ time.Duration, _ string, args []string, _ []string, _ string) error {
		destroyCalls++
		return nil
	}
	hypervDestroyVMIDsProbe = presentHypervTestVM
	hypervVMFilePathsLookup = func(string, string) ([]string, error) {
		return lookup(hypervVagrantDotfilePath("win11-packer"))
	}
	return &destroyCalls
}

func TestRunHypervVagrantDestroyOnWindows_SurvivingVMManagedHereDoesNotBlameAnotherAppDataDir(t *testing.T) {
	restore := stubHypervStopDependencies(t)
	defer restore()
	_ = setHypervTestVagrantRoot(t)
	destroyCalls := stubHypervSurvivingVM(t, func(expectedDotfile string) ([]string, error) {
		return []string{filepath.Join(expectedDotfile, "machines", "default", "hyperv", "disk.vhdx")}, nil
	})

	err := RunHypervVagrantDestroyOnWindows(hypervDestroyTestConfig("windows11", ""))
	if err == nil {
		t.Fatal("expected destroy to fail when the VM survives vagrant destroy")
	}
	if *destroyCalls != 1 {
		t.Fatalf("expected one vagrant destroy call, got %d", *destroyCalls)
	}
	msg := err.Error()
	for _, want := range []string{"still exists in Hyper-V after vagrant destroy", "manages the VM", "survived vagrant destroy", "Vagrant output above", "Remove-VM -Name 'win11-packer'"} {
		if !strings.Contains(msg, want) {
			t.Errorf("expected error to contain %q, got %q", want, msg)
		}
	}
	assertNoForeignAppDataDirHint(t, msg)
}

func TestRunHypervVagrantDestroyOnWindows_SurvivingVMWithUnknownOwnerAsksForInspection(t *testing.T) {
	tests := []struct {
		name   string
		lookup func(string) ([]string, error)
		reason string
	}{
		{"owner lookup fails", func(string) ([]string, error) { return nil, errors.New("Get-VM: access denied") }, "looking up its files failed: Get-VM: access denied"},
		{"owner lookup is empty", func(string) ([]string, error) { return nil, nil }, "not in a Vagrant state dir layout"},
		{"files outside a Vagrant layout", func(string) ([]string, error) { return []string{`C:\VMs\win11-packer.vhdx`}, nil }, "not in a Vagrant state dir layout"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			restore := stubHypervStopDependencies(t)
			defer restore()
			_ = setHypervTestVagrantRoot(t)
			destroyCalls := stubHypervSurvivingVM(t, tt.lookup)

			err := RunHypervVagrantDestroyOnWindows(hypervDestroyTestConfig("windows11", ""))
			if err == nil {
				t.Fatal("expected destroy to fail when the VM survives vagrant destroy")
			}
			if *destroyCalls != 1 {
				t.Fatalf("expected one vagrant destroy call, got %d", *destroyCalls)
			}
			msg := err.Error()
			for _, want := range []string{
				"still exists in Hyper-V after vagrant destroy",
				"could not determine which app data dir owns it",
				tt.reason,
				"Inspect it before removing anything",
				"`Get-VMHardDiskDrive -VMName 'win11-packer'`",
				"`(Get-VM -Name 'win11-packer').ConfigurationLocation`",
				hypervVagrantDotfilePath("win11-packer"),
				"`$env:DEV_ALCHEMY_APP_DATA_DIR = '<app data dir>'; sailwright destroy windows11 --arch amd64`",
				"`$env:DEV_ALCHEMY_VAGRANT_DIR = '<Vagrant state dir>'; sailwright destroy windows11 --arch amd64`",
			} {
				if !strings.Contains(msg, want) {
					t.Errorf("expected error to contain %q, got %q", want, msg)
				}
			}
			for _, unwanted := range []string{"This app data dir manages the VM", "Remove-VM", "-Force"} {
				if strings.Contains(msg, unwanted) {
					t.Errorf("did not expect error to contain %q, got %q", unwanted, msg)
				}
			}
		})
	}
}

func TestRunHypervVagrantDestroyOnWindows_SameAppDataDirWithChangedVagrantDirOverride(t *testing.T) {
	for _, survived := range []bool{false, true} {
		t.Run(map[bool]string{false: "before destroy", true: "after destroy"}[survived], func(t *testing.T) {
			restore := stubHypervStopDependencies(t)
			defer restore()
			_ = setHypervTestVagrantRoot(t)
			dirs := alchemy_build.GetDirectoriesInstance()
			override := filepath.Join(t.TempDir(), "custom vagrant")
			t.Setenv("DEV_ALCHEMY_VAGRANT_DIR", override)
			dirs.VagrantDir = override
			conventional := filepath.Join(dirs.AppDataDir, ".vagrant", "win11-packer")
			lookup := func(string) ([]string, error) {
				return []string{filepath.Join(conventional, "machines", "default", "hyperv", "disk.vhdx")}, nil
			}
			if survived {
				destroyCalls := stubHypervSurvivingVM(t, lookup)
				defer func() {
					if *destroyCalls != 1 {
						t.Errorf("expected one vagrant destroy call, got %d", *destroyCalls)
					}
				}()
			} else {
				failOnHypervDestroySideEffects(t)
				hypervDestroyVMIDsProbe = presentHypervTestVM
				hypervVMFilePathsLookup = func(string, string) ([]string, error) { return lookup("") }
			}

			err := RunHypervVagrantDestroyOnWindows(hypervDestroyTestConfig("windows11", ""))
			if err == nil {
				t.Fatal("expected destroy to fail")
			}
			msg := err.Error()
			for _, want := range []string{
				"belongs to app data dir " + dirs.AppDataDir,
				"`$env:DEV_ALCHEMY_VAGRANT_DIR = $null; $env:DEV_ALCHEMY_APP_DATA_DIR = " + powershellSingleQuote(dirs.AppDataDir) + "; sailwright destroy windows11 --arch amd64`",
				"DEV_ALCHEMY_VAGRANT_DIR is set to " + override,
			} {
				if !strings.Contains(msg, want) {
					t.Errorf("expected error to contain %q, got %q", want, msg)
				}
			}
		})
	}
}

func TestRunHypervVagrantDestroyOnWindows_CustomVagrantStateDirHintNamesTheRoot(t *testing.T) {
	for _, tt := range []struct {
		name string
		path string
		root string
	}{
		{"custom root", `E:\vagrant-state\win11-packer\machines\default\hyperv\disk.vhdx`, `E:\vagrant-state`},
		{"drive root", `E:\win11-packer\machines\default\hyperv`, `E:\`},
		{"typographic apostrophe", "E:\\O\u2019Brien\\win11-packer\\machines\\default\\hyperv", "E:\\O\u2019Brien"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			restore := stubHypervStopDependencies(t)
			defer restore()
			_ = setHypervTestVagrantRoot(t)
			destroyCalls := stubHypervSurvivingVM(t, func(string) ([]string, error) { return []string{tt.path}, nil })

			err := RunHypervVagrantDestroyOnWindows(hypervDestroyTestConfig("windows11", ""))
			if err == nil {
				t.Fatal("expected destroy to fail when the VM survives vagrant destroy")
			}
			if *destroyCalls != 1 {
				t.Fatalf("expected one vagrant destroy call, got %d", *destroyCalls)
			}
			msg := err.Error()
			for _, want := range []string{
				"under the Vagrant state dir " + tt.root + ",",
				"`$env:DEV_ALCHEMY_VAGRANT_DIR = " + powershellSingleQuote(tt.root) + "; sailwright destroy windows11 --arch amd64`",
			} {
				if !strings.Contains(msg, want) {
					t.Errorf("expected error to contain %q, got %q", want, msg)
				}
			}
			for _, unwanted := range []string{"This app data dir manages the VM", "Remove-VM"} {
				if strings.Contains(msg, unwanted) {
					t.Errorf("did not expect error to contain %q, got %q", unwanted, msg)
				}
			}
		})
	}
}

func TestRunHypervVagrantDestroyOnWindows_NamedInstanceSurvivorFailsWithoutBoxRemoval(t *testing.T) {
	restore := stubHypervStopDependencies(t)
	defer restore()
	vagrantRoot := setHypervTestVagrantRoot(t)
	config := hypervDestroyTestConfig("windows11", "")
	config.Name = "dev1"
	vmName := alchemy_build.InstanceName(config)
	writeHypervTestMachineState(t, vagrantRoot, vmName)
	failOnHypervDestroySideEffects(t)
	destroyCalls := 0
	runHypervVagrantCommandWithEnv = func(_ string, _ time.Duration, _ string, args []string, _ []string, _ string) error {
		if len(args) != 2 || args[0] != "destroy" || args[1] != "-f" {
			t.Fatalf("unexpected vagrant args: %v", args)
		}
		destroyCalls++
		return nil
	}
	hypervDestroyVMIDsProbe = presentHypervTestVM
	hypervVMFilePathsLookup = func(string, string) ([]string, error) { return nil, nil }
	runHypervCommandWithCombinedOutput = func(string, time.Duration, string, []string) (string, error) {
		t.Fatal("did not expect a direct Hyper-V removal for a named instance with local state")
		return "", nil
	}

	err := RunHypervVagrantDestroyOnWindows(config)
	if err == nil {
		t.Fatal("expected destroy to fail when the named VM survives vagrant destroy")
	}
	if destroyCalls != 1 {
		t.Fatalf("expected one vagrant destroy call, got %d", destroyCalls)
	}
	msg := err.Error()
	for _, want := range []string{`"` + vmName + `"`, "still exists in Hyper-V after vagrant destroy", "could not determine which app data dir owns it", "Get-VMHardDiskDrive -VMName '" + vmName + "'"} {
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
	hypervDestroyVMIDsProbe = func(string, []string) ([]string, error) {
		checks++
		if checks == 1 {
			return []string{hypervTestVMID}, nil
		}
		return nil, errors.New("powershell unavailable")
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
	hypervDestroyVMIDsProbe = func(string, []string) ([]string, error) {
		checks++
		if checks == 1 {
			return []string{hypervTestVMID}, nil
		}
		return nil, nil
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
	hypervDestroyVMIDsProbe = func(string, []string) ([]string, error) { checks++; return nil, nil }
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
			name:        "app data dir at a drive root",
			paths:       []string{`D:\.vagrant\win11-packer\machines\default\hyperv`},
			wantDotfile: `D:\.vagrant\win11-packer`,
			wantAppData: `D:\`,
		},
		{
			name:        "app data dir at the file system root",
			paths:       []string{`/.vagrant/win11-packer/machines/default/hyperv/disk.vhdx`},
			wantDotfile: `/.vagrant/win11-packer`,
			wantAppData: `/`,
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
		if !strings.Contains(args[3], "[Convert]::ToBase64String([Text.Encoding]::UTF8.GetBytes(") {
			t.Fatalf("expected the lookup to encode paths as Base64 of UTF-8, got %q", args[3])
		}
		return hypervBase64Lines("C:\\J\u00f6rg\\.vagrant\\win11-packer\\machines\\default\\hyperv", "") + "\r\n" + hypervBase64Lines("C:\\a\\disk.vhdx"), nil
	}
	paths, err := hypervVMFilePaths("dir", "win11-packer")
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 2 || paths[0] != "C:\\J\u00f6rg\\.vagrant\\win11-packer\\machines\\default\\hyperv" || paths[1] != `C:\a\disk.vhdx` {
		t.Fatalf("unexpected paths %q", paths)
	}
}

// hypervBase64Lines renders paths the way the owner lookup script prints
// them: one Base64 line of UTF-8 bytes each, CRLF-terminated.
func hypervBase64Lines(paths ...string) string {
	var b strings.Builder
	for _, path := range paths {
		if path != "" {
			b.WriteString(base64.StdEncoding.EncodeToString([]byte(path)))
		}
		b.WriteString("\r\n")
	}
	return b.String()
}

func TestHypervVMFilePathsRejectsMalformedOutput(t *testing.T) {
	restore := stubHypervStopDependencies(t)
	defer restore()
	for _, output := range []string{"C:\\a\\disk.vhdx\r\n", "Zm9v!\r\n", base64.StdEncoding.EncodeToString([]byte{0xff, 0xfe}) + "\r\n"} {
		runHypervCommandWithCombinedOutput = func(string, time.Duration, string, []string) (string, error) { return output, nil }
		if paths, err := hypervVMFilePaths("dir", "win11-packer"); err == nil {
			t.Errorf("expected output %q to be rejected, got %q", output, paths)
		}
	}
}

// stubHypervOwnerLookupOutput runs the real owner lookup against a stubbed
// command runner that prints the given paths Base64-encoded.
func stubHypervOwnerLookupOutput(t *testing.T, paths ...string) {
	t.Helper()
	hypervVMFilePathsLookup = hypervVMFilePaths
	runHypervCommandWithCombinedOutput = func(_ string, _ time.Duration, _ string, args []string) (string, error) {
		if !strings.Contains(args[3], "ToBase64String") {
			t.Fatalf("unexpected command %v", args)
		}
		return hypervBase64Lines(paths...), nil
	}
}

func TestRunHypervVagrantDestroyOnWindows_OwnerLookupKeepsNonASCIILocalPath(t *testing.T) {
	restore := stubHypervStopDependencies(t)
	defer restore()
	dirs := alchemy_build.GetDirectoriesInstance()
	_ = setHypervTestVagrantRoot(t)
	dirs.AppDataDir = filepath.Join(dirs.AppDataDir, "J\u00f6rg")
	dirs.VagrantDir = filepath.Join(dirs.AppDataDir, ".vagrant")
	failOnHypervDestroySideEffects(t)
	hypervDestroyVMIDsProbe = presentHypervTestVM
	expectedDotfile := hypervVagrantDotfilePath("win11-packer")
	stubHypervOwnerLookupOutput(t, filepath.Join(expectedDotfile, "machines", "default", "hyperv", "Virtual Hard Disks", "win11.vhdx"))

	err := RunHypervVagrantDestroyOnWindows(hypervDestroyTestConfig("windows11", ""))
	if err == nil {
		t.Fatal("expected destroy to be refused")
	}
	msg := err.Error()
	for _, want := range []string{"Vagrant has no machine id", "J\u00f6rg"} {
		if !strings.Contains(msg, want) {
			t.Errorf("expected error to contain %q, got %q", want, msg)
		}
	}
	assertNoForeignAppDataDirHint(t, msg)
}

func TestRunHypervVagrantDestroyOnWindows_OwnerLookupKeepsTypographicApostrophe(t *testing.T) {
	restore := stubHypervStopDependencies(t)
	defer restore()
	_ = setHypervTestVagrantRoot(t)
	failOnHypervDestroySideEffects(t)
	hypervDestroyVMIDsProbe = presentHypervTestVM
	foreign := "C:\\Users\\O\u2019Brien\\AppData\\Local\\sailwright-gateway\\app"
	stubHypervOwnerLookupOutput(t, foreign+`\.vagrant\win11-packer\machines\default\hyperv`)

	err := RunHypervVagrantDestroyOnWindows(hypervDestroyTestConfig("windows11", ""))
	want := "`$env:DEV_ALCHEMY_APP_DATA_DIR = 'C:\\Users\\O\u2019\u2019Brien\\AppData\\Local\\sailwright-gateway\\app'; sailwright destroy windows11 --arch amd64`"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("expected error to contain %q, got %v", want, err)
	}
}

// stubHypervDestroyProbeOutputs runs the real destroy probe against a stubbed
// command runner that answers the n-th probe with outputs[n] (or errs[n]).
func stubHypervDestroyProbeOutputs(t *testing.T, outputs []string, errs []error) *int {
	t.Helper()
	calls := 0
	runHypervCommandWithCombinedOutput = func(_ string, _ time.Duration, executable string, args []string) (string, error) {
		if executable != "powershell" || len(args) != 4 || !strings.Contains(args[3], "sailwright-vm-probe:") {
			t.Fatalf("unexpected command %q %v", executable, args)
		}
		if calls >= len(outputs) {
			t.Fatalf("unexpected probe call %d", calls+1)
		}
		out, err := outputs[calls], errs[calls]
		calls++
		return out, err
	}
	return &calls
}

func TestRunHypervVagrantDestroyOnWindows_PostDestroyProbeRequiresExplicitAbsence(t *testing.T) {
	present := "sailwright-vm-probe: present " + hypervTestVMID + "\r\n"
	for _, tt := range []struct {
		name      string
		output    string
		err       error
		wantErr   string
		wantBoxOK bool
	}{
		{name: "explicit absence", output: "sailwright-vm-probe: missing\r\n", wantBoxOK: true},
		{name: "empty output", output: "", wantErr: "did not report whether the VM exists"},
		{name: "malformed output", output: "Get-VM : The operation failed.\r\n", wantErr: "unexpected Hyper-V output"},
		{name: "invalid id", output: "sailwright-vm-probe: present nope\r\n", wantErr: "unexpected Hyper-V output"},
		{name: "provider failure", output: "Get-VM : access denied", err: errors.New("exit status 1"), wantErr: "access denied"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			restore := stubHypervStopDependencies(t)
			defer restore()
			vagrantRoot := setHypervTestVagrantRoot(t)
			writeHypervTestMachineState(t, vagrantRoot, "win11-packer")
			t.Setenv("XDG_CACHE_HOME", t.TempDir())
			failOnHypervDestroySideEffects(t)
			hypervDestroyVMIDsProbe = hypervVMIDsForDestroy
			probes := stubHypervDestroyProbeOutputs(t, []string{present, tt.output}, []error{nil, tt.err})
			destroyCalls := 0
			runHypervVagrantCommandWithEnv = func(string, time.Duration, string, []string, []string, string) error {
				destroyCalls++
				return nil
			}
			hypervVMFilePathsLookup = func(string, string) ([]string, error) {
				t.Fatal("did not expect an owner lookup")
				return nil, nil
			}
			boxChecked := false
			if tt.wantBoxOK {
				hypervVagrantBoxInstalledChecker = func(string, string) (bool, error) { boxChecked = true; return false, nil }
			}

			err := RunHypervVagrantDestroyOnWindows(hypervDestroyTestConfig("windows11", ""))
			if destroyCalls != 1 || *probes != 2 {
				t.Fatalf("expected one vagrant destroy and two probes, got destroy=%d probes=%d", destroyCalls, *probes)
			}
			if tt.wantErr == "" {
				if err != nil || !boxChecked {
					t.Fatalf("expected success with the box step, got err=%v box=%v", err, boxChecked)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "checking whether the Hyper-V VM is gone failed") || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("expected post-destroy check error containing %q, got %v", tt.wantErr, err)
			}
		})
	}
}

func TestRunHypervVagrantDestroyOnWindows_PreDestroyProbeFailureStopsBeforeAnyChange(t *testing.T) {
	for _, tt := range []struct {
		name   string
		output string
		err    error
	}{
		{"empty output", "", nil},
		{"malformed output", "Running\r\n", nil},
		{"provider failure", "Get-VM : You do not have the required permission", errors.New("exit status 1")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			restore := stubHypervStopDependencies(t)
			defer restore()
			_ = setHypervTestVagrantRoot(t)
			failOnHypervDestroySideEffects(t)
			hypervDestroyVMIDsProbe = hypervVMIDsForDestroy
			probes := stubHypervDestroyProbeOutputs(t, []string{tt.output}, []error{tt.err})

			err := RunHypervVagrantDestroyOnWindows(hypervDestroyTestConfig("ubuntu", "server"))
			if err == nil || !strings.Contains(err.Error(), "failed to inspect Hyper-V VM") {
				t.Fatalf("expected the failed inspection to be reported, got %v", err)
			}
			if *probes != 1 {
				t.Fatalf("expected one probe, got %d", *probes)
			}
		})
	}
}

func TestHypervVMIDsForDestroyScriptIsStrict(t *testing.T) {
	restore := stubHypervStopDependencies(t)
	defer restore()
	var script string
	runHypervCommandWithCombinedOutput = func(_ string, _ time.Duration, _ string, args []string) (string, error) {
		script = args[3]
		return "sailwright-vm-probe: missing\n", nil
	}
	ids, err := hypervVMIDsForDestroy("dir", []string{"VAGRANT_VM_NAME=O'Brien*"})
	if err != nil || ids != nil {
		t.Fatalf("expected explicit absence, got ids=%v err=%v", ids, err)
	}
	for _, want := range []string{"$ErrorActionPreference = 'Stop'", "Get-VM -ErrorAction Stop", "$_.Name -eq $name", "$name = 'O''Brien*'", "exit 1"} {
		if !strings.Contains(script, want) {
			t.Errorf("expected probe script to contain %q, got %q", want, script)
		}
	}
	if strings.Contains(script, "Get-VMHost") {
		t.Errorf("probe script must only need Get-VM: %q", script)
	}
	if strings.Contains(script, "SilentlyContinue") {
		t.Errorf("probe script must not suppress provider errors: %q", script)
	}
}

func TestHypervVMIDsFromProbeOutput(t *testing.T) {
	const otherID = "11111111-2222-3333-4444-555555555555"
	for _, tt := range []struct {
		name    string
		output  string
		want    []string
		wantErr bool
	}{
		{name: "missing", output: "sailwright-vm-probe: missing\r\n"},
		{name: "present", output: "\r\nsailwright-vm-probe: present " + hypervTestVMID + "\r\n", want: []string{hypervTestVMID}},
		{name: "two VMs with the name", output: "sailwright-vm-probe: present " + hypervTestVMID + "\nsailwright-vm-probe: present " + otherID + "\n", want: []string{hypervTestVMID, otherID}},
		{name: "empty", output: " \r\n", wantErr: true},
		{name: "listing probe state", output: "missing\n", wantErr: true},
		{name: "extra output", output: "WARNING: x\nsailwright-vm-probe: missing\n", wantErr: true},
		{name: "missing and present", output: "sailwright-vm-probe: missing\nsailwright-vm-probe: present " + hypervTestVMID + "\n", wantErr: true},
		{name: "present without id", output: "sailwright-vm-probe: present\n", wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := hypervVMIDsFromProbeOutput(tt.output)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if strings.Join(got, ",") != strings.Join(tt.want, ",") {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestRunHypervVagrantDestroyOnWindows_DestroysDefaultVMWhenMachineIDMatches(t *testing.T) {
	restore := stubHypervStopDependencies(t)
	defer restore()
	vagrantRoot := setHypervTestVagrantRoot(t)
	writeHypervTestMachineID(t, vagrantRoot, "win11-packer", strings.ToUpper(hypervTestVMID)+"\r\n")
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	probes := 0
	hypervDestroyVMIDsProbe = func(string, []string) ([]string, error) {
		probes++
		if probes == 1 {
			return []string{hypervTestVMID}, nil
		}
		return nil, nil
	}
	destroyCalls := 0
	runHypervVagrantCommandWithEnv = func(string, time.Duration, string, []string, []string, string) error {
		destroyCalls++
		return nil
	}
	boxChecked := false
	hypervVagrantBoxInstalledChecker = func(string, string) (bool, error) { boxChecked = true; return false, nil }

	if err := RunHypervVagrantDestroyOnWindows(hypervDestroyTestConfig("windows11", "")); err != nil {
		t.Fatalf("expected destroy to succeed, got %v", err)
	}
	if destroyCalls != 1 || probes != 2 || !boxChecked {
		t.Fatalf("expected destroy, re-check and box step; got destroy=%d probes=%d box=%v", destroyCalls, probes, boxChecked)
	}
}

func TestRunHypervVagrantDestroyOnWindows_RefusesDefaultVMWithUnverifiedMachineID(t *testing.T) {
	const otherID = "11111111-2222-3333-4444-555555555555"
	for _, tt := range []struct {
		name    string
		writeID func(t *testing.T, vagrantRoot string)
		vmIDs   []string
		want    []string
	}{
		{"mismatched id", func(t *testing.T, root string) { writeHypervTestMachineState(t, root, "win11-packer") }, []string{otherID},
			[]string{"has id " + otherID, "records id " + hypervTestVMID, "not the one this app data dir created"}},
		{"empty id", func(t *testing.T, root string) { writeHypervTestMachineID(t, root, "win11-packer", " \n") }, []string{hypervTestVMID},
			[]string{"is empty"}},
		{"invalid id", func(t *testing.T, root string) { writeHypervTestMachineID(t, root, "win11-packer", "not-a-guid") }, []string{hypervTestVMID},
			[]string{`"not-a-guid"`, "not a valid VM id"}},
		{"unreadable id", func(t *testing.T, root string) {
			if err := os.MkdirAll(filepath.Join(root, "win11-packer", "machines", "default", "hyperv", "id"), 0o750); err != nil {
				t.Fatal(err)
			}
		}, []string{hypervTestVMID}, []string{"could not be read"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			restore := stubHypervStopDependencies(t)
			defer restore()
			vagrantRoot := setHypervTestVagrantRoot(t)
			tt.writeID(t, vagrantRoot)
			failOnHypervDestroySideEffects(t)
			probes := 0
			hypervDestroyVMIDsProbe = func(string, []string) ([]string, error) { probes++; return tt.vmIDs, nil }
			hypervVMFilePathsLookup = func(string, string) ([]string, error) {
				t.Fatal("did not expect an owner lookup")
				return nil, nil
			}

			err := RunHypervVagrantDestroyOnWindows(hypervDestroyTestConfig("windows11", ""))
			if err == nil {
				t.Fatal("expected destroy to be refused")
			}
			if probes != 1 {
				t.Fatalf("expected only the pre-destroy probe, got %d", probes)
			}
			msg := err.Error()
			wants := append([]string{`"win11-packer"`, "did not run vagrant destroy", "Get-VM -Name 'win11-packer'"}, tt.want...)
			for _, want := range wants {
				if !strings.Contains(msg, want) {
					t.Errorf("expected error to contain %q, got %q", want, msg)
				}
			}
		})
	}
}

func TestRunHypervVagrantDestroyOnWindows_NamedInstanceKeepsVagrantDestroyWithoutIDCheck(t *testing.T) {
	restore := stubHypervStopDependencies(t)
	defer restore()
	vagrantRoot := setHypervTestVagrantRoot(t)
	config := hypervDestroyTestConfig("windows11", "")
	config.Name = "dev1"
	writeHypervTestMachineID(t, vagrantRoot, alchemy_build.InstanceName(config), "11111111-2222-3333-4444-555555555555")
	failOnHypervDestroySideEffects(t)
	probes := 0
	hypervDestroyVMIDsProbe = func(string, []string) ([]string, error) {
		probes++
		if probes == 1 {
			return []string{hypervTestVMID}, nil
		}
		return nil, nil
	}
	destroyCalls := 0
	runHypervVagrantCommandWithEnv = func(string, time.Duration, string, []string, []string, string) error {
		destroyCalls++
		return nil
	}

	if err := RunHypervVagrantDestroyOnWindows(config); err != nil {
		t.Fatalf("expected named destroy to succeed, got %v", err)
	}
	if destroyCalls != 1 || probes != 2 {
		t.Fatalf("expected vagrant destroy and re-check, got destroy=%d probes=%d", destroyCalls, probes)
	}
}

func TestWindowsPathFullyAbsolute(t *testing.T) {
	for path, want := range map[string]bool{
		`C:\VMs\state`:         true,
		`c:/VMs/state`:         true,
		`C:\`:                  true,
		`\\server\share\state`: true,
		`//server/share`:       true,
		`state`:                false,
		`.\state`:              false,
		`..\state`:             false,
		`\VMs`:                 false,
		`/VMs`:                 false,
		`C:VMs`:                false,
		`C:`:                   false,
		`\\server`:             false,
		`\\\server\share`:      false,
		`1:\VMs`:               false,
		``:                     false,
	} {
		if got := windowsPathFullyAbsolute(path); got != want {
			t.Errorf("windowsPathFullyAbsolute(%q) = %v, want %v", path, got, want)
		}
	}
	if hypervDestroyDotfileAbsolute("windows", `\VMs\win11-packer`) || !hypervDestroyDotfileAbsolute("windows", `C:\VMs\win11-packer`) {
		t.Fatal("expected the Windows absolute path check")
	}
	// The native branch follows the host's path rules, so use host paths.
	if native := filepath.Join(t.TempDir(), "win11-packer"); !hypervDestroyDotfileAbsolute(runtime.GOOS, native) {
		t.Fatalf("expected %q to be absolute on %s", native, runtime.GOOS)
	}
	if relative := filepath.Join("state", "win11-packer"); hypervDestroyDotfileAbsolute(runtime.GOOS, relative) {
		t.Fatalf("expected %q to be refused on %s", relative, runtime.GOOS)
	}
}

func TestRunHypervVagrantDestroyOnWindows_RefusesNonAbsoluteVagrantDir(t *testing.T) {
	for _, root := range []string{"state", `\VMs`, `C:VMs`} {
		t.Run(root, func(t *testing.T) {
			// Managed directory setup may create the relative root; keep it
			// out of the package directory.
			t.Chdir(t.TempDir())
			restore := stubHypervStopDependencies(t)
			defer restore()
			_ = setHypervTestVagrantRoot(t)
			t.Setenv("DEV_ALCHEMY_VAGRANT_DIR", root)
			alchemy_build.GetDirectoriesInstance().VagrantDir = root
			failOnHypervDestroySideEffects(t)
			hypervDestroyVMIDsProbe = func(string, []string) ([]string, error) {
				t.Fatal("did not expect a Hyper-V probe")
				return nil, nil
			}
			hypervVMFilePathsLookup = func(string, string) ([]string, error) {
				t.Fatal("did not expect an owner lookup")
				return nil, nil
			}
			hypervDestroyStateStat = func(string) (os.FileInfo, error) {
				t.Fatal("did not expect a local state check")
				return nil, nil
			}
			runHypervCommandWithCombinedOutput = func(string, time.Duration, string, []string) (string, error) {
				t.Fatal("did not expect a direct Hyper-V action")
				return "", nil
			}

			for _, config := range []alchemy_build.VirtualMachineConfig{hypervDestroyTestConfig("windows11", ""), func() alchemy_build.VirtualMachineConfig {
				c := hypervDestroyTestConfig("windows11", "")
				c.Name = "dev1"
				return c
			}()} {
				err := RunHypervVagrantDestroyOnWindows(config)
				if err == nil {
					t.Fatal("expected destroy to refuse a non-absolute Vagrant state dir")
				}
				for _, want := range []string{
					filepath.Join(root, alchemy_build.InstanceName(config)),
					"is not an absolute path",
					"`$env:DEV_ALCHEMY_VAGRANT_DIR = '<absolute path>'`",
					"create and destroy",
				} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("expected error to contain %q, got %q", want, err)
					}
				}
			}
		})
	}
}

func TestRunHypervVagrantDestroyOnWindows_AbsoluteVagrantDirOverrideDestroys(t *testing.T) {
	restore := stubHypervStopDependencies(t)
	defer restore()
	_ = setHypervTestVagrantRoot(t)
	override := filepath.Join(t.TempDir(), "custom vagrant")
	t.Setenv("DEV_ALCHEMY_VAGRANT_DIR", override)
	alchemy_build.GetDirectoriesInstance().VagrantDir = override
	writeHypervTestMachineState(t, override, "win11-packer")
	probes := 0
	hypervDestroyVMIDsProbe = func(string, []string) ([]string, error) {
		probes++
		if probes == 1 {
			return []string{hypervTestVMID}, nil
		}
		return nil, nil
	}
	hypervVMFilePathsLookup = func(string, string) ([]string, error) {
		t.Fatal("did not expect an owner lookup")
		return nil, nil
	}
	destroyCalls := 0
	runHypervVagrantCommandWithEnv = func(_ string, _ time.Duration, _ string, _ []string, env []string, _ string) error {
		destroyCalls++
		assertEnvContainsEntry(t, env, "VAGRANT_DOTFILE_PATH="+filepath.Join(override, "win11-packer"))
		return nil
	}
	boxChecked := false
	hypervVagrantBoxInstalledChecker = func(string, string) (bool, error) { boxChecked = true; return false, nil }

	if err := RunHypervVagrantDestroyOnWindows(hypervDestroyTestConfig("windows11", "")); err != nil {
		t.Fatalf("expected destroy to succeed, got %v", err)
	}
	if destroyCalls != 1 || probes != 2 || !boxChecked {
		t.Fatalf("expected destroy, re-check and box step; got destroy=%d probes=%d box=%v", destroyCalls, probes, boxChecked)
	}
}

func assertAmbiguousHypervVMError(t *testing.T, err error, ids ...string) {
	t.Helper()
	if err == nil {
		t.Fatal("expected destroy to fail for VMs that share a name")
	}
	msg := err.Error()
	wants := []string{`"win11-packer"`, fmt.Sprintf("%d Hyper-V VMs have that name", len(ids))}
	for _, id := range ids {
		wants = append(wants, id, "`Get-VM -Id '"+id+"' | Format-List Name, Id, ConfigurationLocation`")
	}
	for _, want := range wants {
		if !strings.Contains(msg, want) {
			t.Errorf("expected error to contain %q, got %q", want, msg)
		}
	}
	for _, unwanted := range []string{"Remove-VM", "-Force", "delete its files", "Get-VM -Name"} {
		if strings.Contains(msg, unwanted) {
			t.Errorf("did not expect error to contain %q, got %q", unwanted, msg)
		}
	}
}

func TestRunHypervVagrantDestroyOnWindows_RefusesAmbiguousNameBeforeAnyChange(t *testing.T) {
	const otherID = "11111111-2222-3333-4444-555555555555"
	for _, withState := range []bool{false, true} {
		t.Run(fmt.Sprintf("local state %v", withState), func(t *testing.T) {
			restore := stubHypervStopDependencies(t)
			defer restore()
			vagrantRoot := setHypervTestVagrantRoot(t)
			if withState {
				writeHypervTestMachineState(t, vagrantRoot, "win11-packer")
			}
			failOnHypervDestroySideEffects(t)
			probes := 0
			hypervDestroyVMIDsProbe = func(string, []string) ([]string, error) { probes++; return []string{hypervTestVMID, otherID}, nil }
			hypervVMFilePathsLookup = func(string, string) ([]string, error) {
				t.Fatal("did not expect an owner lookup")
				return nil, nil
			}

			err := RunHypervVagrantDestroyOnWindows(hypervDestroyTestConfig("windows11", ""))
			assertAmbiguousHypervVMError(t, err, hypervTestVMID, otherID)
			if !strings.Contains(err.Error(), "did not run vagrant destroy") || probes != 1 {
				t.Fatalf("expected a refusal after one probe, got probes=%d err=%v", probes, err)
			}
		})
	}
}

func TestRunHypervVagrantDestroyOnWindows_RefusesAmbiguousNamedInstanceWithoutState(t *testing.T) {
	const otherID = "11111111-2222-3333-4444-555555555555"
	restore := stubHypervStopDependencies(t)
	defer restore()
	_ = setHypervTestVagrantRoot(t)
	config := hypervDestroyTestConfig("windows11", "")
	config.Name = "dev1"
	failOnHypervDestroySideEffects(t)
	hypervDestroyVMIDsProbe = func(string, []string) ([]string, error) { return []string{hypervTestVMID, otherID}, nil }
	hypervVMFilePathsLookup = func(string, string) ([]string, error) {
		t.Fatal("did not expect an owner lookup")
		return nil, nil
	}
	runHypervCommandWithCombinedOutput = func(string, time.Duration, string, []string) (string, error) {
		t.Fatal("did not expect a direct Hyper-V removal by name")
		return "", nil
	}

	err := RunHypervVagrantDestroyOnWindows(config)
	if err == nil {
		t.Fatal("expected destroy to fail for VMs that share a name")
	}
	for _, want := range []string{`"` + alchemy_build.InstanceName(config) + `"`, "2 Hyper-V VMs have that name", "`Get-VM -Id '" + otherID + "' | Format-List Name, Id, ConfigurationLocation`", "did not run vagrant destroy"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("expected error to contain %q, got %q", want, err)
		}
	}
}

func TestRunHypervVagrantDestroyOnWindows_SeveralSurvivorsGetInspectionByID(t *testing.T) {
	const otherID = "11111111-2222-3333-4444-555555555555"
	restore := stubHypervStopDependencies(t)
	defer restore()
	_ = setHypervTestVagrantRoot(t)
	destroyCalls := stubHypervSurvivingVM(t, func(string) ([]string, error) {
		t.Fatal("did not expect an owner lookup")
		return nil, nil
	})
	probes := 0
	hypervDestroyVMIDsProbe = func(string, []string) ([]string, error) {
		probes++
		if probes == 1 {
			return []string{hypervTestVMID}, nil
		}
		return []string{hypervTestVMID, otherID}, nil
	}

	err := RunHypervVagrantDestroyOnWindows(hypervDestroyTestConfig("windows11", ""))
	assertAmbiguousHypervVMError(t, err, hypervTestVMID, otherID)
	if *destroyCalls != 1 || !strings.Contains(err.Error(), "still exist after vagrant destroy") {
		t.Fatalf("expected one vagrant destroy and a survivor error, got destroy=%d err=%v", *destroyCalls, err)
	}
}

func TestRunHypervVagrantDestroyOnWindows_StateInspectionErrorStopsBeforeAnyChange(t *testing.T) {
	restore := stubHypervStopDependencies(t)
	defer restore()
	_ = setHypervTestVagrantRoot(t)
	failOnHypervDestroySideEffects(t)
	hypervDestroyVMIDsProbe = presentHypervTestVM
	hypervVMFilePathsLookup = func(string, string) ([]string, error) {
		t.Fatal("did not expect an owner lookup")
		return nil, nil
	}
	idPath := filepath.Join(hypervVagrantDotfilePath("win11-packer"), "machines", "default", "hyperv", "id")
	hypervDestroyStateStat = func(name string) (os.FileInfo, error) {
		if name != idPath {
			t.Fatalf("expected the state check for %s, got %s", idPath, name)
		}
		return nil, &os.PathError{Op: "stat", Path: name, Err: os.ErrPermission}
	}

	err := RunHypervVagrantDestroyOnWindows(hypervDestroyTestConfig("windows11", ""))
	if err == nil {
		t.Fatal("expected destroy to fail when the local state cannot be inspected")
	}
	msg := err.Error()
	for _, want := range []string{idPath, "permission denied", "did not run vagrant destroy"} {
		if !strings.Contains(msg, want) {
			t.Errorf("expected error to contain %q, got %q", want, msg)
		}
	}
	for _, unwanted := range []string{"interrupted", "Remove-VM", "no Vagrant machine"} {
		if strings.Contains(msg, unwanted) {
			t.Errorf("did not expect error to contain %q, got %q", unwanted, msg)
		}
	}
}

func TestCheckHypervDestroyStateDirCreatesNoDirectories(t *testing.T) {
	work := t.TempDir()
	t.Chdir(work)
	if err := os.WriteFile("occupied", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DEV_ALCHEMY_APP_DATA_DIR", filepath.Join(t.TempDir(), "app"))
	named := hypervDestroyTestConfig("windows11", "")
	named.Name = "dev1"
	targets := []alchemy_build.VirtualMachineConfig{hypervDestroyTestConfig("windows11", ""), named}

	for _, root := range []string{"state", `\VMs`, `C:VMs`, filepath.Join("occupied", "child")} {
		t.Setenv("DEV_ALCHEMY_VAGRANT_DIR", root)
		err := CheckHypervDestroyStateDir(targets)
		if err == nil || !strings.Contains(err.Error(), "is not an absolute path") ||
			!strings.Contains(err.Error(), "`$env:DEV_ALCHEMY_VAGRANT_DIR = '<absolute path>'`") ||
			!strings.Contains(err.Error(), filepath.Join(root, alchemy_build.InstanceName(targets[0]))) {
			t.Errorf("root %q: expected the absolute-path refusal, got %v", root, err)
		}
	}
	other := targets[0]
	other.VirtualizationEngine = alchemy_build.VirtualizationEngineQemu
	if err := CheckHypervDestroyStateDir([]alchemy_build.VirtualMachineConfig{other}); err != nil {
		t.Errorf("expected non-Hyper-V targets to pass, got %v", err)
	}

	t.Setenv("DEV_ALCHEMY_VAGRANT_DIR", "")
	t.Setenv("DEV_ALCHEMY_APP_DATA_DIR", "app")
	if err := CheckHypervDestroyStateDir(targets); err == nil || !strings.Contains(err.Error(), filepath.Join("app", ".vagrant")) {
		t.Errorf("expected a relative app data dir to be refused, got %v", err)
	}

	absolute := filepath.Join(t.TempDir(), "missing", "vagrant")
	t.Setenv("DEV_ALCHEMY_VAGRANT_DIR", absolute)
	if err := CheckHypervDestroyStateDir(targets); err != nil {
		t.Errorf("expected an absolute state dir to pass, got %v", err)
	}
	if _, err := os.Stat(filepath.Dir(absolute)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("expected no directory to be created for %q, got %v", absolute, err)
	}
	entries, err := os.ReadDir(work)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "occupied" || entries[0].IsDir() {
		t.Errorf("expected the working directory to stay untouched, got %v", entries)
	}
}
