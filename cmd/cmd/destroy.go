package cmd

import (
	"fmt"
	"os"

	alchemy_build "github.com/csautter/dev-alchemy/pkg/build"
	alchemy_deploy "github.com/csautter/dev-alchemy/pkg/deploy"
	"github.com/spf13/cobra"
)

var runDestroyFunc = runDestroy

var inspectDestroyTarget = alchemy_deploy.InspectDestroyTarget

var destroyHostVirtualMachineConfigs = alchemy_build.AvailableVirtualMachineConfigsForCurrentHostOS

var destroyHostOs = alchemy_build.GetCurrentHostOs

func isDestroySupported(vm alchemy_build.VirtualMachineConfig) bool {
	return alchemy_deploy.SupportsDestroy(vm)
}

func availableDestroyVirtualMachines() []alchemy_build.VirtualMachineConfig {
	var supported []alchemy_build.VirtualMachineConfig
	for _, vm := range destroyHostVirtualMachineConfigs() {
		if isDestroySupported(vm) {
			supported = append(supported, vm)
		}
	}
	return supported
}

func printAvailableDestroyCombinations() error {
	vms := listingInstances(availableDestroyVirtualMachines())
	return printVirtualMachineCombinationTable(
		os.Stdout,
		fmt.Sprintf("Available destroy combinations for host OS: %s", alchemy_build.GetCurrentHostOs()),
		"No destroy combinations are available for the current host OS.",
		vms,
		[]string{"OS", "Type", "Arch", "State", "Destroy"},
		destroyListingRow,
	)
}

// destroyListingRow builds one row of `destroy list`. A target that exists but
// that destroy would refuse shows why in the Destroy column, with a note on
// stderr naming its owner, so the JSON document on stdout stays parseable.
func destroyListingRow(vm alchemy_build.VirtualMachineConfig) ([]string, error) {
	target, err := inspectDestroyTarget(vm)
	if err != nil {
		warnListingInspection("destroy", vm, err)
		return []string{vm.OS, displayVirtualMachineType(vm), vm.Arch, "unknown", "unknown"}, nil
	}

	state := "missing"
	destroyState := "already absent"
	if target.Exists {
		state = "exists"
		destroyState = "ready to destroy"
		if target.Blocked != "" {
			destroyState = target.Blocked
			fmt.Fprintf(os.Stderr, "note: %s\n", target.Note)
		}
	}

	return []string{vm.OS, displayVirtualMachineType(vm), vm.Arch, state, destroyState}, nil
}

var destroyCmd = &cobra.Command{
	Use:   "destroy <osname>",
	Short: "Destroy a VM previously created on your system",
	Long: `Destroys a VM previously created on your system.
Use "all" to destroy default VM instances for the current host OS.
Add --all-instances to include named instances.

Examples:
  sailwright destroy ubuntu --type server --arch amd64
  sailwright destroy macos --arch arm64
  sailwright destroy windows11 --arch arm64
  sailwright destroy all
`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := validateInstanceSelector(cmd, args); err != nil {
			return err
		}
		osName := args[0]

		osType = alchemy_build.TargetType(osName, osType)

		if osName == "all" {
			fmt.Println("🔧 Destroying all available VM configurations")
			vms, err := includeAllInstances(cmd, availableDestroyVirtualMachines())
			if err != nil {
				return err
			}
			for _, vm := range vms {
				fmt.Printf("➡️ Destroying VM for OS: %s, Type: %s, Architecture: %s\n", vm.OS, vm.UbuntuType, vm.Arch)
				if err := runDestroyFunc(vm); err != nil {
					return fmt.Errorf("failed destroying VM for OS=%s, type=%s, arch=%s: %w", vm.OS, vm.UbuntuType, vm.Arch, err)
				}
			}
			return nil
		}

		availableVirtualMachines := availableDestroyVirtualMachines()
		var selectedVM alchemy_build.VirtualMachineConfig
		valid := false
		for _, vm := range availableVirtualMachines {
			if vm.OS == osName && vm.UbuntuType == osType && vm.Arch == arch {
				selectedVM = vm
				selectedVM.Name = commandInstanceName(cmd)
				valid = true
				break
			}
		}
		if !valid {
			return fmt.Errorf("❌ invalid combination: OS=%s, Type=%s, Arch=%s", osName, osType, arch)
		}

		if err := alchemy_build.ValidateInstance(selectedVM); err != nil {
			return err
		}

		fmt.Printf("🔧 Destroying VM for OS: %s, Type: %s, Architecture: %s\n", osName, osType, arch)
		if err := runDestroyFunc(selectedVM); err != nil {
			return fmt.Errorf("failed destroying VM for OS=%s, type=%s, arch=%s: %w", osName, osType, arch, err)
		}

		return nil
	},
}

var destroyListCmd = &cobra.Command{
	Use:   "list",
	Short: "List available destroy combinations and destroy readiness",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return printAvailableDestroyCombinations()
	},
}

// destroyStateDirTargets describes the Hyper-V targets a destroy invocation
// selects. It does not use the VM config table, whose construction
// initializes the managed directories, and does not discover named
// instances. Hyper-V is the only engine with destroy support on Windows hosts.
func destroyStateDirTargets(cmd *cobra.Command, args []string) []alchemy_build.VirtualMachineConfig {
	if len(args) != 1 || destroyHostOs() != alchemy_build.HostOsWindows {
		return nil
	}
	vm := alchemy_build.VirtualMachineConfig{
		OS:                   "windows11",
		Arch:                 "amd64",
		HostOs:               alchemy_build.HostOsWindows,
		VirtualizationEngine: alchemy_build.VirtualizationEngineHyperv,
	}
	if args[0] != "all" {
		vm.OS = args[0]
		// Of the Hyper-V targets only ubuntu has types; TargetType would
		// build the config table.
		if vm.OS == "ubuntu" {
			vm.UbuntuType = osType
		}
		vm.Arch = arch
		vm.Name = commandInstanceName(cmd)
	}
	return []alchemy_build.VirtualMachineConfig{vm}
}

// destroyPersistentPreRun refuses a non-absolute Hyper-V Vagrant state dir
// before the root hook initializes managed directories, the operation lock
// runs and named instances are discovered. The refusal deliberately comes
// before the target validation of RunE: the config table that validates the
// combination already initializes the managed directories, so an invalid
// Windows target with a relative state dir reports the state dir problem
// first (TestDestroyRelativeStateDirRefusalPrecedesTargetValidation).
func destroyPersistentPreRun(cmd *cobra.Command, args []string) error {
	if cmd == destroyCmd {
		if err := alchemy_deploy.CheckHypervDestroyStateDir(destroyStateDirTargets(cmd, args)); err != nil {
			cmd.SilenceUsage = true
			return err
		}
	}
	if rootCmd.PersistentPreRun != nil {
		rootCmd.PersistentPreRun(cmd, args)
	}
	return nil
}

func runDestroy(vm alchemy_build.VirtualMachineConfig) error {
	if err := alchemy_deploy.RunDestroy(vm); err != nil {
		return err
	}
	return alchemy_deploy.RemoveInstanceRecord(vm)
}

func init() {
	rootCmd.AddCommand(destroyCmd)
	destroyCmd.PersistentPreRunE = destroyPersistentPreRun
	addInstanceFlag(destroyCmd)
	destroyCmd.Flags().Bool("all-instances", false, "Include named instances when stopping or destroying all VMs")
	destroyCmd.AddCommand(destroyListCmd)
	addListJSONFlag(destroyListCmd)

	destroyCmd.Flags().StringVarP(&arch, "arch", "a", "amd64", "Target architecture (e.g., amd64, arm64)")
	destroyCmd.Flags().StringVarP(&osType, "type", "t", "server", "Type of OS (e.g., server, desktop)")
}
