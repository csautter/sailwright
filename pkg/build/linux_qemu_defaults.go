package build

import (
	"log"
	"os"
	"strings"
)

// LegacyBuildDefaultsEnvVar restores the build defaults from before the Linux
// QEMU Ubuntu defaults (see docs/adr/0011-linux-qemu-ubuntu-build-defaults.md):
// the installer for both Ubuntu types and no PKR_VAR_perf_* set by sailwright. It
// is equivalent to `sailwright build --legacy-defaults`.
const LegacyBuildDefaultsEnvVar = "SAILWRIGHT_LEGACY_BUILD_DEFAULTS"

// linuxQemuUbuntuDefault is one PKR_VAR_* default of the Linux QEMU Ubuntu build.
type linuxQemuUbuntuDefault struct {
	name  string
	value string
}

// LegacyBuildDefaultsRequested reports whether LegacyBuildDefaultsEnvVar asks for
// the old build defaults. Values follow is_truthy in the Packer wrappers.
func LegacyBuildDefaultsRequested(lookupEnv func(string) (string, bool)) bool {
	value, _ := lookupEnv(LegacyBuildDefaultsEnvVar)
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// linuxQemuUbuntuDefaultsApply reports whether config is an Ubuntu build with
// the QEMU engine on a Linux host that uses the new defaults. The host comes from
// config.HostOs, never from runtime.GOOS, so every host is testable anywhere.
func linuxQemuUbuntuDefaultsApply(config VirtualMachineConfig, lookupEnv func(string) (string, bool)) bool {
	return config.HostOs == HostOsLinux &&
		config.VirtualizationEngine == VirtualizationEngineQemu &&
		config.OS == "ubuntu" &&
		!config.LegacyBuildDefaults &&
		!LegacyBuildDefaultsRequested(lookupEnv)
}

// linuxQemuUbuntuDefaults returns the install source and the ordered PKR_VAR_*
// environment of a QEMU Ubuntu build on a Linux host. installSourceExplicit says
// whether config.InstallSource was chosen by the user; then it always wins.
// Otherwise server builds and arm64 desktop builds use the cloud image. Each
// PKR_VAR_perf_* default is left out when lookupEnv already has that variable,
// so an exported value, even the template default, overrides it.
//
// Other hosts and engines (macOS with UTM, Windows, Hyper-V) and the opt-out
// (config.LegacyBuildDefaults or LegacyBuildDefaultsEnvVar) get the install
// source unchanged and no environment.
func linuxQemuUbuntuDefaults(config VirtualMachineConfig, installSourceExplicit bool, lookupEnv func(string) (string, bool)) (string, []string) {
	if !linuxQemuUbuntuDefaultsApply(config, lookupEnv) {
		return config.InstallSource, nil
	}
	installSource := config.InstallSource
	cloudImageDefault := config.UbuntuType == "server" ||
		(config.UbuntuType == "desktop" && config.Arch == "arm64")
	if !installSourceExplicit && cloudImageDefault {
		installSource = InstallSourceCloudImage
	}

	var env []string
	exported := func(name string) (string, bool) { return lookupEnv("PKR_VAR_" + name) }
	for _, d := range linuxQemuUbuntuDefaultSwitches(config.Arch, NormalizedInstallSource(installSource), exported) {
		if _, ok := exported(d.name); ok {
			continue
		}
		env = append(env, "PKR_VAR_"+d.name+"="+d.value)
	}
	return installSource, env
}

// linuxQemuUbuntuDefaultSwitches returns the validated perf_* switches for arch
// and install source, in a fixed order. The cloud image never gets an
// installer-only switch (the wrappers reject them) and the installer never gets
// perf_cloudimg_upgrade.
func linuxQemuUbuntuDefaultSwitches(arch, installSource string, exported func(string) (string, bool)) []linuxQemuUbuntuDefault {
	amd64 := arch == "amd64"
	cloud := installSource == InstallSourceCloudImage
	var switches []linuxQemuUbuntuDefault
	add := func(name, value string) {
		switches = append(switches, linuxQemuUbuntuDefault{name, value})
	}

	// A1: installer only; the cloud image has no installer disk interface switch.
	if amd64 && !cloud {
		add("perf_amd64_disk_interface", "virtio-scsi")
	}
	// A2. detect-zeroes=unmap and fstrim need discard=unmap; when the user chose
	// another discard mode, leave both to the template instead of failing.
	add("perf_disk_cache", "unsafe")
	add("perf_disk_discard", "unmap")
	discardUnmap := true
	if value, ok := exported("perf_disk_discard"); ok {
		// The template's empty discard is unmap on arm64 and ignore on amd64.
		discardUnmap = value == "unmap" || (value == "" && !amd64)
	}
	if discardUnmap {
		add("perf_disk_detect_zeroes", "unmap")
	}
	// A3: amd64 only; arm64 always uses virtio-net-pci.
	if amd64 {
		add("perf_amd64_net_device", "virtio-net-pci")
	}
	if cloud {
		// The cloud image template and wrapper default, set explicitly.
		add("perf_cloudimg_upgrade", "batch")
		// Apt accelerators, validated with the batch upgrade on the cloud image.
		add("perf_unsafe_dpkg_io", "true")
		add("perf_batch_apt", "true")
		add("perf_mask_apt_timers", "true")
		return switches
	}
	// D1: installer only.
	if discardUnmap {
		add("perf_fstrim", "true")
	}
	return switches
}

// ResolveInstallSource returns the install source a build of config uses. An
// explicit choice (the --install-source flag) always wins. Otherwise Ubuntu
// server and arm64 desktop builds with QEMU on a Linux host use the cloud image,
// unless the old defaults are requested (config.LegacyBuildDefaults or
// LegacyBuildDefaultsEnvVar); every other build keeps config.InstallSource.
// The result is what the artifact marker records and what the dependency and
// artifact comparisons use.
func ResolveInstallSource(config VirtualMachineConfig, explicit bool) string {
	installSource, _ := linuxQemuUbuntuDefaults(config, explicit, os.LookupEnv)
	return installSource
}

// linuxQemuUbuntuDefaultEnv returns the PKR_VAR_* defaults for a QEMU Ubuntu
// build of config, whose install source is already resolved (see
// ResolveInstallSource), and logs them.
func linuxQemuUbuntuDefaultEnv(config VirtualMachineConfig) []string {
	_, env := linuxQemuUbuntuDefaults(config, true, os.LookupEnv)
	if len(env) > 0 {
		log.Printf("Using the Linux QEMU Ubuntu build defaults (%s=1 or --legacy-defaults restores the old ones): %s", LegacyBuildDefaultsEnvVar, strings.Join(env, " "))
	}
	return env
}

// cloudimgUpgradeEnvVar selects the cloud image upgrade mode of the wrapper.
const cloudimgUpgradeEnvVar = "PKR_VAR_perf_cloudimg_upgrade"

// defaultCloudimgUpgrade is the cloud image template and wrapper default.
const defaultCloudimgUpgrade = "batch"

// requestedCloudimgUpgrade returns the effective perf_cloudimg_upgrade mode of a
// cloud image build with QEMU on a Linux host: the exported value, else the
// Linux QEMU Ubuntu default, else the template default. tracked is false for
// every other build (the installer, other hosts and engines); their markers
// record no mode and artifact reuse ignores it.
func requestedCloudimgUpgrade(config VirtualMachineConfig, lookupEnv func(string) (string, bool)) (mode string, tracked bool) {
	if config.HostOs != HostOsLinux || config.VirtualizationEngine != VirtualizationEngineQemu || config.OS != "ubuntu" ||
		NormalizedInstallSource(config.InstallSource) != InstallSourceCloudImage {
		return "", false
	}
	if value, ok := lookupEnv(cloudimgUpgradeEnvVar); ok {
		return value, true
	}
	_, env := linuxQemuUbuntuDefaults(config, true, lookupEnv)
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, cloudimgUpgradeEnvVar+"="); ok {
			return value, true
		}
	}
	return defaultCloudimgUpgrade, true
}

// buildEnvLookup looks a variable up in extraEnv, the environment a build adds,
// and then in the process environment, as the build script sees them.
func buildEnvLookup(extraEnv []string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		for i := len(extraEnv) - 1; i >= 0; i-- {
			if value, ok := strings.CutPrefix(extraEnv[i], name+"="); ok {
				return value, true
			}
		}
		return os.LookupEnv(name)
	}
}
