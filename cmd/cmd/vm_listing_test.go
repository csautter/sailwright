package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	alchemy_build "github.com/csautter/dev-alchemy/pkg/build"
	alchemy_deploy "github.com/csautter/dev-alchemy/pkg/deploy"
	"github.com/spf13/cobra"
)

func TestLifecycleListsKeepFailedTarget(t *testing.T) {
	fakeGuestSecurity(t, "nat", true, false)
	previousStart, previousStop, previousDestroy := inspectStartTarget, inspectStopTarget, inspectDestroyTarget
	previousDiscovery, previousJSON := discoverNamedInstances, listOutputJSON
	t.Cleanup(func() {
		inspectStartTarget, inspectStopTarget, inspectDestroyTarget = previousStart, previousStop, previousDestroy
		discoverNamedInstances, listOutputJSON = previousDiscovery, previousJSON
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
	inspectionError := errors.New("execution error: (-600)")
	inspect := func(vm alchemy_build.VirtualMachineConfig) (alchemy_deploy.VirtualMachineState, error) {
		if vm.Name == target.Name {
			return alchemy_deploy.VirtualMachineState{}, inspectionError
		}
		return alchemy_deploy.VirtualMachineState{Exists: true, Running: true, State: "running"}, nil
	}
	inspectStartTarget, inspectStopTarget = inspect, inspect
	inspectDestroyTarget = func(vm alchemy_build.VirtualMachineConfig) (alchemy_deploy.DestroyTargetState, error) {
		state, err := inspect(vm)
		return alchemy_deploy.DestroyTargetState{Exists: state.Exists}, err
	}

	for _, tc := range []struct {
		name      string
		list      *cobra.Command
		state     string
		readiness string
	}{
		{"start", startListCmd, "running", "already running"},
		{"stop", stopListCmd, "running", "ready to stop"},
		{"destroy", destroyListCmd, "exists", "ready to destroy"},
	} {
		for _, format := range []string{"json", "table"} {
			t.Run(tc.name+"/"+format, func(t *testing.T) {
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

				parent := &cobra.Command{Use: tc.name}
				list := &cobra.Command{Use: tc.list.Use, Args: tc.list.Args, RunE: tc.list.RunE}
				addListJSONFlag(list)
				parent.AddCommand(list)
				args := []string{"list"}
				if format == "json" {
					args = append(args, "--json")
				}
				parent.SetArgs(args)
				if err := parent.Execute(); err != nil {
					t.Fatalf("list returned an error: %v", err)
				}
				diagnostic, err := os.ReadFile(stderr.Name())
				if err != nil {
					t.Fatal(err)
				}
				warning := fmt.Sprintf("warning: failed to inspect %s target %q", tc.name, target.Name)
				if !strings.Contains(string(diagnostic), warning) || !strings.Contains(string(diagnostic), inspectionError.Error()) {
					t.Fatalf("missing inspection warning in stderr: %s", diagnostic)
				}
				output, err := os.ReadFile(stdout.Name())
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(output), inspectionError.Error()) {
					t.Fatalf("inspection warning appeared in stdout: %s", output)
				}
				if format == "json" {
					var listing vmListingJSON
					if err := json.Unmarshal(output, &listing); err != nil {
						t.Fatalf("stdout is not a JSON listing: %v\n%s", err, output)
					}
					fields := map[string]map[string]string{}
					for _, vm := range listing.Targets {
						fields[vm.Name] = vm.Fields
					}
					failedFields, healthyFields := fields[target.Name], fields[healthy.Name]
					if listing.SchemaVersion != vmListingSchemaVersion || failedFields["state"] != "unknown" || failedFields[tc.name] != "unknown" ||
						healthyFields["state"] != tc.state || healthyFields[tc.name] != tc.readiness {
						t.Fatalf("unexpected listing: %s", output)
					}
					return
				}
				lines := strings.Split(string(output), "\n")
				for i, line := range lines {
					lines[i] = strings.Join(strings.Fields(line), " ")
				}
				table := strings.Join(lines, "\n")
				if !strings.Contains(table, " unknown unknown "+target.Name+" ") ||
					!strings.Contains(table, " "+tc.state+" "+tc.readiness+" "+healthy.Name+" ") {
					t.Fatalf("unexpected table: %s", output)
				}
			})
		}
	}
}

func TestPrintVirtualMachineCombinationTableGroupsBySortedEngine(t *testing.T) {
	vms := []alchemy_build.VirtualMachineConfig{
		{
			OS:                   "windows11",
			Arch:                 "amd64",
			VirtualizationEngine: alchemy_build.VirtualizationEngineVirtualBox,
		},
		{
			OS:                   "ubuntu",
			Arch:                 "amd64",
			UbuntuType:           "server",
			VirtualizationEngine: alchemy_build.VirtualizationEngineHyperv,
		},
		{
			OS:                   "windows11",
			Arch:                 "arm64",
			VirtualizationEngine: alchemy_build.VirtualizationEngineHyperv,
		},
	}

	var buf bytes.Buffer
	err := printVirtualMachineCombinationTable(
		&buf,
		"Available test combinations for host OS: windows",
		"No test combinations are available for the current host OS.",
		vms,
		[]string{"OS", "Type", "Arch"},
		func(vm alchemy_build.VirtualMachineConfig) ([]string, error) {
			return []string{vm.OS, displayVirtualMachineType(vm), vm.Arch}, nil
		},
	)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "Available test combinations for host OS: windows") {
		t.Fatalf("expected title in output, got %q", output)
	}

	hypervIndex := strings.Index(output, "Virtualization engine: hyperv")
	virtualboxIndex := strings.Index(output, "Virtualization engine: virtualbox (unstable)")
	if hypervIndex == -1 || virtualboxIndex == -1 {
		t.Fatalf("expected both virtualization engines in output, got %q", output)
	}
	if hypervIndex > virtualboxIndex {
		t.Fatalf("expected sorted engine sections, got %q", output)
	}

	headerCount := 0
	for _, line := range strings.Split(output, "\n") {
		if strings.HasPrefix(line, "OS") && strings.Contains(line, "Type") && strings.Contains(line, "Arch") {
			headerCount++
		}
	}
	if headerCount != 2 {
		t.Fatalf("expected headers for each engine section, got %q", output)
	}
	if !strings.Contains(output, "ubuntu     server  amd64") {
		t.Fatalf("expected ubuntu row in output, got %q", output)
	}
	if !strings.Contains(output, "windows11  -       arm64") {
		t.Fatalf("expected windows row with fallback type in output, got %q", output)
	}
}

func TestPrintVirtualMachineCombinationTableWritesEmptyMessage(t *testing.T) {
	var buf bytes.Buffer
	err := printVirtualMachineCombinationTable(
		&buf,
		"Available test combinations for host OS: windows",
		"No test combinations are available for the current host OS.",
		nil,
		[]string{"OS", "Type", "Arch"},
		func(vm alchemy_build.VirtualMachineConfig) ([]string, error) {
			return []string{vm.OS, displayVirtualMachineType(vm), vm.Arch}, nil
		},
	)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "No test combinations are available for the current host OS.") {
		t.Fatalf("expected empty message in output, got %q", output)
	}
}

func TestPrintVirtualMachineCombinationTableReturnsRowBuilderError(t *testing.T) {
	wantErr := errors.New("row failed")

	err := printVirtualMachineCombinationTable(
		&bytes.Buffer{},
		"Available test combinations for host OS: windows",
		"No test combinations are available for the current host OS.",
		[]alchemy_build.VirtualMachineConfig{
			{
				OS:                   "windows11",
				Arch:                 "amd64",
				VirtualizationEngine: alchemy_build.VirtualizationEngineHyperv,
			},
		},
		[]string{"OS", "Type", "Arch"},
		func(vm alchemy_build.VirtualMachineConfig) ([]string, error) {
			return nil, wantErr
		},
	)
	if !errors.Is(err, wantErr) {
		t.Fatalf("expected error %v, got %v", wantErr, err)
	}
}

func TestPrintVirtualMachineCombinationTableWritesJSON(t *testing.T) {
	previous := listOutputJSON
	t.Cleanup(func() { listOutputJSON = previous })
	listOutputJSON = true

	vms := []alchemy_build.VirtualMachineConfig{
		{OS: "ubuntu", UbuntuType: "server", Arch: "amd64", VirtualizationEngine: alchemy_build.VirtualizationEngineQemu},
		{OS: "local", Arch: "-", VirtualizationEngine: "local"},
	}

	var buf bytes.Buffer
	err := printVirtualMachineCombinationTable(
		&buf,
		"Available test combinations for host OS: linux",
		"No test combinations are available for the current host OS.",
		vms,
		[]string{"OS", "Type", "Arch", "Status", "Create State"},
		func(vm alchemy_build.VirtualMachineConfig) ([]string, error) {
			return []string{vm.OS, displayVirtualMachineType(vm), vm.Arch, "stable", "ready"}, nil
		},
	)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	output := buf.String()
	if strings.Count(output, "\n") != 1 {
		t.Fatalf("expected a single JSON line, got %q", output)
	}

	var listing vmListingJSON
	if err := json.Unmarshal([]byte(output), &listing); err != nil {
		t.Fatalf("expected valid JSON, got %v: %q", err, output)
	}
	if listing.SchemaVersion != vmListingSchemaVersion || len(listing.Targets) != 2 {
		t.Fatalf("unexpected listing %+v", listing)
	}

	ubuntu := listing.Targets[0]
	if ubuntu.OS != "ubuntu" || ubuntu.Type != "server" || ubuntu.Arch != "amd64" || ubuntu.Engine != "qemu" {
		t.Fatalf("unexpected ubuntu target %+v", ubuntu)
	}
	if ubuntu.Fields["status"] != "stable" || ubuntu.Fields["create_state"] != "ready" {
		t.Fatalf("unexpected ubuntu fields %+v", ubuntu.Fields)
	}
	if _, ok := ubuntu.Fields["os"]; ok {
		t.Fatalf("identity columns must not be repeated in fields: %+v", ubuntu.Fields)
	}
	if ubuntu.Address != nil {
		t.Fatalf("address is reserved and must be null, got %v", *ubuntu.Address)
	}

	local := listing.Targets[1]
	if local.Arch != "" || local.Type != "" {
		t.Fatalf("expected placeholder arch/type to be empty, got %+v", local)
	}
}

func TestPrintVirtualMachineCombinationTableWritesEmptyJSONTargets(t *testing.T) {
	previous := listOutputJSON
	t.Cleanup(func() { listOutputJSON = previous })
	listOutputJSON = true

	var buf bytes.Buffer
	err := printVirtualMachineCombinationTable(&buf, "title", "empty", nil, []string{"OS"}, nil)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if strings.TrimSpace(buf.String()) != `{"schema_version":2,"targets":[]}` {
		t.Fatalf("unexpected output %q", buf.String())
	}
}

func TestListSubcommandsExposeJSONFlag(t *testing.T) {
	for _, command := range []*cobra.Command{
		buildListCmd, createListCmd, startListCmd, stopListCmd, destroyListCmd, provisionListCmd, pushListCmd, pullListCmd,
	} {
		if command.Flags().Lookup("json") == nil {
			t.Fatalf("expected --json flag on %q", command.CommandPath())
		}
	}
}

func TestListingCarriesEachInstanceName(t *testing.T) {
	vms := []alchemy_build.VirtualMachineConfig{{OS: "ubuntu", UbuntuType: "server", Arch: "amd64"}, {OS: "ubuntu", UbuntuType: "server", Arch: "amd64", Name: "work"}}
	row := func(vm alchemy_build.VirtualMachineConfig) ([]string, error) {
		return []string{vm.OS, vm.UbuntuType, vm.Arch}, nil
	}
	inspect := func(alchemy_build.VirtualMachineConfig) (alchemy_deploy.NetworkMode, string, bool, error) {
		return alchemy_deploy.NetworkMode{Mode: "nat"}, "user", true, nil
	}
	var out bytes.Buffer
	if err := writeVirtualMachineCombinationJSON(&out, vms, []string{"OS", "Type", "Arch"}, row, inspect); err != nil {
		t.Fatal(err)
	}
	var listing vmListingJSON
	if err := json.Unmarshal(out.Bytes(), &listing); err != nil {
		t.Fatal(err)
	}
	if listing.SchemaVersion != 2 || len(listing.Targets) != 2 || listing.Targets[0].Name != "" || listing.Targets[1].Name != "work" {
		t.Fatalf("%+v", listing)
	}
	out.Reset()
	if err := writeVirtualMachineTable(&out, []string{"OS", "Type", "Arch"}, vms, row, inspect); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Name", "NET", "CREDS", "default", "work"} {
		if !strings.Contains(out.String(), want) {
			t.Fatal(out.String())
		}
	}
}
