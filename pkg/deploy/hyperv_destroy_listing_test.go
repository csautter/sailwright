package deploy

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	alchemy_build "github.com/csautter/dev-alchemy/pkg/build"
)

// SW-127: `destroy list` must not call a Hyper-V default VM ready to destroy
// when destroy would refuse it because this app data dir has no Vagrant
// machine id for it. Its note only suggests read-only inspection or commands
// for the identified owner.
func TestInspectDestroyTargetReportsHypervOwnership(t *testing.T) {
	const gatewayAppData = `C:\Users\dev\AppData\Local\sailwright-gateway\app`
	paths := func(found ...string) func(appData, vagrantRoot string) func(string, string) ([]string, error) {
		return func(appData, vagrantRoot string) func(string, string) ([]string, error) {
			return func(string, string) ([]string, error) {
				var out []string
				for _, p := range found {
					out = append(out, strings.NewReplacer("<appdata>", appData, "<root>", vagrantRoot).Replace(p))
				}
				return out, nil
			}
		}
	}
	for _, tc := range []struct {
		name         string
		instance     string
		vagrantDir   bool // set DEV_ALCHEMY_VAGRANT_DIR to a custom root
		vmExists     bool
		boxInstalled bool
		machineID    bool
		paths        func(appData, vagrantRoot string) func(string, string) ([]string, error)
		wantExists   bool
		wantBlocked  string
		wantNote     []string
		rejectNote   []string
	}{
		{
			name: "owned by another app data dir", vmExists: true,
			paths:      paths(gatewayAppData + `\.vagrant\win11-packer\machines\default\hyperv`),
			wantExists: true, wantBlocked: DestroyBlockedOwnedElsewhere,
			wantNote: []string{
				`"win11-packer"`,
				"belongs to app data dir " + gatewayAppData,
				"`$env:DEV_ALCHEMY_APP_DATA_DIR = '" + gatewayAppData + "'; sailwright destroy windows11 --arch amd64`",
			},
		},
		{
			// F-03: the per-target lock lives in the app data dir.
			name: "owned by another Vagrant state dir", vmExists: true,
			paths:      paths(`D:\vagrant-state\win11-packer\machines\default\hyperv\Virtual Hard Disks\win11.vhdx`),
			wantExists: true, wantBlocked: DestroyBlockedOwnedElsewhere,
			wantNote: []string{
				`D:\vagrant-state\win11-packer`,
				"`$env:DEV_ALCHEMY_VAGRANT_DIR = 'D:\\vagrant-state'; sailwright destroy windows11 --arch amd64`",
				"also set DEV_ALCHEMY_APP_DATA_DIR to the app data dir that created it",
			},
		},
		{
			// F-06: the conventional state of this app data dir, hidden by an override.
			name: "default Vagrant state of this app data dir under an override", vagrantDir: true, vmExists: true,
			paths:      paths(`<appdata>\.vagrant\win11-packer\machines\default\hyperv`),
			wantExists: true, wantBlocked: DestroyBlockedOwnedElsewhere,
			wantNote:   []string{"the default Vagrant state dir of this app data dir, but DEV_ALCHEMY_VAGRANT_DIR selects", "$env:DEV_ALCHEMY_VAGRANT_DIR = $null"},
			rejectNote: []string{"not to this one"},
		},
		{
			// F-02: no destroy command while the owner is unknown.
			name: "owner lookup fails", vmExists: true,
			paths: func(string, string) func(string, string) ([]string, error) {
				return func(string, string) ([]string, error) { return nil, errors.New("Get-VM: access denied") }
			},
			wantExists: true, wantBlocked: DestroyBlockedOwnedElsewhere,
			wantNote:   []string{"no Vagrant machine", "sailwright-gateway", "looking up its files in Hyper-V failed, see the log line above", "Get-VMHardDiskDrive -VMName 'win11-packer'"},
			rejectNote: []string{"sailwright destroy", "Remove-VM", "access denied"},
		},
		{
			// F-01: several VMs can share the name, so removal goes by id.
			name: "files here without machine id", vmExists: true,
			paths:      paths(filepath.Join("<root>", "win11-packer", "machines", "default", "hyperv", "Virtual Hard Disks", "disk.vhdx")),
			wantExists: true, wantBlocked: DestroyBlockedManualRemoval,
			wantNote: []string{
				"interrupted `vagrant up`",
				"Get-VM -Name 'win11-packer' -ErrorAction Stop | Format-List Id, ConfigurationLocation",
				"Get-VM -Name 'win11-packer' -ErrorAction Stop | Get-VMHardDiskDrive -ErrorAction Stop | Format-List VMId, Path",
				"one VM can have files in other app data dirs too",
			},
			// Round 3: no removal or file deletion command in a listing note.
			rejectNote: []string{"Remove-VM -", "Remove-Item", "delete its files"},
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
			if tc.vagrantDir {
				vagrantRoot = filepath.Join(t.TempDir(), "custom-vagrant")
				t.Setenv("DEV_ALCHEMY_VAGRANT_DIR", vagrantRoot)
				alchemy_build.GetDirectoriesInstance().VagrantDir = vagrantRoot
			}
			appData := alchemy_build.GetDirectoriesInstance().AppDataDir
			failOnHypervDestroySideEffects(t)
			hypervVagrantMachineExistsChecker = func(string, []string) (bool, error) { return tc.vmExists, nil }
			hypervVagrantBoxInstalledChecker = func(string, string) (bool, error) { return tc.boxInstalled, nil }
			hypervVMFilePathsLookup = func(string, string) ([]string, error) {
				t.Fatal("the listing must use its own bounded owner lookup")
				return nil, nil
			}
			lookups := 0
			hypervListingVMFilePathsLookup = func(dir string, vmName string) ([]string, error) {
				lookups++
				if tc.paths == nil {
					t.Fatal("did not expect an owner lookup")
				}
				return tc.paths(appData, vagrantRoot)(dir, vmName)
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
			for _, reject := range tc.rejectNote {
				if strings.Contains(state.Note, reject) {
					t.Errorf("note must not contain %q: %q", reject, state.Note)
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

// F-04: the listing's owner lookup has a shorter timeout than destroy's, so
// several blocked rows stay within the gateway's listing deadline.
func TestHypervListingOwnerLookupIsBounded(t *testing.T) {
	restore := stubHypervStopDependencies(t)
	defer restore()
	var timeouts []time.Duration
	runHypervCommandWithCombinedOutput = func(_ string, timeout time.Duration, _ string, _ []string) (string, error) {
		timeouts = append(timeouts, timeout)
		return "", nil
	}
	if _, err := hypervListingVMFilePathsLookup(t.TempDir(), "win11-packer"); err != nil {
		t.Fatal(err)
	}
	if _, err := hypervVMFilePaths(t.TempDir(), "win11-packer"); err != nil {
		t.Fatal(err)
	}
	if len(timeouts) != 2 || timeouts[0] != hypervListingOwnerLookupTimeout || timeouts[0] >= timeouts[1] {
		t.Fatalf("expected a shorter listing timeout than destroy's, got %v", timeouts)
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
	hypervListingVMFilePathsLookup = func(string, string) ([]string, error) {
		t.Fatal("did not expect an owner lookup")
		return nil, nil
	}

	if _, err := InspectDestroyTarget(hypervDestroyTestConfig("windows11", "")); err == nil || !strings.Contains(err.Error(), "could not inspect the local Vagrant state") {
		t.Fatalf("expected the machine id error, got %v", err)
	}
}
