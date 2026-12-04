package deploy

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// SW-127: `destroy list` must not call a Hyper-V default VM ready to destroy
// when destroy would refuse it because this app data dir has no Vagrant
// machine id for it.
func TestInspectDestroyTargetReportsHypervOwnership(t *testing.T) {
	const gatewayAppData = `C:\Users\dev\AppData\Local\sailwright-gateway\app`
	foreignPaths := func(string, string) ([]string, error) {
		return []string{gatewayAppData + `\.vagrant\win11-packer\machines\default\hyperv`}, nil
	}
	for _, tc := range []struct {
		name         string
		instance     string
		vmExists     bool
		boxInstalled bool
		machineID    bool
		paths        func(vagrantRoot string) func(string, string) ([]string, error)
		wantExists   bool
		wantBlocked  string
		wantNote     []string
	}{
		{
			name: "owned by another app data dir", vmExists: true,
			paths:      func(string) func(string, string) ([]string, error) { return foreignPaths },
			wantExists: true, wantBlocked: DestroyBlockedOwnedElsewhere,
			wantNote: []string{
				`"win11-packer"`,
				"belongs to app data dir " + gatewayAppData,
				"`$env:DEV_ALCHEMY_APP_DATA_DIR = '" + gatewayAppData + "'; sailwright destroy windows11 --arch amd64`",
			},
		},
		{
			name: "owned by another Vagrant state dir", vmExists: true,
			paths: func(string) func(string, string) ([]string, error) {
				return func(string, string) ([]string, error) {
					return []string{`D:\vagrant-state\win11-packer\machines\default\hyperv\Virtual Hard Disks\win11.vhdx`}, nil
				}
			},
			wantExists: true, wantBlocked: DestroyBlockedOwnedElsewhere,
			wantNote: []string{`D:\vagrant-state\win11-packer`, "`$env:DEV_ALCHEMY_VAGRANT_DIR = 'D:\\vagrant-state'; sailwright destroy windows11 --arch amd64`"},
		},
		{
			name: "owner lookup fails", vmExists: true,
			paths: func(string) func(string, string) ([]string, error) {
				return func(string, string) ([]string, error) { return nil, errors.New("Get-VM: access denied") }
			},
			wantExists: true, wantBlocked: DestroyBlockedOwnedElsewhere,
			wantNote: []string{"no Vagrant machine", "sailwright-gateway", "`sailwright destroy windows11 --arch amd64`"},
		},
		{
			name: "files here without machine id", vmExists: true,
			paths: func(vagrantRoot string) func(string, string) ([]string, error) {
				return func(string, string) ([]string, error) {
					return []string{filepath.Join(vagrantRoot, "win11-packer", "machines", "default", "hyperv")}, nil
				}
			},
			wantExists: true, wantBlocked: DestroyBlockedManualRemoval,
			wantNote: []string{"interrupted `vagrant up`", "Remove-VM -Name 'win11-packer' -Force"},
		},
		{name: "machine id here", vmExists: true, machineID: true, wantExists: true},
		{name: "named instance", instance: "work", vmExists: true, wantExists: true},
		{name: "only the box", boxInstalled: true, wantExists: true},
		{name: "absent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			restore := stubHypervStopDependencies(t)
			defer restore()
			vagrantRoot := setHypervTestVagrantRoot(t)
			failOnHypervDestroySideEffects(t)
			hypervVagrantMachineExistsChecker = func(string, []string) (bool, error) { return tc.vmExists, nil }
			hypervVagrantBoxInstalledChecker = func(string, string) (bool, error) { return tc.boxInstalled, nil }
			lookups := 0
			hypervVMFilePathsLookup = func(dir string, vmName string) ([]string, error) {
				lookups++
				if tc.paths == nil {
					t.Fatal("did not expect an owner lookup")
				}
				return tc.paths(vagrantRoot)(dir, vmName)
			}
			if tc.machineID {
				writeHypervTestMachineState(t, vagrantRoot, "win11-packer")
			}
			config := hypervDestroyTestConfig("windows11", "")
			config.Name = tc.instance

			state, err := InspectDestroyTarget(config)
			if err != nil {
				t.Fatalf("inspect: %v", err)
			}
			if state.Exists != tc.wantExists || state.Blocked != tc.wantBlocked {
				t.Fatalf("got exists=%v blocked=%q, want exists=%v blocked=%q", state.Exists, state.Blocked, tc.wantExists, tc.wantBlocked)
			}
			if tc.wantBlocked == "" && state.Note != "" {
				t.Fatalf("unexpected note %q", state.Note)
			}
			for _, want := range tc.wantNote {
				if !strings.Contains(state.Note, want) {
					t.Errorf("note lacks %q: %q", want, state.Note)
				}
			}
			if tc.paths != nil && lookups != 1 {
				t.Fatalf("expected one owner lookup, got %d", lookups)
			}
			if exists, err := DestroyTargetExists(config); err != nil || exists != tc.wantExists {
				t.Fatalf("DestroyTargetExists = %v, %v", exists, err)
			}
		})
	}
}

// An unreadable Vagrant machine id must not be mistaken for a foreign VM.
func TestInspectDestroyTargetFailsWhenHypervMachineIDCannotBeRead(t *testing.T) {
	restore := stubHypervStopDependencies(t)
	defer restore()
	_ = setHypervTestVagrantRoot(t)
	failOnHypervDestroySideEffects(t)
	hypervVagrantMachineExistsChecker = func(string, []string) (bool, error) { return true, nil }
	hypervVagrantBoxInstalledChecker = func(string, string) (bool, error) { return false, nil }
	hypervDestroyStateStat = func(string) (os.FileInfo, error) { return nil, fs.ErrPermission }
	hypervVMFilePathsLookup = func(string, string) ([]string, error) {
		t.Fatal("did not expect an owner lookup")
		return nil, nil
	}

	if _, err := InspectDestroyTarget(hypervDestroyTestConfig("windows11", "")); err == nil || !strings.Contains(err.Error(), "could not inspect the local Vagrant state") {
		t.Fatalf("expected the machine id error, got %v", err)
	}
}
