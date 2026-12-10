package build

import (
	"context"
	"fmt"
	"path/filepath"
)

func runQemuUbuntuBuild(ctx context.Context, config VirtualMachineConfig, relativeScriptPath string) error {
	if err := ValidateInstallSource(config); err != nil {
		return err
	}
	config, err := withStagedBuildArtifacts(config)
	if err != nil {
		return err
	}

	scriptPath := filepath.Join(GetDirectoriesInstance().GetDirectories().ProjectDir, relativeScriptPath)
	// The Linux QEMU defaults go to the wrapper as environment, so the argv stays as
	// before; other hosts get none (see linuxQemuUbuntuDefaults).
	env := append(arm64QemuMachineEnv(config), linuxQemuUbuntuDefaultEnv(config)...)
	return RunBuildScript(ctx, config, "bash", qemuUbuntuBuildArgs(config, scriptPath), env...)
}

// qemuUbuntuBuildArgs returns the wrapper arguments of a staged QEMU Ubuntu build.
func qemuUbuntuBuildArgs(config VirtualMachineConfig, scriptPath string) []string {
	args := []string{
		scriptPath,
		"--project-root", GetDirectoriesInstance().GetDirectories().ProjectDir,
		"--build-output-dir", getQemuBuildOutputDir(config),
		"--arch", config.Arch,
		"--ubuntu-type", config.UbuntuType,
		"--vnc-port", fmt.Sprintf("%d", config.VncPort),
		"--cpus", getVmCpuCountString(config),
		"--memory", fmt.Sprintf("%d", getVmMemoryMB(config)),
	}
	if stagedArtifact, ok := firstStagedBuildArtifact(config); ok {
		args = append(args, "--artifact-output-path", stagedArtifact)
	}
	// Installer builds keep their argv unchanged: the flag is passed only for the cloud image.
	if NormalizedInstallSource(config.InstallSource) == InstallSourceCloudImage {
		args = append(args, "--install-source", InstallSourceCloudImage)
	}
	if config.Headless {
		args = append(args, "--headless")
	}
	if config.Verbose {
		args = append(args, "--verbose")
	}
	return args
}

func RunQemuUbuntuBuildOnLinux(ctx context.Context, config VirtualMachineConfig) error {
	logArm64QemuVersion(config)
	return runQemuUbuntuBuild(ctx, config, "build/packer/linux/ubuntu/linux-ubuntu-on-linux.sh")
}

func RunQemuWindowsBuildOnLinux(ctx context.Context, config VirtualMachineConfig) error {
	logArm64QemuVersion(config)
	return runQemuWindowsBuild(ctx, config, "build/packer/windows/windows11-on-linux.sh")
}
