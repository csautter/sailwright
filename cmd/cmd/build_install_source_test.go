package cmd

import (
	"context"
	"slices"
	"strings"
	"testing"

	alchemy_build "github.com/csautter/dev-alchemy/pkg/build"
)

// setInstallSourceFlag passes --install-source source to the build command as
// the user would; an empty source leaves the flag unset (the host default).
func setInstallSourceFlag(t *testing.T, source string) {
	t.Helper()
	flag := buildCmd.Flags().Lookup("install-source")
	previousSource, previousChanged := installSource, flag.Changed
	t.Cleanup(func() { installSource, flag.Changed = previousSource, previousChanged })
	installSource, flag.Changed = "", false
	if source != "" {
		if err := buildCmd.Flags().Set("install-source", source); err != nil {
			t.Fatal(err)
		}
	}
}

// setLegacyDefaultsFlag passes --legacy-defaults to the build command.
func setLegacyDefaultsFlag(t *testing.T, legacy bool) {
	t.Helper()
	previous := legacyBuildDefaults
	t.Cleanup(func() { legacyBuildDefaults = previous })
	legacyBuildDefaults = legacy
}

// stubInstallSourceBuild records the config the build command hands to the runner.
func stubInstallSourceBuild(t *testing.T, source string) *[]alchemy_build.VirtualMachineConfig {
	t.Helper()
	previousRunner, previousArch, previousType, previousEngine := runBuildFunc, arch, osType, buildEngine
	previousIn := buildCmd.InOrStdin()
	t.Cleanup(func() {
		runBuildFunc, arch, osType, buildEngine = previousRunner, previousArch, previousType, previousEngine
		buildCmd.SetIn(previousIn)
	})
	buildCmd.SetIn(strings.NewReader(""))
	t.Setenv(alchemy_build.LegacyBuildDefaultsEnvVar, "")
	setInstallSourceFlag(t, source)
	setLegacyDefaultsFlag(t, false)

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
		{"desktop", vm.OS, "desktop", alchemy_build.InstallSourceCloudImage, "desktop type only on Linux hosts with QEMU"},
		{"unknown source", vm.OS, vm.UbuntuType, "netboot", "invalid install source"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Linux hosts build the desktop from the cloud image; see
			// TestBuildCommandBuildsLinuxQemuDesktopFromCloudImage.
			if tc.ubuntuType == "desktop" && vm.HostOs == alchemy_build.HostOsLinux {
				t.Skip("the cloud image desktop is supported on Linux hosts")
			}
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

// linuxQemuUbuntuBuildTarget returns the QEMU Ubuntu target of ubuntuType on a
// Linux host, or skips on other hosts.
func linuxQemuUbuntuBuildTarget(t *testing.T, ubuntuType string) alchemy_build.VirtualMachineConfig {
	t.Helper()
	vms := availableBuildVirtualMachines()
	index := slices.IndexFunc(vms, func(vm alchemy_build.VirtualMachineConfig) bool {
		return vm.HostOs == alchemy_build.HostOsLinux && vm.VirtualizationEngine == alchemy_build.VirtualizationEngineQemu &&
			vm.OS == "ubuntu" && vm.UbuntuType == ubuntuType
	})
	if index == -1 {
		t.Skip("no Linux QEMU Ubuntu " + ubuntuType + " build target on this host")
	}
	return vms[index]
}

func TestBuildCommandDefaultsLinuxQemuServerToCloudImage(t *testing.T) {
	vm := linuxQemuUbuntuBuildTarget(t, "server")
	stubs := stubPrebuiltOffer(t)
	stubs.answer = true
	built := stubInstallSourceBuild(t, "")
	arch, osType, buildEngine = vm.Arch, vm.UbuntuType, ""

	if err := buildCmd.RunE(buildCmd, []string{vm.OS}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(*built) != 1 || (*built)[0].InstallSource != alchemy_build.InstallSourceCloudImage || (*built)[0].LegacyBuildDefaults {
		t.Fatalf("runner got %+v, want one cloud image build with the new defaults", *built)
	}
	// The published image comes from the installer: the cloud image default
	// builds locally without the offer.
	if stubs.prompted || stubs.pulled != "" {
		t.Errorf("the default cloud image build offered the prebuilt image: prompted=%v pulled=%q", stubs.prompted, stubs.pulled)
	}
}

func TestBuildCommandBuildsLinuxQemuDesktopFromCloudImage(t *testing.T) {
	vm := linuxQemuUbuntuBuildTarget(t, "desktop")
	stubs := stubPrebuiltOffer(t)
	stubs.answer = true
	built := stubInstallSourceBuild(t, alchemy_build.InstallSourceCloudImage)
	arch, osType, buildEngine = vm.Arch, vm.UbuntuType, ""

	if err := buildCmd.RunE(buildCmd, []string{vm.OS}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(*built) != 1 || (*built)[0].InstallSource != alchemy_build.InstallSourceCloudImage || (*built)[0].UbuntuType != "desktop" {
		t.Fatalf("runner got %+v, want one cloud image desktop build", *built)
	}
	if stubs.prompted || stubs.pulled != "" {
		t.Errorf("a cloud image desktop build offered the prebuilt image: prompted=%v pulled=%q", stubs.prompted, stubs.pulled)
	}
}

func TestBuildCommandDefaultsLinuxQemuDesktopPerArch(t *testing.T) {
	vm := linuxQemuUbuntuBuildTarget(t, "desktop")
	for _, tc := range []struct {
		arch       string
		wantSource string
		wantOffer  bool
	}{
		{"amd64", "", true},
		{"arm64", alchemy_build.InstallSourceCloudImage, false},
	} {
		t.Run(tc.arch, func(t *testing.T) {
			stubs := stubPrebuiltOffer(t)
			built := stubInstallSourceBuild(t, "")
			arch, osType, buildEngine = tc.arch, vm.UbuntuType, ""

			if err := buildCmd.RunE(buildCmd, []string{vm.OS}); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(*built) != 1 || (*built)[0].Arch != tc.arch || (*built)[0].UbuntuType != "desktop" ||
				(*built)[0].InstallSource != tc.wantSource {
				t.Fatalf("runner got %+v, want one %s desktop build with install source %q", *built, tc.arch, tc.wantSource)
			}
			if stubs.prompted != tc.wantOffer || stubs.pulled != "" {
				t.Errorf("prebuilt image prompted=%v, pulled=%q, want prompted=%v with no pull", stubs.prompted, stubs.pulled, tc.wantOffer)
			}
		})
	}
}

func TestBuildCommandKeepsExplicitInstallerForLinuxQemuDesktop(t *testing.T) {
	vm := linuxQemuUbuntuBuildTarget(t, "desktop")
	stubs := stubPrebuiltOffer(t)
	built := stubInstallSourceBuild(t, alchemy_build.InstallSourceInstaller)
	arch, osType, buildEngine = vm.Arch, vm.UbuntuType, ""

	if err := buildCmd.RunE(buildCmd, []string{vm.OS}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(*built) != 1 || alchemy_build.NormalizedInstallSource((*built)[0].InstallSource) != alchemy_build.InstallSourceInstaller {
		t.Fatalf("runner got %+v, want one installer build", *built)
	}
	if !stubs.prompted {
		t.Error("the desktop installer build no longer offers the prebuilt image")
	}
}

func TestBuildCommandLegacyDefaultsKeepInstaller(t *testing.T) {
	vm := linuxQemuUbuntuBuildTarget(t, "server")
	for _, tc := range []struct {
		name       string
		flag       bool
		env        string
		wantLegacy bool
	}{
		{"flag", true, "", true},
		{"environment", false, "1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubs := stubPrebuiltOffer(t)
			built := stubInstallSourceBuild(t, "")
			setLegacyDefaultsFlag(t, tc.flag)
			t.Setenv(alchemy_build.LegacyBuildDefaultsEnvVar, tc.env)
			arch, osType, buildEngine = vm.Arch, vm.UbuntuType, ""

			if err := buildCmd.RunE(buildCmd, []string{vm.OS}); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(*built) != 1 || (*built)[0].InstallSource != "" || (*built)[0].LegacyBuildDefaults != tc.wantLegacy {
				t.Fatalf("runner got %+v, want one installer build with LegacyBuildDefaults=%v", *built, tc.wantLegacy)
			}
			if !stubs.prompted {
				t.Error("the legacy installer build no longer offers the prebuilt image")
			}
		})
	}
}

func TestBuildCommandAllUsesTheDefaultInstallSourcePerTarget(t *testing.T) {
	linuxQemuUbuntuBuildTarget(t, "server")
	for _, tc := range []struct {
		name, source string
		legacy       bool
		wantCloud    bool
	}{
		{"default", "", false, true},
		{"explicit installer", alchemy_build.InstallSourceInstaller, false, false},
		{"legacy defaults", "", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubPrebuiltOffer(t)
			built := stubInstallSourceBuild(t, tc.source)
			setLegacyDefaultsFlag(t, tc.legacy)
			arch, osType, buildEngine = "", "", ""

			if err := buildCmd.RunE(buildCmd, []string{"all"}); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			cloudTargets := 0
			for _, config := range *built {
				wantSource := ""
				cloudImageDefault := config.UbuntuType == "server" ||
					(config.UbuntuType == "desktop" && config.Arch == "arm64")
				if tc.wantCloud && config.OS == "ubuntu" && cloudImageDefault {
					wantSource = alchemy_build.InstallSourceCloudImage
					cloudTargets++
				}
				if config.InstallSource != wantSource {
					t.Errorf("%s/%s/%s: install source %q, want %q", config.OS, config.UbuntuType, config.Arch, config.InstallSource, wantSource)
				}
			}
			if tc.wantCloud && cloudTargets == 0 {
				t.Errorf("no Ubuntu target in %+v", *built)
			}
		})
	}
}
