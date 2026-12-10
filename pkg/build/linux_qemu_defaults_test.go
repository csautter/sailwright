package build

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// noEnv is a lookupEnv with nothing exported.
func noEnv(string) (string, bool) { return "", false }

// envOf returns a lookupEnv that sees only values.
func envOf(values map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		value, ok := values[name]
		return value, ok
	}
}

func defaultsTestConfig(ubuntuType, arch string) VirtualMachineConfig {
	return VirtualMachineConfig{
		OS: "ubuntu", UbuntuType: ubuntuType, Arch: arch,
		HostOs: HostOsLinux, VirtualizationEngine: VirtualizationEngineQemu,
		VncPort: 5901, Cpus: 2, MemoryMB: 2048,
	}
}

// The default switches per architecture and install source. See
// docs/adr/0011-linux-qemu-ubuntu-build-defaults.md.
var (
	linuxQemuCloudImageAmd64Env = []string{
		"PKR_VAR_perf_disk_cache=unsafe",
		"PKR_VAR_perf_disk_discard=unmap",
		"PKR_VAR_perf_disk_detect_zeroes=unmap",
		"PKR_VAR_perf_amd64_net_device=virtio-net-pci",
		"PKR_VAR_perf_cloudimg_upgrade=batch",
		"PKR_VAR_perf_unsafe_dpkg_io=true",
		"PKR_VAR_perf_batch_apt=true",
		"PKR_VAR_perf_mask_apt_timers=true",
	}
	linuxQemuCloudImageArm64Env = []string{
		"PKR_VAR_perf_disk_cache=unsafe",
		"PKR_VAR_perf_disk_discard=unmap",
		"PKR_VAR_perf_disk_detect_zeroes=unmap",
		"PKR_VAR_perf_cloudimg_upgrade=batch",
		"PKR_VAR_perf_unsafe_dpkg_io=true",
		"PKR_VAR_perf_batch_apt=true",
		"PKR_VAR_perf_mask_apt_timers=true",
	}
	linuxQemuInstallerAmd64Env = []string{
		"PKR_VAR_perf_amd64_disk_interface=virtio-scsi",
		"PKR_VAR_perf_disk_cache=unsafe",
		"PKR_VAR_perf_disk_discard=unmap",
		"PKR_VAR_perf_disk_detect_zeroes=unmap",
		"PKR_VAR_perf_amd64_net_device=virtio-net-pci",
		"PKR_VAR_perf_fstrim=true",
	}
	linuxQemuInstallerArm64Env = []string{
		"PKR_VAR_perf_disk_cache=unsafe",
		"PKR_VAR_perf_disk_discard=unmap",
		"PKR_VAR_perf_disk_detect_zeroes=unmap",
		"PKR_VAR_perf_fstrim=true",
	}
)

func TestLinuxQemuUbuntuDefaultsPerArchAndType(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		ubuntuType string
		arch       string
		source     string
		explicit   bool
		wantSource string
		wantEnv    []string
	}{
		{"server amd64", "server", "amd64", "", false, InstallSourceCloudImage, linuxQemuCloudImageAmd64Env},
		{"server arm64", "server", "arm64", "", false, InstallSourceCloudImage, linuxQemuCloudImageArm64Env},
		{"server amd64 explicit cloud image", "server", "amd64", InstallSourceCloudImage, true, InstallSourceCloudImage, linuxQemuCloudImageAmd64Env},
		{"server amd64 explicit installer", "server", "amd64", InstallSourceInstaller, true, InstallSourceInstaller, linuxQemuInstallerAmd64Env},
		{"server arm64 explicit installer", "server", "arm64", InstallSourceInstaller, true, InstallSourceInstaller, linuxQemuInstallerArm64Env},
		{"desktop amd64", "desktop", "amd64", "", false, InstallSourceCloudImage, linuxQemuCloudImageAmd64Env},
		{"desktop arm64", "desktop", "arm64", "", false, InstallSourceCloudImage, linuxQemuCloudImageArm64Env},
		{"desktop amd64 explicit cloud image", "desktop", "amd64", InstallSourceCloudImage, true, InstallSourceCloudImage, linuxQemuCloudImageAmd64Env},
		{"desktop arm64 explicit cloud image", "desktop", "arm64", InstallSourceCloudImage, true, InstallSourceCloudImage, linuxQemuCloudImageArm64Env},
		{"desktop amd64 explicit installer", "desktop", "amd64", InstallSourceInstaller, true, InstallSourceInstaller, linuxQemuInstallerAmd64Env},
		{"desktop arm64 explicit installer", "desktop", "arm64", InstallSourceInstaller, true, InstallSourceInstaller, linuxQemuInstallerArm64Env},
		{"unsupported desktop architecture", "desktop", "riscv64", "", false, "", linuxQemuInstallerArm64Env},
		{"unsupported Ubuntu type", "unknown", "amd64", "", false, "", linuxQemuInstallerAmd64Env},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			config := defaultsTestConfig(tc.ubuntuType, tc.arch)
			config.InstallSource = tc.source
			source, env := linuxQemuUbuntuDefaults(config, tc.explicit, noEnv)
			if source != tc.wantSource {
				t.Errorf("install source %q, want %q", source, tc.wantSource)
			}
			if !reflect.DeepEqual(env, tc.wantEnv) {
				t.Errorf("env\n got %q\nwant %q", env, tc.wantEnv)
			}
			// The build resolves the source first, then asks for the env with it.
			config.InstallSource = source
			if _, again := linuxQemuUbuntuDefaults(config, true, noEnv); !reflect.DeepEqual(again, env) {
				t.Errorf("env for the resolved source %q differs: %q", source, again)
			}
		})
	}
}

// Cloud image builds never get an installer-only switch (cloud-image-build.sh
// rejects them) and installer builds never get perf_cloudimg_upgrade
// (linux-ubuntu-qemu.sh rejects it); installer builds get no apt accelerators.
func TestLinuxQemuUbuntuDefaultsRespectTheWrapperRules(t *testing.T) {
	t.Parallel()

	installerOnly := []string{"perf_amd64_disk_interface", "perf_export_method", "perf_minimal_source",
		"perf_autoinstall_virtual_kernel", "perf_keep_installer_kernel", "perf_skip_optional_software"}
	cloudOnly := []string{"perf_cloudimg_upgrade"}
	aptAccelerators := []string{"perf_unsafe_dpkg_io", "perf_batch_apt", "perf_mask_apt_timers", "perf_initramfs_lz4", "perf_apt_proxy"}
	for _, arch := range []string{"amd64", "arm64"} {
		for _, source := range []string{InstallSourceInstaller, InstallSourceCloudImage} {
			for _, d := range linuxQemuUbuntuDefaultSwitches(arch, source, noEnv) {
				if source == InstallSourceCloudImage && slices.Contains(installerOnly, d.name) {
					t.Errorf("%s cloud image default sets the installer-only %s", arch, d.name)
				}
				if source == InstallSourceInstaller && (slices.Contains(cloudOnly, d.name) || slices.Contains(aptAccelerators, d.name)) {
					t.Errorf("%s installer default sets %s", arch, d.name)
				}
			}
		}
	}
}

func TestLinuxQemuUbuntuDefaultsKeepExportedSwitches(t *testing.T) {
	t.Parallel()

	without := func(env []string, names ...string) []string {
		return slices.DeleteFunc(slices.Clone(env), func(entry string) bool {
			for _, name := range names {
				if strings.HasPrefix(entry, "PKR_VAR_"+name+"=") {
					return true
				}
			}
			return false
		})
	}
	for _, tc := range []struct {
		name       string
		ubuntuType string
		arch       string
		exported   map[string]string
		want       []string
	}{
		{"exported cache", "server", "amd64", map[string]string{"PKR_VAR_perf_disk_cache": "none"},
			without(linuxQemuCloudImageAmd64Env, "perf_disk_cache")},
		{"exported template default", "server", "arm64", map[string]string{"PKR_VAR_perf_batch_apt": "false"},
			without(linuxQemuCloudImageArm64Env, "perf_batch_apt")},
		{"exported upgrade mode", "server", "amd64", map[string]string{"PKR_VAR_perf_cloudimg_upgrade": "unattended"},
			without(linuxQemuCloudImageAmd64Env, "perf_cloudimg_upgrade")},
		{"exported discard unmap", "desktop", "amd64", map[string]string{"PKR_VAR_perf_disk_discard": "unmap"},
			without(linuxQemuInstallerAmd64Env, "perf_disk_discard")},
		// detect-zeroes=unmap and fstrim need discard=unmap: another exported
		// discard mode drops both instead of failing the template.
		{"exported discard ignore", "desktop", "amd64", map[string]string{"PKR_VAR_perf_disk_discard": "ignore"},
			without(linuxQemuInstallerAmd64Env, "perf_disk_discard", "perf_disk_detect_zeroes", "perf_fstrim")},
		{"exported empty discard on amd64", "desktop", "amd64", map[string]string{"PKR_VAR_perf_disk_discard": ""},
			without(linuxQemuInstallerAmd64Env, "perf_disk_discard", "perf_disk_detect_zeroes", "perf_fstrim")},
		{"exported empty discard on arm64", "desktop", "arm64", map[string]string{"PKR_VAR_perf_disk_discard": ""},
			without(linuxQemuInstallerArm64Env, "perf_disk_discard")},
		{"exported discard ignore on the cloud image", "server", "arm64", map[string]string{"PKR_VAR_perf_disk_discard": "ignore"},
			without(linuxQemuCloudImageArm64Env, "perf_disk_discard", "perf_disk_detect_zeroes")},
		{"exported fstrim off", "desktop", "arm64", map[string]string{"PKR_VAR_perf_fstrim": "false"},
			without(linuxQemuInstallerArm64Env, "perf_fstrim")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// The desktop cases build from the installer, which has the
			// installer-only switches.
			config := defaultsTestConfig(tc.ubuntuType, tc.arch)
			if tc.ubuntuType == "desktop" {
				config.InstallSource = InstallSourceInstaller
			}
			_, env := linuxQemuUbuntuDefaults(config, config.InstallSource != "", envOf(tc.exported))
			if !reflect.DeepEqual(env, tc.want) {
				t.Errorf("env\n got %q\nwant %q", env, tc.want)
			}
		})
	}
}

// The opt-out and every other host or engine get the install source they asked
// for and no environment, so the wrapper sees exactly what it saw before.
func TestLinuxQemuUbuntuDefaultsLeaveOtherBuildsUnchanged(t *testing.T) {
	t.Parallel()

	legacyFlag := func(c *VirtualMachineConfig) { c.LegacyBuildDefaults = true }
	for _, tc := range []struct {
		name   string
		modify func(*VirtualMachineConfig)
		env    map[string]string
	}{
		{"legacy defaults flag", legacyFlag, nil},
		{"legacy defaults environment", nil, map[string]string{LegacyBuildDefaultsEnvVar: "1"}},
		{"legacy defaults environment true", nil, map[string]string{LegacyBuildDefaultsEnvVar: "TRUE"}},
		{"macOS with UTM", func(c *VirtualMachineConfig) {
			c.HostOs, c.VirtualizationEngine = HostOsDarwin, VirtualizationEngineUtm
		}, nil},
		{"macOS with QEMU", func(c *VirtualMachineConfig) { c.HostOs = HostOsDarwin }, nil},
		{"Windows with Hyper-V", func(c *VirtualMachineConfig) {
			c.HostOs, c.VirtualizationEngine = HostOsWindows, VirtualizationEngineHyperv
		}, nil},
		{"Windows with QEMU", func(c *VirtualMachineConfig) { c.HostOs = HostOsWindows }, nil},
		{"Linux with VirtualBox", func(c *VirtualMachineConfig) { c.VirtualizationEngine = VirtualizationEngineVirtualBox }, nil},
		{"Windows 11 guest", func(c *VirtualMachineConfig) { c.OS, c.UbuntuType = "windows11", "" }, nil},
	} {
		for _, ubuntuType := range []string{"server", "desktop"} {
			for _, arch := range []string{"amd64", "arm64"} {
				t.Run(tc.name+"/"+ubuntuType+"/"+arch, func(t *testing.T) {
					t.Parallel()

					config := defaultsTestConfig(ubuntuType, arch)
					if tc.modify != nil {
						tc.modify(&config)
					}
					legacyArgs := qemuUbuntuBuildArgs(config, "/wrapper.sh")
					source, env := linuxQemuUbuntuDefaults(config, false, envOf(tc.env))
					if source != "" || env != nil {
						t.Fatalf("got source %q and env %q, want the installer and no env", source, env)
					}
					config.InstallSource = source
					if args := qemuUbuntuBuildArgs(config, "/wrapper.sh"); !reflect.DeepEqual(args, legacyArgs) || slices.Contains(args, "--install-source") {
						t.Errorf("wrapper argv changed: %v, want %v", args, legacyArgs)
					}
				})
			}
		}
	}
}

func TestLegacyBuildDefaultsRequested(t *testing.T) {
	t.Parallel()

	for value, want := range map[string]bool{"1": true, "true": true, "Yes": true, " on ": true, "": false, "0": false, "false": false, "no": false} {
		if got := LegacyBuildDefaultsRequested(envOf(map[string]string{LegacyBuildDefaultsEnvVar: value})); got != want {
			t.Errorf("%s=%q: got %v, want %v", LegacyBuildDefaultsEnvVar, value, got, want)
		}
	}
	if LegacyBuildDefaultsRequested(noEnv) {
		t.Error("an unset variable requests the legacy defaults")
	}
}

// The resolved source is the one the dependency downloads, the artifact reuse
// check and the wrapper argv use.
func TestResolvedInstallSourceDrivesDependenciesAndArtifacts(t *testing.T) {
	t.Setenv(LegacyBuildDefaultsEnvVar, "")

	config := defaultsTestConfig("server", "amd64")
	config.InstallSource = ResolveInstallSource(config, false)
	if config.InstallSource != InstallSourceCloudImage {
		t.Fatalf("resolved %q, want %q", config.InstallSource, InstallSourceCloudImage)
	}
	if args := qemuUbuntuBuildArgs(config, "/wrapper.sh"); !slices.Contains(args, "--install-source") {
		t.Errorf("the wrapper argv lacks the resolved cloud image source: %v", args)
	}
	serial, _, err := ubuntuCloudImagePin(config.Arch)
	if err != nil {
		t.Fatal(err)
	}
	cloudImage := ubuntuCloudImageCacheName(config.Arch, serial)
	found := false
	for _, dep := range getWebFileDependencies() {
		if webFileDependencyMatchesVMConfig(dep, config) && filepath.Base(dep.LocalPath) == cloudImage {
			found = true
		}
	}
	if !found {
		t.Errorf("the default server build does not download the cloud image %s", cloudImage)
	}

	// An installer artifact from before the new default is rebuilt, not reused.
	artifact := filepath.Join(t.TempDir(), "qemu-ubuntu-server-packer-amd64.qcow2")
	config.ExpectedBuildArtifacts = []string{artifact}
	writeTestFile(t, artifact, "image")
	if err := markBuildArtifactsCompleteWithInstallSource([]string{artifact}, false, ""); err != nil {
		t.Fatal(err)
	}
	if reuse, err := checkIfBuildArtifactsExist(config); err != nil || reuse {
		t.Errorf("reuse of the installer artifact for the cloud image default = %v, %v; want false", reuse, err)
	}

	t.Setenv(LegacyBuildDefaultsEnvVar, "1")
	if source := ResolveInstallSource(defaultsTestConfig("server", "amd64"), false); source != "" {
		t.Errorf("with %s=1 resolved %q, want the installer", LegacyBuildDefaultsEnvVar, source)
	}
}

// Golden renderings of the new defaults: the templates evaluated with the
// environment the resolver gives the wrapper. Regenerate with
// SAILWRIGHT_UPDATE_DEFAULTS_GOLDEN=1 after a deliberate change of the defaults
// or of the templates; see testdata/qemu-argv/README.md.
const (
	linuxQemuDefaultsFixtureDir    = qemuArgvFixtureDir + "/linux-defaults"
	linuxQemuDefaultsGoldenEnvVar  = "SAILWRIGHT_UPDATE_DEFAULTS_GOLDEN"
	linuxQemuDefaultsInstallerExpr = "jsonencode({inputs = %s, cloudinit = local.cloudinit_commands, apt_base = local.apt_base_commands, finalize = local.finalize_commands, fstrim_provisioner = var.perf_fstrim})"
	// meta_data is left out: its instance-id is new for every rendering.
	linuxQemuDefaultsCloudImageExpr = "jsonencode({qemu_args = local.qemu_args[var.arch], source = local.qemu_source, user_data = local.user_data, network_config = local.network_config, cloudinit = local.cloudinit_commands, apt_base = local.apt_base_commands, apt_upgrade = local.apt_upgrade_commands, packages = local.base_packages, environment = local.finalize_environment, fstrim_provisioner = var.perf_fstrim})"
	// The cloud image desktop adds its desktop install to the server expression.
	linuxQemuDefaultsCloudImageDesktopExpr = "jsonencode({qemu_args = local.qemu_args[var.arch], source = local.qemu_source, user_data = local.user_data, network_config = local.network_config, cloudinit = local.cloudinit_commands, apt_base = local.apt_base_commands, apt_upgrade = local.apt_upgrade_commands, packages = local.base_packages, apt_desktop = local.apt_desktop_commands, environment = local.finalize_environment, fstrim_provisioner = var.perf_fstrim})"
)

func envMap(env []string) map[string]string {
	values := map[string]string{}
	for _, entry := range env {
		name, value, _ := strings.Cut(entry, "=")
		values[name] = value
	}
	return values
}

// Assert the actual bindings before substituting the fixture marker.
func normalizeCloudImageDesktopLoopback(t *testing.T, rendering map[string]any) {
	t.Helper()
	const marker = "${IPV4_LOOPBACK}"
	loopback := net.IPv4(127, 0, 0, 1).String()
	source, _ := rendering["source"].(map[string]any)
	if address := source["vnc_bind_address"]; address != loopback {
		t.Fatalf("VNC bind address = %v, want IPv4 loopback", address)
	}
	source["vnc_bind_address"] = marker

	wantForward := "user,id=user.0,hostfwd=tcp:" + loopback + ":{{ .SSHHostPort }}-:22"
	qemuArgs, _ := rendering["qemu_args"].([]any)
	for _, entry := range qemuArgs {
		arg, ok := entry.([]any)
		if ok && len(arg) == 2 && arg[0] == "-netdev" && arg[1] == wantForward {
			arg[1] = strings.Replace(wantForward, loopback, marker, 1)
			return
		}
	}
	t.Fatal("QEMU arguments lack the IPv4 loopback SSH forward")
}

func TestLinuxQemuUbuntuDefaultsMatchGolden(t *testing.T) {
	t.Parallel()
	requirePacker(t)

	cases := loadQemuArgvCases(t)
	inputs := strings.TrimSuffix(strings.TrimPrefix(ubuntuQemuInputsExpression, "jsonencode("), ")")
	// source is the --install-source of the case; empty means the default.
	for _, tc := range []struct{ name, ubuntuType, arch, source string }{
		{"server-cloudimg-amd64", "server", "amd64", ""},
		{"server-cloudimg-arm64", "server", "arm64", ""},
		{"desktop-amd64", "desktop", "amd64", InstallSourceInstaller},
		{"desktop-arm64", "desktop", "arm64", InstallSourceInstaller},
		{"desktop-cloudimg-amd64", "desktop", "amd64", ""},
		{"desktop-cloudimg-arm64", "desktop", "arm64", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			config := defaultsTestConfig(tc.ubuntuType, tc.arch)
			config.InstallSource = tc.source
			source, env := linuxQemuUbuntuDefaults(config, tc.source != "", noEnv)
			var raw string
			var err error
			if NormalizedInstallSource(source) == InstallSourceCloudImage {
				vars, expr := cloudImageTemplateVars("linux", tc.arch, tc.arch, nil), linuxQemuDefaultsCloudImageExpr
				if tc.ubuntuType == "desktop" {
					vars = cloudImageTemplateVars("linux", tc.arch, tc.arch, map[string]string{
						"ubuntu_type":          "desktop",
						"artifact_output_path": "/cache/ubuntu/qemu-ubuntu-desktop-packer-" + tc.arch + ".qcow2",
					})
					expr = linuxQemuDefaultsCloudImageDesktopExpr
				}
				raw, err = evalCloudImageTemplateWithEnv(t, vars, envMap(env), expr)
			} else {
				golden := cases.find(t, "linux-"+tc.arch+"-kvm-"+tc.ubuntuType)
				raw, err = evalUbuntuQemuExpression(t, cases, golden, nil, envMap(env), strings.Replace(linuxQemuDefaultsInstallerExpr, "%s", inputs, 1))
			}
			if err != nil {
				t.Fatal(err)
			}
			var rendering map[string]any
			if err := json.Unmarshal([]byte(raw), &rendering); err != nil {
				t.Fatalf("decode %q: %v", raw, err)
			}
			if source == InstallSourceCloudImage && tc.ubuntuType == "desktop" {
				normalizeCloudImageDesktopLoopback(t, rendering)
			}
			got, err := json.MarshalIndent(map[string]any{
				"install_source": NormalizedInstallSource(source),
				"env":            env,
				"rendering":      rendering,
			}, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, '\n')

			path := linuxQemuDefaultsFixtureDir + "/" + tc.name + ".json"
			if os.Getenv(linuxQemuDefaultsGoldenEnvVar) == "1" {
				if err := os.WriteFile(repoPath(t, path), got, 0o600); err != nil {
					t.Fatal(err)
				}
				return
			}
			if want := readRepoFile(t, path); string(got) != want {
				t.Errorf("rendering with the Linux QEMU defaults differs from %s (regenerate with %s=1 after a deliberate change)\n got: %s", path, linuxQemuDefaultsGoldenEnvVar, got)
			}
		})
	}
}

// The benchmark adapter runs the Packer wrapper directly, so the build defaults
// matrix spells out every switch sailwright build sets. Keep its defaults-*
// variants equal to the resolver and its legacy-* variants equal to the opt-out.
func TestBuildDefaultsMatrixMatchesTheResolver(t *testing.T) {
	t.Parallel()

	var matrix struct {
		Variants []struct {
			Name     string         `json:"name"`
			Switches map[string]any `json:"switches"`
		} `json:"variants"`
	}
	if err := json.Unmarshal([]byte(readRepoFile(t, "docs/benchmarks/qemu-linux-build/matrix-cp4-defaults.json")), &matrix); err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, variant := range matrix.Variants {
		legacy := strings.HasPrefix(variant.Name, "legacy-")
		if !legacy && !strings.HasPrefix(variant.Name, "defaults-") {
			continue
		}
		checked++
		t.Run(variant.Name, func(t *testing.T) {
			config := defaultsTestConfig(variant.Switches["ubuntu_type"].(string), variant.Switches["arch"].(string))
			config.LegacyBuildDefaults = legacy
			// The historical defaults-desktop variant measured the installer.
			if variant.Name == "defaults-desktop" {
				config.InstallSource = InstallSourceInstaller
			}
			source, env := linuxQemuUbuntuDefaults(config, config.InstallSource != "", noEnv)

			if got := variant.Switches["install_source"]; got != NormalizedInstallSource(source) {
				t.Errorf("install_source %v, the resolver uses %q", got, NormalizedInstallSource(source))
			}
			if legacy {
				// The opt-out sets no switch; the adapter pins the historical defaults.
				if len(env) != 0 {
					t.Errorf("--legacy-defaults sets %q, want no switches", env)
				}
				return
			}
			var switches []string
			for name, value := range variant.Switches {
				if strings.HasPrefix(name, "perf_") {
					switches = append(switches, "PKR_VAR_"+name+"="+fmt.Sprint(value))
				}
			}
			want := slices.Clone(env)
			slices.Sort(switches)
			slices.Sort(want)
			if !slices.Equal(switches, want) {
				t.Errorf("perf switches\n matrix   %q\n resolver %q", switches, want)
			}
		})
	}
	if checked != 3 {
		t.Errorf("checked %d defaults-* and legacy-* variants, want 3", checked)
	}
}

type benchMatrixVariant struct {
	Name     string         `json:"name"`
	Switches map[string]any `json:"switches"`
}

func readBenchMatrixVariants(t *testing.T, name string) []benchMatrixVariant {
	t.Helper()
	var matrix struct {
		Variants []benchMatrixVariant `json:"variants"`
	}
	if err := json.Unmarshal([]byte(readRepoFile(t, "docs/benchmarks/qemu-linux-build/"+name)), &matrix); err != nil {
		t.Fatal(err)
	}
	return matrix.Variants
}

// Each desktop matrix spells out the switches for both explicit install
// sources. The latest amd64 cloud-image variant also matches the implicit default.
func TestDesktopInstallSourceMatricesMatchTheResolver(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ matrix, arch, accelerator string }{
		{"matrix-cp4-desktop-cloudimg.json", "amd64", "kvm"},
		{"matrix-cp4-desktop-cloudimg-arm64.json", "arm64", "tcg"},
		{"matrix-cp5-desktop-cloudimg.json", "amd64", "kvm"},
	} {
		variants := readBenchMatrixVariants(t, tc.matrix)
		var names []string
		for _, variant := range variants {
			names = append(names, variant.Name)
			t.Run(tc.matrix+"/"+variant.Name, func(t *testing.T) {
				source, _ := variant.Switches["install_source"].(string)
				for name, want := range map[string]any{"arch": tc.arch, "ubuntu_type": "desktop", "accelerator": tc.accelerator,
					"install_source": strings.TrimSuffix(variant.Name, "-desktop"), "apt_proxy": "off"} {
					if got := variant.Switches[name]; got != want {
						t.Errorf("%s = %v, want %v", name, got, want)
					}
				}

				config := defaultsTestConfig("desktop", tc.arch)
				config.InstallSource = source
				resolved, env := linuxQemuUbuntuDefaults(config, true, noEnv)
				if NormalizedInstallSource(resolved) != source {
					t.Errorf("the resolver uses %q for an explicit %q", NormalizedInstallSource(resolved), source)
				}
				var switches []string
				for name, value := range variant.Switches {
					if strings.HasPrefix(name, "perf_") {
						switches = append(switches, "PKR_VAR_"+name+"="+fmt.Sprint(value))
					}
				}
				want := slices.Clone(env)
				slices.Sort(switches)
				slices.Sort(want)
				if !slices.Equal(switches, want) {
					t.Errorf("perf switches\n matrix   %q\n resolver %q", switches, want)
				}
				if tc.matrix == "matrix-cp5-desktop-cloudimg.json" && source == InstallSourceCloudImage {
					config.InstallSource = ""
					defaultSource, defaultEnv := linuxQemuUbuntuDefaults(config, false, noEnv)
					if defaultSource != resolved || !slices.Equal(defaultEnv, env) {
						t.Errorf("implicit amd64 desktop resolves to %q with %q, want %q with %q", defaultSource, defaultEnv, resolved, env)
					}
				}
			})
		}
		if !slices.Equal(names, []string{"cloudimg-desktop", "installer-desktop"}) {
			t.Errorf("%s variants %q, want cloudimg-desktop and installer-desktop", tc.matrix, names)
		}
	}

	// The amd64 installer desktop repeats the checked defaults-desktop variant.
	var defaultsDesktop, installerDesktop map[string]any
	for _, variant := range readBenchMatrixVariants(t, "matrix-cp4-defaults.json") {
		if variant.Name == "defaults-desktop" {
			defaultsDesktop = variant.Switches
		}
	}
	for _, variant := range readBenchMatrixVariants(t, "matrix-cp4-desktop-cloudimg.json") {
		if variant.Name == "installer-desktop" {
			installerDesktop = variant.Switches
		}
	}
	if defaultsDesktop == nil || !reflect.DeepEqual(installerDesktop, defaultsDesktop) {
		t.Errorf("installer-desktop %v differs from defaults-desktop %v", installerDesktop, defaultsDesktop)
	}
}

func TestUbuntuQemuPublishedBenchVariantsRenderHistoricalSettings(t *testing.T) {
	t.Parallel()
	requirePacker(t)
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is required to translate benchmark switches")
	}

	// Compare the adapter's pinned environment with the benchmark environment
	// before pinning, which passed just the explicit perf settings and enabled
	// validation for both of these variants.
	const script = `
import json
import sys
from scripts.bench.adapters.packer_qemu_ubuntu import FORCED_ENV, PackerQemuUbuntu
from scripts.bench.core import load_matrix

adapter = PackerQemuUbuntu()
variants = {}
for variant in load_matrix(sys.argv[1]).variants:
    if variant.name not in sys.argv[2:]:
        continue
    before_pins = {
        "PKR_VAR_" + key: json.dumps(value) if isinstance(value, bool) else str(value)
        for key, value in variant.switches.items() if key.startswith("perf_")
    }
    variants[variant.name] = {
        "historical": {"PKR_VAR_perf_validate": "true", **before_pins},
        "pinned": {**FORCED_ENV, **adapter.translate(variant.switches).env},
    }
print(json.dumps(variants))
`
	// #nosec G204 -- fixed Python code and paths to checked-in test inputs.
	cmd := exec.Command("python3", "-EsB", "-c", script,
		"docs/benchmarks/qemu-linux-build/matrix-cp4-amd64.json", "baseline", "c1-a-batch-apt")
	cmd.Dir = repoPath(t, ".")
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("translate published benchmark variants: %v\n%s", err, output)
	}
	var variants map[string]struct {
		Historical map[string]string
		Pinned     map[string]string
	}
	if err := json.Unmarshal(output, &variants); err != nil {
		t.Fatal(err)
	}

	cases := loadQemuArgvCases(t)
	baseline := cases.find(t, "linux-amd64-kvm-server")
	inputs := strings.TrimSuffix(strings.TrimPrefix(ubuntuQemuInputsExpression, "jsonencode("), ")")
	installerExpression := fmt.Sprintf(linuxQemuDefaultsInstallerExpr, inputs)
	for _, name := range []string{"baseline", "c1-a-batch-apt"} {
		t.Run(name, func(t *testing.T) {
			env, ok := variants[name]
			if !ok {
				t.Fatal("published variant is missing")
			}
			render := func(env map[string]string) string {
				t.Helper()
				var raw string
				var err error
				if name == "baseline" {
					raw, err = evalUbuntuQemuExpression(t, cases, baseline, nil, env, installerExpression)
				} else {
					raw, err = evalCloudImageTemplateWithEnv(t, cloudImageTemplateVars("linux", "amd64", "amd64", nil), env, linuxQemuDefaultsCloudImageExpr)
				}
				if err != nil {
					t.Fatal(err)
				}
				return raw
			}
			got := render(env.Pinned)
			if want := render(env.Historical); got != want {
				t.Fatalf("pinned settings changed the historical rendering\nwant: %s\ngot:  %s", want, got)
			}
			if name == "baseline" {
				rendered := decodeQemuInputs(t, got)
				if !reflect.DeepEqual(rendered["inputs"], goldenQemuInputs(t, baseline.Name)) {
					t.Errorf("pinned installer inputs differ from the historical golden fixture\ninputs: %v", rendered["inputs"])
				}
			}
		})
	}
}
