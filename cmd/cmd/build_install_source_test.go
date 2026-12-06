package cmd

import (
	"context"
	"slices"
	"strings"
	"testing"

	alchemy_build "github.com/csautter/dev-alchemy/pkg/build"
)

// stubInstallSourceBuild records the config the build command hands to the runner.
func stubInstallSourceBuild(t *testing.T, source string) *[]alchemy_build.VirtualMachineConfig {
	t.Helper()
	previousRunner, previousArch, previousType, previousEngine, previousSource := runBuildFunc, arch, osType, buildEngine, installSource
	previousIn := buildCmd.InOrStdin()
	t.Cleanup(func() {
		runBuildFunc, arch, osType, buildEngine, installSource = previousRunner, previousArch, previousType, previousEngine, previousSource
		buildCmd.SetIn(previousIn)
	})
	buildCmd.SetIn(strings.NewReader(""))
	installSource = source

	var built []alchemy_build.VirtualMachineConfig
	runBuildFunc = func(_ context.Context, config alchemy_build.VirtualMachineConfig) error {
		built = append(built, config)
		return nil
	}
	return &built
}

func ubuntuQemuServerBuildTarget(t *testing.T) alchemy_build.VirtualMachineConfig {
	t.Helper()
	vms := availableBuildVirtualMachines()
	index := slices.IndexFunc(vms, func(vm alchemy_build.VirtualMachineConfig) bool {
		vm.InstallSource = alchemy_build.InstallSourceCloudImage
		return vm.OS == "ubuntu" && vm.UbuntuType == "server" && alchemy_build.ValidateInstallSource(vm) == nil
	})
	if index == -1 {
		t.Skip("no QEMU Ubuntu server build target on this host")
	}
	return vms[index]
}

func TestBuildCommandBuildsCloudImageLocallyWithoutPrebuiltOffer(t *testing.T) {
	vm := ubuntuQemuServerBuildTarget(t)
	stubs := stubPrebuiltOffer(t)
	stubs.answer = true
	built := stubInstallSourceBuild(t, alchemy_build.InstallSourceCloudImage)
	arch, osType, buildEngine = vm.Arch, vm.UbuntuType, string(vm.VirtualizationEngine)

	if err := buildCmd.RunE(buildCmd, []string{vm.OS}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if stubs.prompted || stubs.pulled != "" {
		t.Errorf("a cloud image build offered the prebuilt image: prompted=%v pulled=%q", stubs.prompted, stubs.pulled)
	}
	if len(*built) != 1 || (*built)[0].InstallSource != alchemy_build.InstallSourceCloudImage {
		t.Fatalf("runner got %+v, want one build with install source %s", *built, alchemy_build.InstallSourceCloudImage)
	}
}

func TestBuildCommandLeavesInstallerSourceUnset(t *testing.T) {
	vm := ubuntuQemuServerBuildTarget(t)
	stubPrebuiltOffer(t)
	built := stubInstallSourceBuild(t, alchemy_build.InstallSourceInstaller)
	arch, osType, buildEngine = vm.Arch, vm.UbuntuType, string(vm.VirtualizationEngine)

	if err := buildCmd.RunE(buildCmd, []string{vm.OS}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(*built) != 1 || (*built)[0].InstallSource != "" {
		t.Fatalf("runner got %+v, want one build without an install source", *built)
	}
}

func TestBuildCommandRejectsUnsupportedInstallSource(t *testing.T) {
	vm := ubuntuQemuServerBuildTarget(t)
	for _, tc := range []struct {
		name, osName, ubuntuType, source, message string
	}{
		{"all targets", "all", "", alchemy_build.InstallSourceCloudImage, "needs a single target"},
		{"desktop", vm.OS, "desktop", alchemy_build.InstallSourceCloudImage, "only available for the server type"},
		{"unknown source", vm.OS, vm.UbuntuType, "netboot", "invalid install source"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubPrebuiltOffer(t)
			built := stubInstallSourceBuild(t, tc.source)
			arch, osType, buildEngine = vm.Arch, tc.ubuntuType, string(vm.VirtualizationEngine)

			err := buildCmd.RunE(buildCmd, []string{tc.osName})
			if err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("error %v, want one mentioning %q", err, tc.message)
			}
			if len(*built) != 0 {
				t.Fatalf("build ran for an unsupported install source: %+v", *built)
			}
		})
	}
}
