package cmd

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"strings"
	"sync"

	alchemy_build "github.com/csautter/dev-alchemy/pkg/build"

	"github.com/spf13/cobra"
)

// BuildRunner is a function that executes a single VM build.
// It receives a context that is cancelled when the process is interrupted (SIGINT/SIGTERM).
// Implementations should honour ctx.Done() so they can abort early.
type buildRunner func(ctx context.Context, vm alchemy_build.VirtualMachineConfig) error

var inspectBuildArtifactExists = alchemy_build.BuildArtifactsExistQuiet
var inspectBuildArtifactState = alchemy_build.BuildArtifactState
var runBuildFunc buildRunner = runBuild

func isBuildSupported(vm alchemy_build.VirtualMachineConfig) bool {
	switch vm.HostOs {
	case alchemy_build.HostOsDarwin:
		// Tart VMs are pulled from OCI registries via `tart clone`; local packer builds are not applicable.
		return vm.VirtualizationEngine == alchemy_build.VirtualizationEngineUtm &&
			(vm.OS == "ubuntu" || vm.OS == "windows11")
	case alchemy_build.HostOsWindows:
		switch vm.VirtualizationEngine {
		case alchemy_build.VirtualizationEngineHyperv:
			return vm.OS == "ubuntu" || vm.OS == "windows11"
		case alchemy_build.VirtualizationEngineVirtualBox:
			return vm.OS == "windows11"
		default:
			return false
		}
	case alchemy_build.HostOsLinux:
		return vm.VirtualizationEngine == alchemy_build.VirtualizationEngineQemu &&
			(vm.OS == "ubuntu" || vm.OS == "windows11")
	default:
		return false
	}
}

func isBuildIncludedByDefault(vm alchemy_build.VirtualMachineConfig) bool {
	return isBuildSupported(vm) && !alchemy_build.IsVirtualizationEngineUnstable(vm.VirtualizationEngine)
}

func availableBuildVirtualMachines() []alchemy_build.VirtualMachineConfig {
	var supported []alchemy_build.VirtualMachineConfig
	for _, vm := range alchemy_build.AvailableVirtualMachineConfigsForCurrentHostOS() {
		if isBuildSupported(vm) {
			supported = append(supported, vm)
		}
	}
	return supported
}

func defaultBuildVirtualMachines() []alchemy_build.VirtualMachineConfig {
	var supported []alchemy_build.VirtualMachineConfig
	for _, vm := range alchemy_build.AvailableVirtualMachineConfigsForCurrentHostOS() {
		if isBuildIncludedByDefault(vm) {
			supported = append(supported, vm)
		}
	}
	return supported
}

func displayBuildEngines(vms []alchemy_build.VirtualMachineConfig) string {
	engines := alchemy_build.VirtualizationEnginesForVirtualMachineConfigs(vms)
	engineNames := make([]string, 0, len(engines))
	for _, engine := range engines {
		engineNames = append(engineNames, alchemy_build.DisplayVirtualizationEngine(engine))
	}
	return strings.Join(engineNames, ", ")
}

func filterBuildVirtualMachinesByEngine(vms []alchemy_build.VirtualMachineConfig, engine string) ([]alchemy_build.VirtualMachineConfig, error) {
	if engine == "" {
		return vms, nil
	}

	requestedEngine := alchemy_build.VirtualizationEngine(strings.ToLower(engine))
	var filtered []alchemy_build.VirtualMachineConfig
	for _, vm := range vms {
		if vm.VirtualizationEngine == requestedEngine {
			filtered = append(filtered, vm)
		}
	}

	if len(filtered) == 0 {
		return nil, fmt.Errorf(
			"invalid virtualization engine %q for host OS %s; supported engines: %s",
			engine,
			alchemy_build.GetCurrentHostOs(),
			displayBuildEngines(vms),
		)
	}

	return filtered, nil
}

func resolveBuildVirtualMachine(vms []alchemy_build.VirtualMachineConfig, osName string, osType string, arch string, engine string) (alchemy_build.VirtualMachineConfig, error) {
	var matches []alchemy_build.VirtualMachineConfig
	for _, vm := range vms {
		if vm.OS == osName && vm.UbuntuType == osType && vm.Arch == arch {
			matches = append(matches, vm)
		}
	}

	if len(matches) == 0 {
		return alchemy_build.VirtualMachineConfig{}, fmt.Errorf("invalid combination: OS=%s, Type=%s, Arch=%s", osName, osType, arch)
	}

	if engine == "" {
		if len(matches) > 1 {
			return alchemy_build.VirtualMachineConfig{}, fmt.Errorf(
				"multiple build targets match OS=%s, Type=%s, Arch=%s; specify --engine (%s)",
				osName,
				osType,
				arch,
				displayBuildEngines(matches),
			)
		}
		return matches[0], nil
	}

	requestedEngine := alchemy_build.VirtualizationEngine(strings.ToLower(engine))
	for _, vm := range matches {
		if vm.VirtualizationEngine == requestedEngine {
			return vm, nil
		}
	}

	return alchemy_build.VirtualMachineConfig{}, fmt.Errorf(
		"invalid virtualization engine %q for OS=%s, Type=%s, Arch=%s; available engines: %s",
		engine,
		osName,
		osType,
		arch,
		displayBuildEngines(matches),
	)
}

// runParallelBuilds launches up to parallelism concurrent builds for the provided VMs.
// A failing build does NOT stop the remaining ones — all errors are collected and returned.
// When ctx is cancelled (e.g. on SIGINT) no new goroutines are started; already-running
// builds will be interrupted if their buildRunner honours the context.
func runParallelBuilds(ctx context.Context, vms []alchemy_build.VirtualMachineConfig, parallelism int, runner buildRunner) []error {
	var mu sync.Mutex
	var errs []error
	var wg sync.WaitGroup
	sem := make(chan struct{}, parallelism)

	for _, vm := range vms {
		if ctx.Err() != nil {
			// select below picks randomly when a slot is free and ctx is done as well.
			mu.Lock()
			errs = append(errs, fmt.Errorf("build cancelled before starting %s/%s/%s/%s: %w", vm.OS, vm.UbuntuType, vm.Arch, vm.VirtualizationEngine, context.Cause(ctx)))
			mu.Unlock()
			continue
		}
		// Acquire a semaphore slot OR bail out if the context is cancelled while waiting.
		// Without this select the loop would deadlock when ctx is cancelled while the
		// semaphore channel is full (i.e. all parallel slots are occupied).
		select {
		case sem <- struct{}{}:
			// acquired a slot, proceed
		case <-ctx.Done():
			mu.Lock()
			errs = append(errs, fmt.Errorf("build cancelled before starting %s/%s/%s/%s: %w", vm.OS, vm.UbuntuType, vm.Arch, vm.VirtualizationEngine, context.Cause(ctx)))
			mu.Unlock()
			continue
		}

		wg.Add(1)
		go func(vm alchemy_build.VirtualMachineConfig) {
			defer wg.Done()
			defer func() { <-sem }()

			fmt.Printf("➡️ Building VM for OS: %s, Type: %s, Architecture: %s, Engine: %s\n", vm.OS, vm.UbuntuType, vm.Arch, alchemy_build.DisplayVirtualizationEngine(vm.VirtualizationEngine))
			if err := runner(ctx, vm); err != nil {
				mu.Lock()
				errs = append(errs, fmt.Errorf("%s/%s/%s/%s: %w", vm.OS, vm.UbuntuType, vm.Arch, vm.VirtualizationEngine, err))
				mu.Unlock()
				fmt.Printf("❌ Build failed for OS: %s, Type: %s, Architecture: %s, Engine: %s — %v\n", vm.OS, vm.UbuntuType, vm.Arch, alchemy_build.DisplayVirtualizationEngine(vm.VirtualizationEngine), err)
			} else {
				fmt.Printf("✅ Build succeeded for OS: %s, Type: %s, Architecture: %s, Engine: %s\n", vm.OS, vm.UbuntuType, vm.Arch, alchemy_build.DisplayVirtualizationEngine(vm.VirtualizationEngine))
			}
		}(vm)
	}

	wg.Wait()
	return errs
}

func runBuild(ctx context.Context, vm alchemy_build.VirtualMachineConfig) error {
	switch vm.HostOs {
	case alchemy_build.HostOsDarwin:
		switch vm.VirtualizationEngine {
		case alchemy_build.VirtualizationEngineUtm:
			if vm.OS == "ubuntu" {
				return alchemy_build.RunQemuUbuntuBuildOnMacOS(ctx, vm)
			}
			if vm.OS == "windows11" {
				return alchemy_build.RunQemuWindowsBuildOnMacOS(ctx, vm)
			}
		}
	case alchemy_build.HostOsWindows:
		switch vm.VirtualizationEngine {
		case alchemy_build.VirtualizationEngineHyperv:
			if vm.OS == "windows11" {
				return alchemy_build.RunHypervWindowsBuildOnWindows(ctx, vm)
			}
			if vm.OS == "ubuntu" {
				return alchemy_build.RunHypervUbuntuBuildOnWindows(ctx, vm)
			}
		case alchemy_build.VirtualizationEngineVirtualBox:
			if vm.OS == "windows11" {
				return alchemy_build.RunVirtualBoxWindowsBuildOnWindows(ctx, vm)
			}
		}
	case alchemy_build.HostOsLinux:
		switch vm.VirtualizationEngine {
		case alchemy_build.VirtualizationEngineQemu:
			if vm.OS == "ubuntu" {
				return alchemy_build.RunQemuUbuntuBuildOnLinux(ctx, vm)
			}
			if vm.OS == "windows11" {
				return alchemy_build.RunQemuWindowsBuildOnLinux(ctx, vm)
			}
		}
	}

	return fmt.Errorf(
		"build is not implemented for OS=%s type=%s arch=%s host_os=%s virtualization_engine=%s",
		vm.OS,
		vm.UbuntuType,
		vm.Arch,
		vm.HostOs,
		vm.VirtualizationEngine,
	)
}

// buildArtifactState returns exists, unverified (no completion marker, e.g. built by
// an older version), incomplete (interrupted or failed build) or missing.
func buildArtifactState(vm alchemy_build.VirtualMachineConfig) (string, error) {
	state, err := inspectBuildArtifactState(vm)
	if err != nil {
		return "", fmt.Errorf("failed to check build artifacts for OS=%s, type=%s, arch=%s: %w", vm.OS, vm.UbuntuType, vm.Arch, err)
	}
	return string(state), nil
}

func buildListRow(vm alchemy_build.VirtualMachineConfig) ([]string, error) {
	artifactState, err := buildArtifactState(vm)
	if err != nil {
		return nil, err
	}
	return []string{vm.OS, displayVirtualMachineType(vm), vm.Arch, artifactState}, nil
}

var (
	arch         string
	parallel     int
	headless     bool
	noCache      bool
	buildVerbose bool
	buildEngine  string
	// installSource selects the Ubuntu install source of a QEMU build. Unset
	// (the flag not changed) means the host-dependent default.
	installSource string
	// legacyBuildDefaults restores the build defaults from before the Linux QEMU
	// Ubuntu defaults; see alchemy_build.LegacyBuildDefaultsEnvVar.
	legacyBuildDefaults bool
)

// applyBuildDefaults sets the options of the build command that decide the
// defaults on vm and resolves its install source: an explicit --install-source
// wins, otherwise the host-dependent default applies (see
// alchemy_build.ResolveInstallSource).
func applyBuildDefaults(vm alchemy_build.VirtualMachineConfig, explicitInstallSource bool) alchemy_build.VirtualMachineConfig {
	vm.LegacyBuildDefaults = legacyBuildDefaults
	if explicitInstallSource && alchemy_build.NormalizedInstallSource(installSource) != alchemy_build.InstallSourceInstaller {
		vm.InstallSource = installSource
	}
	vm.InstallSource = alchemy_build.ResolveInstallSource(vm, explicitInstallSource)
	return vm
}

func printAvailableBuildCombinations() error {
	vms := availableBuildVirtualMachines()
	engines := alchemy_build.VirtualizationEnginesForVirtualMachineConfigs(vms)

	if err := printVirtualMachineCombinationTable(
		os.Stdout,
		fmt.Sprintf("Available build combinations for host OS: %s", alchemy_build.GetCurrentHostOs()),
		"No build combinations are available for the current host OS.",
		vms,
		[]string{"OS", "Type", "Arch", "Build"},
		buildListRow,
	); err != nil {
		return err
	}

	if len(engines) > 1 && !listOutputJSON {
		fmt.Printf("\nCurrent host supports multiple virtualization engines: %s\n", displayBuildEngines(vms))
	}

	return nil
}

// buildCmd represents the build command
var buildCmd = &cobra.Command{
	Use:   "build <osname>",
	Short: "Build the VM for the given operating system",
	Long: `Builds the VM for a specified operating system.
You can specify the OS name, type, and architecture.
Use "all" to build all stable VM configurations for the current host OS.

On Linux hosts, Ubuntu builds with QEMU use the fastest validated defaults:
the server type builds from the cloud image, and both types set validated
Packer performance switches (each PKR_VAR_perf_* you export overrides its
default). --install-source installer keeps the installer for the server type;
--install-source cloudimg builds the desktop type from the cloud image too
(opt-in, Linux hosts only); --legacy-defaults or
SAILWRIGHT_LEGACY_BUILD_DEFAULTS=1 restores all old defaults. macOS and Windows
hosts keep the installer and the template defaults.

Interactive installer builds of Ubuntu on Linux and macOS offer to pull the
image published at ghcr.io/csautter/ubuntu-24 instead of building locally
(default: no). Pass --no-prebuilt or set SAILWRIGHT_NO_PREBUILT_OFFER=1 to skip
the offer. Cloud image builds, the Linux server default, always build locally.

Example:
  sailwright build ubuntu --type server --arch amd64
  sailwright build ubuntu --type server --install-source installer
  sailwright build ubuntu --type desktop --install-source cloudimg
  sailwright build ubuntu --type server --legacy-defaults
  sailwright build windows11 --arch arm64
  sailwright build windows11 --arch amd64 --engine hyperv
  sailwright build windows11 --arch amd64 --engine virtualbox
  sailwright build all
  sailwright build all --parallel 4
`,
	Args: cobra.ExactArgs(1), // Enforce exactly one positional argument
	RunE: func(cmd *cobra.Command, args []string) error {
		osName := args[0]

		osType = alchemy_build.TargetType(osName, osType)

		explicitInstallSource := cmd.Flags().Changed("install-source")
		// The default install source applies to "all" per target; only an explicit
		// cloud image needs a single target.
		if osName == "all" && explicitInstallSource && alchemy_build.NormalizedInstallSource(installSource) != alchemy_build.InstallSourceInstaller {
			return fmt.Errorf("❌ --install-source %s needs a single target, e.g. sailwright build ubuntu --type server", installSource)
		}

		if osName == "all" {
			buildableVirtualMachines := availableBuildVirtualMachines()
			if buildEngine == "" {
				buildableVirtualMachines = defaultBuildVirtualMachines()
			}

			available_virtual_machines, err := filterBuildVirtualMachinesByEngine(buildableVirtualMachines, buildEngine)
			if err != nil {
				return fmt.Errorf("❌ %w", err)
			}
			fmt.Printf("🔧 Building all available stable VM configurations with %d parallel builds\n", parallel)
			for i := range available_virtual_machines {
				available_virtual_machines[i].NoCache = noCache
				available_virtual_machines[i].Verbose = buildVerbose
				// Only a single build at a time may own the terminal (for sudo prompts);
				// parallel builds run without it so that Ctrl+C reaches sailwright.
				available_virtual_machines[i].DetachedFromTerminal = parallel > 1
				available_virtual_machines[i].Headless = headless
				available_virtual_machines[i] = applyBuildDefaults(available_virtual_machines[i], explicitInstallSource)
			}

			ctx, stopInterruptHandling := alchemy_build.HandleInterrupts(buildCommandContext(cmd))
			defer stopInterruptHandling()

			runner := func(ctx context.Context, vm alchemy_build.VirtualMachineConfig) error {
				if err := ctx.Err(); err != nil {
					return context.Cause(ctx)
				}
				return runBuildFunc(ctx, vm)
			}

			errs := runParallelBuilds(ctx, available_virtual_machines, parallel, runner)
			if len(errs) > 0 {
				fmt.Printf("❌ %d build(s) failed:\n", len(errs))
				for _, e := range errs {
					fmt.Printf("  - %v\n", e)
				}
				return fmt.Errorf("❌ %d build(s) failed", len(errs))
			}
			fmt.Printf("✅ All builds completed successfully\n")
			return nil
		}

		available_virtual_machines := availableBuildVirtualMachines()
		VirtualMachineConfig, err := resolveBuildVirtualMachine(available_virtual_machines, osName, osType, arch, buildEngine)
		if err != nil {
			return fmt.Errorf("❌ %w", err)
		}
		VirtualMachineConfig.NoCache = noCache
		VirtualMachineConfig.Verbose = buildVerbose
		VirtualMachineConfig = applyBuildDefaults(VirtualMachineConfig, explicitInstallSource)
		if err := alchemy_build.ValidateInstallSource(VirtualMachineConfig); err != nil {
			return fmt.Errorf("❌ %w", err)
		}

		// The published image comes from the installer, so a cloud image build is always
		// local; that includes the default cloud image of Ubuntu server on Linux hosts.
		if alchemy_build.NormalizedInstallSource(VirtualMachineConfig.InstallSource) == alchemy_build.InstallSourceInstaller {
			pulled, err := offerPrebuiltArtifact(cmd, VirtualMachineConfig)
			if err != nil {
				return fmt.Errorf("❌ %w", err)
			}
			if pulled {
				return nil
			}
		}

		fmt.Printf("🔧 Building VM for OS: %s, Type: %s, Architecture: %s, Engine: %s\n", osName, osType, arch, alchemy_build.DisplayVirtualizationEngine(VirtualMachineConfig.VirtualizationEngine))

		// #nosec G404 -- this random value only spreads local VNC port selection and is not security-sensitive.
		port := 5900 + (rand.Intn(100) + 1)

		VirtualMachineConfig.VncPort = port
		VirtualMachineConfig.Headless = headless

		ctx, stopInterruptHandling := alchemy_build.HandleInterrupts(buildCommandContext(cmd))
		defer stopInterruptHandling()
		if err := runBuildFunc(ctx, VirtualMachineConfig); err != nil {
			return fmt.Errorf("❌ Build failed for OS: %s, Type: %s, Architecture: %s — %w", osName, osType, arch, err)
		}
		return nil
	},
}

func buildCommandContext(cmd *cobra.Command) context.Context {
	if ctx := cmd.Context(); ctx != nil {
		return ctx
	}
	return context.Background()
}

var buildListCmd = &cobra.Command{
	Use:   "list",
	Short: "List available OS, type, and architecture combinations for build",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return printAvailableBuildCombinations()
	},
}

func init() {
	rootCmd.AddCommand(buildCmd)
	buildCmd.AddCommand(buildListCmd)
	addListJSONFlag(buildListCmd)

	buildCmd.Flags().StringVarP(&arch, "arch", "a", "amd64", "Target architecture (e.g., amd64, arm64)")
	buildCmd.Flags().StringVarP(&osType, "type", "t", "server", "Type of OS (e.g., server, desktop)")
	buildCmd.Flags().StringVar(&buildEngine, "engine", "", "Virtualization engine to use when multiple build targets share the same OS/type/arch (e.g., hyperv, virtualbox)")
	buildCmd.Flags().IntVarP(&parallel, "parallel", "p", 1, "Number of parallel builds to run when building all VMs")
	buildCmd.Flags().BoolVar(&headless, "headless", false, "Run QEMU without a display window, keep Hyper-V builds from opening vmconnect, and do not open a VNC viewer (VNC recording still runs on supported hosts)")
	buildCmd.Flags().BoolVarP(&buildVerbose, "verbose", "v", false, "Enable verbose Packer logging (sets PACKER_LOG=1)")
	buildCmd.Flags().BoolVar(&noCache, "no-cache", false, "Force a rebuild even when the build artifact already exists")
	buildCmd.Flags().StringVar(&installSource, "install-source", "", "Ubuntu install source for QEMU builds: installer (live-server ISO) or cloudimg (pinned cloud image; the desktop type on Linux hosts only). Default: cloudimg for the server type on Linux hosts (QEMU), installer for the desktop type, on macOS and Windows hosts and with --legacy-defaults")
	buildCmd.Flags().BoolVar(&legacyBuildDefaults, "legacy-defaults", false, "Use the build defaults from before the Linux QEMU Ubuntu defaults: installer for the server type and no Packer performance switches set by sailwright (same as "+alchemy_build.LegacyBuildDefaultsEnvVar+"=1)")
	buildCmd.Flags().BoolVar(&noPrebuiltOffer, "no-prebuilt", false, "Build locally without offering to pull the published Ubuntu image")
}
