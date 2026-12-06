package build

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const (
	ubuntuQemuSeedDir     = "build/packer/linux/ubuntu/cloud-init"
	ubuntuQemuSeedFixture = "pkg/build/testdata/qemu-user-data"
)

func writeQemuTestFile(t *testing.T, root, name, content string, mode os.FileMode) {
	t.Helper()

	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func copyUbuntuQemuSeedAssets(t *testing.T, root string) {
	t.Helper()

	for _, file := range []string{"qemu-server/user-data.pkrtpl", "qemu-server/meta-data", "qemu-desktop/meta-data"} {
		path := ubuntuQemuSeedDir + "/" + file
		writeQemuTestFile(t, root, path, readRepoFile(t, path), 0o600)
	}
}

func evalUbuntuQemuJSON(t *testing.T, caseName string, vars, env map[string]string, expression string) map[string]any {
	t.Helper()

	cases := loadQemuArgvCases(t)
	raw, err := evalUbuntuQemuExpression(t, cases, cases.find(t, caseName), vars, env, "jsonencode("+expression+")")
	if err != nil {
		t.Fatal(err)
	}
	return decodeQemuInputs(t, raw)
}

func TestUbuntuQemuCloudInitMatchesGolden(t *testing.T) {
	t.Parallel()

	for _, arch := range []string{"amd64", "arm64"} {
		for _, variant := range []string{"server", "desktop"} {
			t.Run(arch+"/"+variant, func(t *testing.T) {
				t.Parallel()
				actual := evalUbuntuQemuJSON(t, "linux-"+arch+"-tcg-"+variant, nil, nil,
					`{user_data = local.user_data, cd_content = local.qemu_source.cd_content}`)
				golden := readRepoFile(t, ubuntuQemuSeedFixture+"/"+variant+".yaml")
				if actual["user_data"] != golden {
					t.Errorf("rendered user-data differs from the original %s file", variant)
				}
				cdContent := actual["cd_content"].(map[string]any)
				if arch == "amd64" {
					metaData := readRepoFile(t, ubuntuQemuSeedDir+"/qemu-"+variant+"/meta-data")
					if len(cdContent) != 2 || cdContent["user-data"] != golden || cdContent["meta-data"] != metaData {
						t.Error("Packer cd_content differs from the original seed files")
					}
				} else if len(cdContent) != 0 {
					t.Error("arm64 uses the explicit virtio-blk seed drive and should omit the Packer CD")
				}
			})
		}
	}
}

func TestUbuntuQemuAutoinstallSwitches(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		value string
		from  string
		to    string
	}{
		{"perf_minimal_source", "true", "", "  source:\n    id: ubuntu-server-minimal\n"},
		{"perf_autoinstall_virtual_kernel", "true", "", "  kernel:\n    package: linux-virtual\n"},
		{"perf_skip_optional_software", "true", "", "  drivers:\n    install: false\n  codecs:\n    install: false\n  oem:\n    install: false\n"},
		{"perf_disable_dhcp6", "true", "dhcp6: true", "dhcp6: false"},
		{"perf_apt_proxy", ubuntuQemuTestAptProxy, "    geoip: false\n", "    geoip: false\n    proxy: \"" + ubuntuQemuTestAptProxy + "\"\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			for _, variant := range []string{"server", "desktop"} {
				golden := readRepoFile(t, ubuntuQemuSeedFixture+"/"+variant+".yaml")
				want := golden + tc.to
				if tc.from != "" {
					want = strings.Replace(golden, tc.from, tc.to, 1)
				}
				for _, arch := range []string{"amd64", "arm64"} {
					caseName := "linux-" + arch + "-tcg-" + variant
					got := evalUbuntuQemuJSON(t, caseName, map[string]string{tc.name: tc.value}, nil,
						`{user_data = local.user_data}`)
					if got["user_data"] != want {
						t.Errorf("%s user-data with %s differs from expected:\n%s", caseName, tc.name, got["user_data"])
					}
				}
			}
		})
	}
}

func TestUbuntuQemuWrappersRenderArm64Seed(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the Ubuntu wrappers need a Unix shell")
	}
	packer := requirePacker(t)
	if _, err := exec.LookPath("xorriso"); err != nil {
		t.Skip("xorriso is needed to create and extract the arm64 seed")
	}

	for script, host := range map[string]string{
		ubuntuQemuScriptPath:      "Linux",
		ubuntuMacOSQemuScriptPath: "Darwin",
	} {
		for _, variant := range []string{"server", "desktop"} {
			t.Run(host+"/"+variant, func(t *testing.T) {
				t.Parallel()

				root := t.TempDir()
				wrapper := readRepoFile(t, script)
				writeTemplateInto(t, root, readRepoFile(t, ubuntuQemuTemplatePath))
				writeQemuTestFile(t, root, script, wrapper, 0o600)
				helper := ubuntuQemuSeedDir + "/qemu-server/create-cidata.sh"
				writeQemuTestFile(t, root, helper, readRepoFile(t, helper), 0o600)
				writeQemuTestFile(t, root, "scripts/macos/download-arm64-uefi.sh", "exit 0\n", 0o600)
				version, ok := textBetween(wrapper, "UBUNTU_LIVE_SERVER_ARM64_VERSION=\"", "\"")
				if !ok {
					t.Fatal("no ARM64 ISO version in wrapper")
				}
				checksum, ok := textBetween(wrapper, "UBUNTU_LIVE_SERVER_ARM64_SHA256=\"", "\"")
				if !ok {
					t.Fatal("no ARM64 ISO checksum in wrapper")
				}
				writeQemuTestFile(t, root, fmt.Sprintf("cache/linux/ubuntu-%s-live-server-arm64.iso", version), "fixture", 0o600)
				for _, firmware := range []string{"AAVMF_CODE.no-secboot.fd", "AAVMF_VARS.fd"} {
					writeQemuTestFile(t, root, "cache/qemu-uefi/usr/share/AAVMF/"+firmware, "fixture", 0o600)
				}
				const shim = `#!/usr/bin/env bash
case "${0##*/}" in
    uname) if [[ "$1" == -s ]]; then echo "$TEST_HOST_OS"; else echo x86_64; fi ;;
    stat) echo 2500000000 ;;
    sha256sum|shasum) echo "$TEST_ISO_CHECKSUM fixture" ;;
    qemu-img) exit 0 ;;
    packer)
        case "$1" in
            init) exit 0 ;;
            console) printf '%s\n' "$@" > "$TEST_CONSOLE_ARGS"; exec "$TEST_PACKER" "$@" ;;
            build) printf '%s\n' "$@" > "$TEST_BUILD_ARGS" ;;
            *) exit 99 ;;
        esac ;;
    *) exit 99 ;;
esac
`
				for _, name := range []string{"uname", "stat", "sha256sum", "shasum", "qemu-img", "packer", "curl"} {
					writeQemuTestFile(t, root, "bin/"+name, shim, 0o700)
				}
				for _, toggle := range []string{"false", "true"} {
					t.Run("minimal="+toggle, func(t *testing.T) {
						dir := t.TempDir()
						consoleArgs := filepath.Join(dir, "console.args")
						buildArgs := filepath.Join(dir, "build.args")
						cmd := exec.Command("bash", script, "--project-root", root, "--arch", "arm64", "--ubuntu-type", variant)
						cmd.Dir = root
						cmd.Env = packerConsoleEnv(t, map[string]string{
							"PATH":                     filepath.Join(root, "bin") + string(os.PathListSeparator) + os.Getenv("PATH"),
							"DEV_ALCHEMY_APP_DATA_DIR": root,
							"DEV_ALCHEMY_QEMU_FORCE_SOFTWARE_EMULATION": "true",
							"TEST_HOST_OS":                host,
							"TEST_ISO_CHECKSUM":           checksum,
							"TEST_PACKER":                 packer,
							"TEST_CONSOLE_ARGS":           consoleArgs,
							"TEST_BUILD_ARGS":             buildArgs,
							"PKR_VAR_perf_minimal_source": toggle,
						})
						if output, err := cmd.CombinedOutput(); err != nil {
							t.Fatalf("wrapper failed: %v\n%s", err, output)
						}
						read := func(path string) string {
							data, err := os.ReadFile(path)
							if err != nil {
								t.Fatal(err)
							}
							return string(data)
						}
						if strings.TrimPrefix(read(consoleArgs), "console\n") != strings.TrimPrefix(read(buildArgs), "build\n") {
							t.Error("wrapper gave the seed renderer and build different Packer arguments")
						}
						iso := filepath.Join(root, ubuntuQemuSeedDir, "qemu-"+variant, "cidata.iso")
						extract := filepath.Join(dir, "seed")
						cmd = exec.Command("xorriso", "-osirrox", "on", "-indev", iso, "-extract", "/", extract)
						if output, err := cmd.CombinedOutput(); err != nil {
							t.Fatalf("extracting seed: %v\n%s", err, output)
						}
						amd64 := evalUbuntuQemuJSON(t, "linux-amd64-tcg-"+variant, nil,
							map[string]string{"PKR_VAR_perf_minimal_source": toggle}, "local.qemu_source.cd_content")
						for _, file := range []string{"user-data", "meta-data"} {
							if actual := read(filepath.Join(extract, file)); actual != amd64[file] {
								t.Errorf("arm64 seed %s differs from amd64 cd_content", file)
							}
						}
					})
				}
			})
		}
	}
}
