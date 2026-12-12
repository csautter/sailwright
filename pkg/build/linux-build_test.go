//go:build linux
// +build linux

package build

import (
	"context"
	"fmt"
	"os"
	"testing"
)

// testInstallSourceEnvVar forces the install source of the test builds:
// "installer" or "cloudimg". Empty or unset keeps the CLI default (see
// ResolveInstallSource). The workflow sets it to run the installer path on the
// weekly schedule.
const testInstallSourceEnvVar = "SAILWRIGHT_TEST_INSTALL_SOURCE"

// resolveTestInstallSource returns the install source a test build of config
// uses. testInstallSourceEnvVar, when set to installer or cloudimg, applies as
// the explicit choice; empty or unset resolves the CLI default. The result is
// normalized, so the empty installer sentinel of the legacy defaults becomes
// installer.
func resolveTestInstallSource(config VirtualMachineConfig, lookupEnv func(string) (string, bool)) (string, error) {
	if value, ok := lookupEnv(testInstallSourceEnvVar); ok && value != "" {
		if value != InstallSourceInstaller && value != InstallSourceCloudImage {
			return "", fmt.Errorf("invalid %s=%q: use %s or %s", testInstallSourceEnvVar, value, InstallSourceInstaller, InstallSourceCloudImage)
		}
		config.InstallSource = value
		return NormalizedInstallSource(ResolveInstallSource(config, true)), nil
	}
	return NormalizedInstallSource(ResolveInstallSource(config, false)), nil
}

func TestResolveTestInstallSource(t *testing.T) {
	tests := []struct {
		name       string
		override   string
		legacy     string
		ubuntuType string
		arch       string
		want       string
		wantErr    bool
	}{
		{name: "server amd64 default is cloudimg", ubuntuType: "server", arch: "amd64", want: InstallSourceCloudImage},
		{name: "server arm64 default is cloudimg", ubuntuType: "server", arch: "arm64", want: InstallSourceCloudImage},
		{name: "desktop amd64 default is cloudimg", ubuntuType: "desktop", arch: "amd64", want: InstallSourceCloudImage},
		{name: "desktop arm64 default is cloudimg", ubuntuType: "desktop", arch: "arm64", want: InstallSourceCloudImage},
		{name: "override installer", override: "installer", ubuntuType: "server", arch: "amd64", want: InstallSourceInstaller},
		{name: "override cloudimg", override: "cloudimg", ubuntuType: "desktop", arch: "arm64", want: InstallSourceCloudImage},
		{name: "override installer wins over legacy defaults", override: "installer", legacy: "1", ubuntuType: "server", arch: "amd64", want: InstallSourceInstaller},
		{name: "override cloudimg wins over legacy defaults", override: "cloudimg", legacy: "1", ubuntuType: "desktop", arch: "amd64", want: InstallSourceCloudImage},
		{name: "legacy defaults resolve to installer", legacy: "1", ubuntuType: "server", arch: "amd64", want: InstallSourceInstaller},
		{name: "empty override keeps the CLI default", override: "", ubuntuType: "server", arch: "amd64", want: InstallSourceCloudImage},
		{name: "invalid override fails", override: "floppy", ubuntuType: "server", arch: "amd64", wantErr: true},
		{name: "padded override fails", override: " installer ", ubuntuType: "server", arch: "amd64", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(testInstallSourceEnvVar, tt.override)
			t.Setenv(LegacyBuildDefaultsEnvVar, tt.legacy)
			config := defaultsTestConfig(tt.ubuntuType, tt.arch)
			got, err := resolveTestInstallSource(config, os.LookupEnv)
			if tt.wantErr {
				wantErr := fmt.Sprintf("invalid %s=%q: use installer or cloudimg", testInstallSourceEnvVar, tt.override)
				if err == nil || err.Error() != wantErr {
					t.Fatalf("resolveTestInstallSource() error = %v, want %q", err, wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveTestInstallSource() unexpected error: %v", err)
			}
			if got != tt.want {
				t.Fatalf("resolveTestInstallSource() = %q, want %q", got, tt.want)
			}
		})
	}
}

func linuxQemuUbuntuConfig(t *testing.T, arch string, ubuntuType string, vncPort int) VirtualMachineConfig {
	t.Helper()
	memoryMB := 4096
	if os.Getenv("GITHUB_ACTIONS") != "" {
		memoryMB = 0
	}

	config := VirtualMachineConfig{
		OS:                   "ubuntu",
		Arch:                 arch,
		UbuntuType:           ubuntuType,
		VncPort:              vncPort,
		HostOs:               HostOsLinux,
		VirtualizationEngine: VirtualizationEngineQemu,
		Cpus:                 4,
		MemoryMB:             memoryMB,
		Headless:             true,
	}
	installSource, err := resolveTestInstallSource(config, os.LookupEnv)
	if err != nil {
		t.Fatalf("Invalid %s: %v", testInstallSourceEnvVar, err)
	}
	config.InstallSource = installSource
	if os.Getenv("PKR_VAR_oci_guest_report") != "" {
		if installSource != InstallSourceCloudImage {
			t.Fatal("OCI guest reporting requires a cloud image build")
		}
		config.NoCache = true
	}
	return config
}

func linuxQemuWindowsConfig(arch string, vncPort int) VirtualMachineConfig {
	memoryMB := 4096
	if os.Getenv("GITHUB_ACTIONS") != "" {
		memoryMB = 0
	}

	return VirtualMachineConfig{
		OS:                   "windows11",
		Arch:                 arch,
		VncPort:              vncPort,
		HostOs:               HostOsLinux,
		VirtualizationEngine: VirtualizationEngineQemu,
		Cpus:                 4,
		MemoryMB:             memoryMB,
		Headless:             true,
	}
}

func TestIntegrationDependencyReconciliationQemuUbuntuAmd64OnLinux(t *testing.T) {
	requireIntegrationTests(t)

	if err := DependencyReconciliation(context.Background(), linuxQemuUbuntuConfig(t, "amd64", "server", 5922)); err != nil {
		t.Fatal(err)
	}
}

func TestIntegrationDependencyReconciliationQemuUbuntuArm64OnLinux(t *testing.T) {
	requireIntegrationTests(t)

	if err := DependencyReconciliation(context.Background(), linuxQemuUbuntuConfig(t, "arm64", "server", 5921)); err != nil {
		t.Fatal(err)
	}
}

func TestIntegrationDependencyReconciliationQemuUbuntuDesktopAmd64OnLinux(t *testing.T) {
	requireIntegrationTests(t)

	if err := DependencyReconciliation(context.Background(), linuxQemuUbuntuConfig(t, "amd64", "desktop", 5924)); err != nil {
		t.Fatal(err)
	}
}

func TestIntegrationDependencyReconciliationQemuUbuntuDesktopArm64OnLinux(t *testing.T) {
	requireIntegrationTests(t)

	if err := DependencyReconciliation(context.Background(), linuxQemuUbuntuConfig(t, "arm64", "desktop", 5923)); err != nil {
		t.Fatal(err)
	}
}

func TestIntegrationDependencyReconciliationQemuWindows11Amd64OnLinux(t *testing.T) {
	requireIntegrationTests(t)

	if err := DependencyReconciliation(context.Background(), linuxQemuWindowsConfig("amd64", 5932)); err != nil {
		t.Fatal(err)
	}
}

func TestIntegrationDependencyReconciliationQemuWindows11Arm64OnLinux(t *testing.T) {
	requireIntegrationTests(t)

	if err := DependencyReconciliation(context.Background(), linuxQemuWindowsConfig("arm64", 5931)); err != nil {
		t.Fatal(err)
	}
}

func TestBuildQemuUbuntuServerAmd64OnLinux(t *testing.T) {
	requireIntegrationTests(t)
	t.Parallel()

	if err := RunQemuUbuntuBuildOnLinux(context.Background(), linuxQemuUbuntuConfig(t, "amd64", "server", 5922)); err != nil {
		t.Fatalf("Failed to build QEMU Ubuntu Server Amd64 on Linux: %v", err)
	}
}

func TestBuildQemuUbuntuServerArm64OnLinux(t *testing.T) {
	requireIntegrationTests(t)
	t.Parallel()

	if err := RunQemuUbuntuBuildOnLinux(context.Background(), linuxQemuUbuntuConfig(t, "arm64", "server", 5921)); err != nil {
		t.Fatalf("Failed to build QEMU Ubuntu Server Arm64 on Linux: %v", err)
	}
}

func TestBuildQemuUbuntuDesktopAmd64OnLinux(t *testing.T) {
	requireIntegrationTests(t)
	t.Parallel()

	if err := RunQemuUbuntuBuildOnLinux(context.Background(), linuxQemuUbuntuConfig(t, "amd64", "desktop", 5924)); err != nil {
		t.Fatalf("Failed to build QEMU Ubuntu Desktop Amd64 on Linux: %v", err)
	}
}

func TestBuildQemuUbuntuDesktopArm64OnLinux(t *testing.T) {
	requireIntegrationTests(t)
	t.Parallel()

	if err := RunQemuUbuntuBuildOnLinux(context.Background(), linuxQemuUbuntuConfig(t, "arm64", "desktop", 5923)); err != nil {
		t.Fatalf("Failed to build QEMU Ubuntu Desktop Arm64 on Linux: %v", err)
	}
}

func TestBuildQemuWindows11Amd64OnLinux(t *testing.T) {
	requireIntegrationTests(t)
	t.Parallel()

	if err := RunQemuWindowsBuildOnLinux(context.Background(), linuxQemuWindowsConfig("amd64", 5932)); err != nil {
		t.Fatalf("Failed to build QEMU Windows 11 Amd64 on Linux: %v", err)
	}
}

func TestBuildQemuWindows11Arm64OnLinux(t *testing.T) {
	requireIntegrationTests(t)
	t.Parallel()

	if err := RunQemuWindowsBuildOnLinux(context.Background(), linuxQemuWindowsConfig("arm64", 5931)); err != nil {
		t.Fatalf("Failed to build QEMU Windows 11 Arm64 on Linux: %v", err)
	}
}
