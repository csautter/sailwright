package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	alchemy_build "github.com/csautter/dev-alchemy/pkg/build"
	alchemy_deploy "github.com/csautter/dev-alchemy/pkg/deploy"
	"github.com/spf13/cobra"
)

func TestStartListKeepsFailedTarget(t *testing.T) {
	previousInspector, previousDiscovery, previousJSON := inspectStartTarget, discoverNamedInstances, listOutputJSON
	t.Cleanup(func() {
		inspectStartTarget, discoverNamedInstances, listOutputJSON = previousInspector, previousDiscovery, previousJSON
	})
	target := alchemy_build.VirtualMachineConfig{
		OS: "ubuntu", UbuntuType: "server", Arch: "arm64", Name: "retry-failed",
		HostOs: alchemy_build.HostOsDarwin, VirtualizationEngine: alchemy_build.VirtualizationEngineUtm,
	}
	healthy := target
	healthy.Name = "healthy"
	discoverNamedInstances = func([]alchemy_build.VirtualMachineConfig) ([]alchemy_build.VirtualMachineConfig, error) {
		return []alchemy_build.VirtualMachineConfig{target, healthy}, nil
	}
	inspectStartTarget = func(vm alchemy_build.VirtualMachineConfig) (alchemy_deploy.StartTargetState, error) {
		if vm.Name == target.Name {
			return alchemy_deploy.StartTargetState{}, errors.New("execution error: (-600)")
		}
		return alchemy_deploy.StartTargetState{Exists: true, Running: true, State: "running"}, nil
	}

	for _, format := range []string{"json", "table"} {
		t.Run(format, func(t *testing.T) {
			dir := t.TempDir()
			stdout, err := os.Create(filepath.Join(dir, "stdout"))
			if err != nil {
				t.Fatal(err)
			}
			defer stdout.Close()
			stderr, err := os.Create(filepath.Join(dir, "stderr"))
			if err != nil {
				t.Fatal(err)
			}
			defer stderr.Close()
			previousStdout, previousStderr := os.Stdout, os.Stderr
			defer func() { os.Stdout, os.Stderr = previousStdout, previousStderr }()
			os.Stdout, os.Stderr = stdout, stderr

			start := &cobra.Command{Use: "start"}
			list := &cobra.Command{Use: "list", RunE: startListCmd.RunE}
			addListJSONFlag(list)
			start.AddCommand(list)
			args := []string{"list"}
			if format == "json" {
				args = append(args, "--json")
			}
			start.SetArgs(args)
			if err := start.Execute(); err != nil {
				t.Fatal(err)
			}
			diagnostic, err := os.ReadFile(stderr.Name())
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(diagnostic), `warning: failed to inspect start target "retry-failed"`) ||
				!strings.Contains(string(diagnostic), "(-600)") {
				t.Fatalf("missing inspection warning in stderr: %s", diagnostic)
			}
			output, err := os.ReadFile(stdout.Name())
			if err != nil {
				t.Fatal(err)
			}
			if format == "json" {
				var listing vmListingJSON
				if err := json.Unmarshal(output, &listing); err != nil {
					t.Fatalf("stdout is not a JSON listing: %v\n%s", err, output)
				}
				states := map[string]string{}
				for _, vm := range listing.Targets {
					states[vm.Name] = vm.Fields["state"]
				}
				if listing.SchemaVersion != vmListingSchemaVersion || states[target.Name] != "unknown" || states[healthy.Name] != "running" {
					t.Fatalf("unexpected listing: %s", output)
				}
				return
			}
			for _, line := range strings.Split(string(output), "\n") {
				if strings.Contains(line, target.Name) && strings.Contains(line, "unknown") &&
					strings.Contains(string(output), healthy.Name) && !strings.Contains(string(output), "(-600)") {
					return
				}
			}
			t.Fatalf("unexpected table: %s", output)
		})
	}
}

func TestRunStartReturnsErrorForUnsupportedEngine(t *testing.T) {
	vm := alchemy_build.VirtualMachineConfig{
		OS:                   "windows11",
		Arch:                 "amd64",
		VirtualizationEngine: alchemy_build.VirtualizationEngineVirtualBox,
	}

	err := runStart(vm)
	if err == nil {
		t.Fatal("expected error for unsupported start configuration")
	}
	if !strings.Contains(err.Error(), string(alchemy_build.VirtualizationEngineVirtualBox)) {
		t.Fatalf("expected error to mention engine %q, got %q", vm.VirtualizationEngine, err.Error())
	}
}

func TestIsStartSupported(t *testing.T) {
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
				UbuntuType:           "server",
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
		if got := isStartSupported(tt.vm); got != tt.want {
			t.Fatalf("%s: expected %v, got %v", tt.name, tt.want, got)
		}
	}
}

func TestAvailableStartVirtualMachinesOnlyReturnsSupportedConfigs(t *testing.T) {
	for _, vm := range availableStartVirtualMachines() {
		if !isStartSupported(vm) {
			t.Fatalf("expected only supported start configs, got engine %q", vm.VirtualizationEngine)
		}
	}
}

func TestAvailableStartVirtualMachinesMarksLinuxCrossArchitectureTargetsUnstable(t *testing.T) {
	withCurrentHostArchitecture(t, "amd64")

	vms := availableStartVirtualMachinesForHostOS(alchemy_build.HostOsLinux)
	requireVMStatus(t, vms, "server", "amd64", "stable")
	requireVMStatus(t, vms, "server", "arm64", "unstable")
	requireOnlyArch(t, defaultStartVirtualMachinesForHostOS(alchemy_build.HostOsLinux), "amd64")
}

func TestAvailableStartVirtualMachinesMarksLinuxCrossArchitectureTargetsUnstableOnArm64(t *testing.T) {
	withCurrentHostArchitecture(t, "arm64")

	vms := availableStartVirtualMachinesForHostOS(alchemy_build.HostOsLinux)
	requireVMStatus(t, vms, "desktop", "arm64", "stable")
	requireVMStatus(t, vms, "desktop", "amd64", "unstable")
	requireOnlyArch(t, defaultStartVirtualMachinesForHostOS(alchemy_build.HostOsLinux), "arm64")
}

func TestPrintAvailableStartCombinationsIncludesStartReadiness(t *testing.T) {
	previousInspector := inspectStartTarget
	t.Cleanup(func() {
		inspectStartTarget = previousInspector
	})

	inspectStartTarget = func(vm alchemy_build.VirtualMachineConfig) (alchemy_deploy.StartTargetState, error) {
		switch vm.OS {
		case "macos":
			return alchemy_deploy.StartTargetState{Exists: true, Running: true, State: "running"}, nil
		case "ubuntu":
			return alchemy_deploy.StartTargetState{Exists: true, State: "stopped"}, nil
		default:
			return alchemy_deploy.StartTargetState{State: "missing"}, nil
		}
	}

	var buf bytes.Buffer
	err := printVirtualMachineCombinationTable(
		&buf,
		"Available start combinations for host OS: darwin",
		"No start combinations are available for the current host OS.",
		[]alchemy_build.VirtualMachineConfig{
			{
				OS:                   "macos",
				Arch:                 "arm64",
				HostOs:               alchemy_build.HostOsDarwin,
				VirtualizationEngine: alchemy_build.VirtualizationEngineTart,
			},
			{
				OS:                   "ubuntu",
				UbuntuType:           "server",
				Arch:                 "arm64",
				HostOs:               alchemy_build.HostOsDarwin,
				VirtualizationEngine: alchemy_build.VirtualizationEngineUtm,
			},
			{
				OS:                   "windows11",
				Arch:                 "amd64",
				HostOs:               alchemy_build.HostOsDarwin,
				VirtualizationEngine: alchemy_build.VirtualizationEngineUtm,
			},
		},
		[]string{"OS", "Type", "Arch", "State", "Start"},
		func(vm alchemy_build.VirtualMachineConfig) ([]string, error) {
			state, err := inspectStartTarget(vm)
			if err != nil {
				return nil, err
			}

			startState := "ready to start"
			displayState := state.State
			switch {
			case !state.Exists:
				displayState = "missing"
				startState = "create required"
			case state.Running:
				startState = "already running"
			case displayState == "":
				displayState = "stopped"
			}

			return []string{vm.OS, displayVirtualMachineType(vm), vm.Arch, displayState, startState}, nil
		},
	)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "State") || !strings.Contains(output, "Start") {
		t.Fatalf("expected start readiness headers, got %q", output)
	}
	if !strings.Contains(output, "macos") || !strings.Contains(output, "running") || !strings.Contains(output, "already running") {
		t.Fatalf("expected running macos start target row, got %q", output)
	}
	if !strings.Contains(output, "ubuntu") || !strings.Contains(output, "ready to start") {
		t.Fatalf("expected stopped ubuntu start target row, got %q", output)
	}
	if !strings.Contains(output, "windows11") || !strings.Contains(output, "create required") {
		t.Fatalf("expected missing windows start target row, got %q", output)
	}
}
