package cmd

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	alchemy_build "github.com/csautter/dev-alchemy/pkg/build"
	alchemy_deploy "github.com/csautter/dev-alchemy/pkg/deploy"
	"github.com/spf13/cobra"
)

func TestRunDestroyReturnsErrorForUnsupportedEngine(t *testing.T) {
	vm := alchemy_build.VirtualMachineConfig{
		OS:                   "windows11",
		Arch:                 "amd64",
		VirtualizationEngine: alchemy_build.VirtualizationEngineVirtualBox,
	}

	err := runDestroy(vm)
	if err == nil {
		t.Fatal("expected error for unsupported destroy configuration")
	}
	if !strings.Contains(err.Error(), string(alchemy_build.VirtualizationEngineVirtualBox)) {
		t.Fatalf("expected error to mention engine %q, got %q", vm.VirtualizationEngine, err.Error())
	}
}

func TestIsDestroySupported(t *testing.T) {
	tests := []struct {
		name string
		vm   alchemy_build.VirtualMachineConfig
		want bool
	}{
		{
			name: "utm supported",
			vm: alchemy_build.VirtualMachineConfig{
				OS:                   "ubuntu",
				Arch:                 "arm64",
				UbuntuType:           "server",
				HostOs:               alchemy_build.HostOsDarwin,
				VirtualizationEngine: alchemy_build.VirtualizationEngineUtm,
			},
			want: true,
		},
		{
			name: "hyperv supported",
			vm: alchemy_build.VirtualMachineConfig{
				OS:                   "windows11",
				Arch:                 "amd64",
				HostOs:               alchemy_build.HostOsWindows,
				VirtualizationEngine: alchemy_build.VirtualizationEngineHyperv,
			},
			want: true,
		},
		{
			name: "tart supported",
			vm: alchemy_build.VirtualMachineConfig{
				OS:                   "macos",
				Arch:                 "arm64",
				HostOs:               alchemy_build.HostOsDarwin,
				VirtualizationEngine: alchemy_build.VirtualizationEngineTart,
			},
			want: true,
		},
		{
			name: "linux qemu supported",
			vm: alchemy_build.VirtualMachineConfig{
				OS:                   "ubuntu",
				Arch:                 "amd64",
				UbuntuType:           "desktop",
				HostOs:               alchemy_build.HostOsLinux,
				VirtualizationEngine: alchemy_build.VirtualizationEngineQemu,
			},
			want: true,
		},
		{
			name: "linux qemu windows supported",
			vm: alchemy_build.VirtualMachineConfig{
				OS:                   "windows11",
				Arch:                 "amd64",
				HostOs:               alchemy_build.HostOsLinux,
				VirtualizationEngine: alchemy_build.VirtualizationEngineQemu,
			},
			want: true,
		},
		{
			name: "virtualbox unsupported",
			vm: alchemy_build.VirtualMachineConfig{
				OS:                   "windows11",
				Arch:                 "amd64",
				HostOs:               alchemy_build.HostOsWindows,
				VirtualizationEngine: alchemy_build.VirtualizationEngineVirtualBox,
			},
			want: false,
		},
	}

	for _, tt := range tests {
		if got := isDestroySupported(tt.vm); got != tt.want {
			t.Fatalf("%s: expected %v, got %v", tt.name, tt.want, got)
		}
	}
}

func TestAvailableDestroyVirtualMachinesOnlyReturnsSupportedConfigs(t *testing.T) {
	for _, vm := range availableDestroyVirtualMachines() {
		if !isDestroySupported(vm) {
			t.Fatalf("expected only supported destroy configs, got engine %q", vm.VirtualizationEngine)
		}
	}
}

func TestEveryCreateSupportedVirtualMachineAlsoSupportsDestroy(t *testing.T) {
	for _, vm := range alchemy_build.AvailableVirtualMachineConfigs() {
		if !isCreateSupported(vm) {
			continue
		}
		if !isDestroySupported(vm) {
			t.Fatalf(
				"expected create-supported config to support destroy: OS=%s type=%s arch=%s host=%s engine=%s",
				vm.OS,
				vm.UbuntuType,
				vm.Arch,
				vm.HostOs,
				vm.VirtualizationEngine,
			)
		}
	}
}

// SW-127: a VM that destroy would refuse is not listed as ready to destroy, in
// the table and in JSON; the note on stderr names its owner and keeps the JSON
// document on stdout intact.
func TestDestroyListShowsBlockedTargetWithNote(t *testing.T) {
	fakeGuestSecurity(t, "nat", true, false)
	previousInspector, previousJSON := inspectDestroyTarget, listOutputJSON
	t.Cleanup(func() { inspectDestroyTarget, listOutputJSON = previousInspector, previousJSON })
	const note = `Hyper-V VM "win11-packer" belongs to app data dir C:\gw\app`
	inspectDestroyTarget = func(alchemy_build.VirtualMachineConfig) (alchemy_deploy.DestroyTargetState, error) {
		return alchemy_deploy.DestroyTargetState{Exists: true, Blocked: alchemy_deploy.DestroyBlockedOwnedElsewhere, Note: note}, nil
	}
	vm := alchemy_build.VirtualMachineConfig{
		OS: "windows11", Arch: "amd64",
		HostOs: alchemy_build.HostOsWindows, VirtualizationEngine: alchemy_build.VirtualizationEngineHyperv,
	}

	for _, asJSON := range []bool{false, true} {
		listOutputJSON = asJSON
		stderr, err := os.CreateTemp(t.TempDir(), "stderr")
		if err != nil {
			t.Fatal(err)
		}
		previousStderr := os.Stderr
		os.Stderr = stderr
		var stdout bytes.Buffer
		err = printVirtualMachineCombinationTable(&stdout, "title", "empty", []alchemy_build.VirtualMachineConfig{vm},
			[]string{"OS", "Type", "Arch", "State", "Destroy"}, destroyListingRow)
		os.Stderr = previousStderr
		_ = stderr.Close()
		if err != nil {
			t.Fatal(err)
		}
		diagnostics, err := os.ReadFile(stderr.Name())
		if err != nil {
			t.Fatal(err)
		}
		output := stdout.String()
		if strings.Contains(output, "ready to destroy") || strings.Contains(output, note) {
			t.Fatalf("json=%v: blocked target listed as ready or note on stdout:\n%s", asJSON, output)
		}
		want := "exists  owned elsewhere"
		if asJSON {
			want = `"fields":{"destroy":"owned elsewhere","state":"exists"}`
		}
		if !strings.Contains(output, want) {
			t.Fatalf("json=%v: expected %q in:\n%s", asJSON, want, output)
		}
		if !strings.Contains(string(diagnostics), "note: "+note+"\n") {
			t.Fatalf("json=%v: expected the note on stderr, got %q", asJSON, diagnostics)
		}
	}
}

func TestPrintAvailableDestroyCombinationsIncludesDestroyReadiness(t *testing.T) {
	previousInspector := inspectDestroyTarget
	t.Cleanup(func() {
		inspectDestroyTarget = previousInspector
	})

	inspectDestroyTarget = func(vm alchemy_build.VirtualMachineConfig) (alchemy_deploy.DestroyTargetState, error) {
		return alchemy_deploy.DestroyTargetState{Exists: vm.OS == "macos"}, nil
	}

	var buf bytes.Buffer
	err := printVirtualMachineCombinationTable(
		&buf,
		"Available destroy combinations for host OS: darwin",
		"No destroy combinations are available for the current host OS.",
		[]alchemy_build.VirtualMachineConfig{
			{
				OS:                   "macos",
				Arch:                 "arm64",
				HostOs:               alchemy_build.HostOsDarwin,
				VirtualizationEngine: alchemy_build.VirtualizationEngineTart,
			},
			{
				OS:                   "windows11",
				Arch:                 "amd64",
				HostOs:               alchemy_build.HostOsDarwin,
				VirtualizationEngine: alchemy_build.VirtualizationEngineUtm,
			},
		},
		[]string{"OS", "Type", "Arch", "State", "Destroy"},
		destroyListingRow,
	)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "State") || !strings.Contains(output, "Destroy") {
		t.Fatalf("expected destroy readiness headers, got %q", output)
	}
	if !strings.Contains(output, "macos  -     arm64  exists") || !strings.Contains(output, "ready to destroy") {
		t.Fatalf("expected existing macos destroy target row, got %q", output)
	}
	if !strings.Contains(output, "windows11  -     amd64  missing") || !strings.Contains(output, "already absent") {
		t.Fatalf("expected missing windows destroy target row, got %q", output)
	}
}

// destroyStateDirTestEnv selects Windows Hyper-V destroy targets, runs the CLI
// from an empty temporary working directory and traps every later step.
// It returns the working directory, a CLI runner and the recorded steps.
func destroyStateDirTestEnv(t *testing.T) (string, func(args ...string) error, *[]string) {
	t.Helper()
	work := t.TempDir()
	t.Chdir(work)
	t.Setenv("DEV_ALCHEMY_APP_DATA_DIR", filepath.Join(t.TempDir(), "app"))
	var steps []string
	oldConfigs, oldDiscover, oldDestroy := destroyHostVirtualMachineConfigs, discoverNamedInstances, runDestroyFunc
	oldRootPreRun, oldHostOs := rootCmd.PersistentPreRun, destroyHostOs
	destroyHostOs = func() alchemy_build.HostOsType { return alchemy_build.HostOsWindows }
	destroyHostVirtualMachineConfigs = func() []alchemy_build.VirtualMachineConfig {
		return alchemy_build.AvailableVirtualMachineConfigsForHostOS(alchemy_build.HostOsWindows)
	}
	discoverNamedInstances = func(bases []alchemy_build.VirtualMachineConfig) ([]alchemy_build.VirtualMachineConfig, error) {
		steps = append(steps, "discover")
		return nil, nil
	}
	runDestroyFunc = func(vm alchemy_build.VirtualMachineConfig) error {
		steps = append(steps, "destroy "+alchemy_build.InstanceName(vm))
		return nil
	}
	// The root hook initializes the managed directories.
	rootCmd.PersistentPreRun = func(*cobra.Command, []string) { steps = append(steps, "managed dirs") }
	t.Cleanup(func() {
		destroyHostVirtualMachineConfigs, discoverNamedInstances, runDestroyFunc = oldConfigs, oldDiscover, oldDestroy
		rootCmd.PersistentPreRun, destroyHostOs = oldRootPreRun, oldHostOs
		resetCommandFlags(rootCmd)
		rootCmd.SetArgs(nil)
	})
	run := func(args ...string) error {
		resetCommandFlags(rootCmd)
		rootCmd.SetArgs(args)
		rootCmd.SetOut(io.Discard)
		rootCmd.SetErr(io.Discard)
		return rootCmd.Execute()
	}
	return work, run, &steps
}

func assertDestroyStateDirRefusal(t *testing.T, err error, steps []string, work string, keep ...string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "is not an absolute path") ||
		!strings.Contains(err.Error(), "`$env:DEV_ALCHEMY_VAGRANT_DIR = '<absolute path>'`") {
		t.Fatalf("expected the absolute-path refusal, got %v", err)
	}
	if len(steps) != 0 {
		t.Fatalf("expected the refusal before any other step, got %v", steps)
	}
	entries, readErr := os.ReadDir(work)
	if readErr != nil {
		t.Fatal(readErr)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if strings.Join(names, ",") != strings.Join(keep, ",") {
		t.Fatalf("expected the working directory to hold only %v, got %v", keep, names)
	}
}

func TestDestroyAllRefusesRelativeHypervStateDirBeforeDiscovery(t *testing.T) {
	for _, root := range []string{"state", `\VMs`, `C:VMs`} {
		t.Run(root, func(t *testing.T) {
			work, run, steps := destroyStateDirTestEnv(t)
			t.Setenv("DEV_ALCHEMY_VAGRANT_DIR", root)
			assertDestroyStateDirRefusal(t, run("destroy", "all", "--all-instances"), *steps, work)
		})
	}
}

func TestDestroyRefusesBlockedRelativeHypervStateDirWithHint(t *testing.T) {
	work, run, steps := destroyStateDirTestEnv(t)
	if err := os.WriteFile(filepath.Join(work, "occupied"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DEV_ALCHEMY_VAGRANT_DIR", filepath.Join("occupied", "child"))
	assertDestroyStateDirRefusal(t, run("destroy", "windows11", "--arch", "amd64"), *steps, work, "occupied")
	assertDestroyStateDirRefusal(t, run("destroy", "windows11", "--arch", "amd64", "--name", "dev1"), *steps, work, "occupied")
	assertDestroyStateDirRefusal(t, run("destroy", "all"), *steps, work, "occupied")
}

// A relative Hyper-V state dir is refused before the target combination is
// validated: the config table that validates the target would already
// initialize the managed directories, so only the state dir check can refuse
// a Windows destroy before anything runs. The same command with an absolute
// state dir reaches the validation and is refused there instead.
func TestDestroyRelativeStateDirRefusalPrecedesTargetValidation(t *testing.T) {
	// The command body initializes the cached directories; do that here from
	// the inherited environment, as other command tests do, so later tests do
	// not inherit this test's temporary directories.
	alchemy_build.GetDirectoriesInstance()
	work, run, steps := destroyStateDirTestEnv(t)
	t.Run("relative state dir", func(t *testing.T) {
		t.Setenv("DEV_ALCHEMY_VAGRANT_DIR", "state")
		err := run("destroy", "ubuntu", "--type", "laptop")
		assertDestroyStateDirRefusal(t, err, *steps, work)
	})
	t.Run("absolute state dir", func(t *testing.T) {
		t.Setenv("DEV_ALCHEMY_VAGRANT_DIR", filepath.Join(t.TempDir(), "vagrant"))
		*steps = nil
		err := run("destroy", "ubuntu", "--type", "laptop")
		if err == nil || !strings.Contains(err.Error(), "invalid combination") {
			t.Fatalf("expected the invalid combination to be reported, got %v", err)
		}
		if len(*steps) != 1 || (*steps)[0] != "managed dirs" {
			t.Fatalf("expected only the root hook before the validation, got %v", *steps)
		}
		if entries, err := os.ReadDir(work); err != nil || len(entries) != 0 {
			t.Fatalf("expected an untouched working directory, got %v %v", entries, err)
		}
	})
}

func TestDestroyAbsoluteHypervStateDirKeepsCommandOrder(t *testing.T) {
	// The command body initializes the cached directories; do that here from
	// the inherited environment, as other command tests do, so later tests do
	// not inherit this test's temporary directories.
	alchemy_build.GetDirectoriesInstance()
	work, run, steps := destroyStateDirTestEnv(t)
	t.Setenv("DEV_ALCHEMY_VAGRANT_DIR", filepath.Join(t.TempDir(), "vagrant"))
	if err := run("destroy", "all", "--all-instances"); err != nil {
		t.Fatal(err)
	}
	if len(*steps) < 3 || (*steps)[0] != "managed dirs" || (*steps)[1] != "discover" || !strings.HasPrefix((*steps)[2], "destroy ") {
		t.Fatalf("expected managed dirs, discovery and destroy in order, got %v", *steps)
	}
	if entries, err := os.ReadDir(work); err != nil || len(entries) != 0 {
		t.Fatalf("expected an untouched working directory, got %v %v", entries, err)
	}
}

// destroyStateDirTargets assumes Hyper-V is the only destroy engine on Windows.
func TestWindowsDestroyTargetsAreHypervOnly(t *testing.T) {
	found := 0
	for _, vm := range alchemy_build.AvailableVirtualMachineConfigsForHostOS(alchemy_build.HostOsWindows) {
		if !isDestroySupported(vm) {
			continue
		}
		found++
		if vm.VirtualizationEngine != alchemy_build.VirtualizationEngineHyperv {
			t.Errorf("destroy target %s/%s/%s uses %s; update the early state dir check", vm.OS, vm.UbuntuType, vm.Arch, vm.VirtualizationEngine)
		}
	}
	if found == 0 {
		t.Fatal("expected Windows Hyper-V destroy targets")
	}
}

func TestDestroyStateDirCheckIgnoresOtherHosts(t *testing.T) {
	work, run, steps := destroyStateDirTestEnv(t)
	destroyHostOs = func() alchemy_build.HostOsType { return alchemy_build.HostOsLinux }
	destroyHostVirtualMachineConfigs = func() []alchemy_build.VirtualMachineConfig { return nil }
	t.Setenv("DEV_ALCHEMY_VAGRANT_DIR", "state")
	if err := run("destroy", "all"); err != nil {
		t.Fatal(err)
	}
	if len(*steps) != 1 || (*steps)[0] != "managed dirs" {
		t.Fatalf("expected only the root hook, got %v", *steps)
	}
	if entries, err := os.ReadDir(work); err != nil || len(entries) != 0 {
		t.Fatalf("expected an untouched working directory, got %v %v", entries, err)
	}
}

// destroyPersistentPreRun calls rootCmd.PersistentPreRun by hand because Cobra
// only executes the nearest persistent hook. The command tree therefore runs
// the root hook exactly once for an accepted destroy target and for destroy
// list; a dropped call, or a switch to PersistentPreRunE or
// EnableTraverseRunHooks that would double it, is caught here.
func TestDestroyRootPersistentHookRunsExactlyOnce(t *testing.T) {
	// The command body initializes the cached directories; do that here from
	// the inherited environment, as other command tests do, so later tests do
	// not inherit this test's temporary directories.
	alchemy_build.GetDirectoriesInstance()
	_, run, steps := destroyStateDirTestEnv(t)
	t.Setenv("DEV_ALCHEMY_VAGRANT_DIR", filepath.Join(t.TempDir(), "vagrant"))
	oldInspector := inspectDestroyTarget
	t.Cleanup(func() { inspectDestroyTarget = oldInspector })
	inspectDestroyTarget = func(alchemy_build.VirtualMachineConfig) (alchemy_deploy.DestroyTargetState, error) {
		return alchemy_deploy.DestroyTargetState{}, nil
	}
	fakeGuestSecurity(t, "nat", true, false)
	for _, args := range [][]string{
		{"destroy", "windows11", "--arch", "amd64"},
		{"destroy", "all"},
		{"destroy", "list"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			*steps = nil
			if err := run(args...); err != nil {
				t.Fatal(err)
			}
			ran := 0
			for _, step := range *steps {
				if step == "managed dirs" {
					ran++
				}
			}
			if ran != 1 {
				t.Fatalf("root hook ran %d times for %v, steps %v", ran, args, *steps)
			}
		})
	}
}
