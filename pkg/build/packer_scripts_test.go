package build

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const (
	ubuntuQemuScriptPath         = "build/packer/linux/ubuntu/linux-ubuntu-qemu.sh"
	ubuntuMacOSQemuScriptPath    = "build/packer/linux/ubuntu/linux-ubuntu-on-macos.sh"
	windowsQemuScriptPath        = "build/packer/windows/windows11-qemu.sh"
	windowsAutounattendIsoPath   = "scripts/macos/create-win11-autounattend-iso.sh"
	linuxDependencyInstallerPath = "scripts/linux/sailwright-install-dependencies.sh"
	arm64UefiDownloadScriptPath  = "scripts/macos/download-arm64-uefi.sh"
)

func TestUbuntuQemuWrapperScriptsUseSharedTemplate(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		scriptPath string
		hostOS     string
	}{
		{scriptPath: ubuntuMacOSQemuScriptPath, hostOS: "darwin"},
		{scriptPath: ubuntuQemuScriptPath, hostOS: "linux"},
	} {
		t.Run(filepath.Base(tc.scriptPath), func(t *testing.T) {
			t.Parallel()

			got := readRepoFile(t, tc.scriptPath)
			if !strings.Contains(got, `packer_file="`+ubuntuQemuTemplatePath+`"`) {
				t.Errorf("expected script %q to use the shared QEMU Packer template", tc.scriptPath)
			}
			if !strings.Contains(got, `-var "host_os=`+tc.hostOS+`"`) {
				t.Errorf("expected script %q to pass host_os=%s", tc.scriptPath, tc.hostOS)
			}
			if !strings.Contains(got, `-var "host_arch=$host_arch"`) {
				t.Errorf("expected script %q to pass the detected host architecture", tc.scriptPath)
			}
			if !strings.Contains(got, `-var "artifact_output_path=$artifact_output_path"`) {
				t.Errorf("expected script %q to pass an optional staged artifact output path", tc.scriptPath)
			}
		})
	}
}

func TestUbuntuMacOSQemuWrapperSupportsPackerStartOnlyProbe(t *testing.T) {
	t.Parallel()

	got := readRepoFile(t, ubuntuMacOSQemuScriptPath)
	assertContainsAll(t, ubuntuMacOSQemuScriptPath, got,
		`DEV_ALCHEMY_PACKER_START_ONLY`,
		`--packer-start-only`,
		`run_packer_build_start_only`,
		`Using isolated cache directory for start-only Packer probe`,
		`mktemp -d "/tmp/da-pc.XXXXXX"`,
		`build_output_dir="$effective_cache_dir/o"`,
		`-var "cache_dir=$effective_cache_dir"`,
	)
	if strings.Contains(got, `.XXXXXX.log`) {
		t.Errorf("expected %q not to use mktemp templates with a suffix after XXXXXX; BSD mktemp does not support them", ubuntuMacOSQemuScriptPath)
	}
}

func TestUbuntuQemuWrapperMachineReadableOutputIsOptIn(t *testing.T) {
	t.Parallel()

	got := readRepoFile(t, ubuntuQemuScriptPath)
	assertContainsAll(t, ubuntuQemuScriptPath, got,
		"packer_build_flags=()",
		`if is_truthy "${DEV_ALCHEMY_PACKER_MACHINE_READABLE:-}"; then`,
		"packer_build_flags+=(-machine-readable)",
		`packer build "${packer_build_flags[@]}" "${packer_args[@]}" "$packer_file"`,
	)
	if n := strings.Count(got, "-machine-readable"); n != 1 {
		t.Errorf("expected %q to add -machine-readable only behind the opt-in, found %d occurrences", ubuntuQemuScriptPath, n)
	}
}

func TestWindowsQemuScriptPassesSharedTemplateVariables(t *testing.T) {
	t.Parallel()

	assertContainsAll(t, windowsQemuScriptPath, readRepoFile(t, windowsQemuScriptPath),
		`packer_file="`+windowsQemuTemplatePath+`"`,
		`-var "host_os=${host_os}"`,
		`-var "host_arch=${host_arch}"`,
		`-var "use_hardware_acceleration=${use_hardware_acceleration}"`,
		`-var "cache_dir=${effective_cache_dir}"`,
		`-var "artifact_output_path=${artifact_output_path}"`,
		`DEV_ALCHEMY_PACKER_START_ONLY`,
		`--packer-start-only`,
		`run_packer_build_start_only`,
		`Using isolated cache directory for start-only Packer probe`,
	)
}

func TestWindowsQemuScriptPreparesVirtioIsoAndArm64Firmware(t *testing.T) {
	t.Parallel()

	got := readRepoFile(t, windowsQemuScriptPath)
	virtioDownload := `bash "${project_root}/scripts/macos/download-virtio-win-iso.sh"`
	if !strings.Contains(got, virtioDownload) {
		t.Errorf("expected script %q to download the virtio-win ISO", windowsQemuScriptPath)
	}

	arm64Block, ok := textBetween(got, `if [[ "$arch" == "arm64" ]]; then`, `echo "Creating QCOW2 disk image..."`)
	if !ok {
		t.Fatalf("failed to locate ARM64-specific block in script %q", windowsQemuScriptPath)
	}
	if strings.Contains(arm64Block, virtioDownload) {
		t.Errorf("expected script %q to download virtio-win outside the ARM64-only block", windowsQemuScriptPath)
	}
	assertContainsAll(t, "ARM64-specific block in "+windowsQemuScriptPath, arm64Block,
		`qemu-uefi/usr/share/AAVMF/AAVMF_CODE.no-secboot.fd`,
		`qemu-uefi/usr/share/AAVMF/AAVMF_VARS.fd`,
	)
}

func TestWindowsQemuHostWrapperScriptsDelegateToSharedScript(t *testing.T) {
	t.Parallel()

	for _, scriptPath := range []string{
		"build/packer/windows/windows11-on-macos.sh",
		"build/packer/windows/windows11-on-linux.sh",
	} {
		t.Run(filepath.Base(scriptPath), func(t *testing.T) {
			t.Parallel()

			assertContainsAll(t, "wrapper script "+scriptPath, readRepoFile(t, scriptPath), filepath.Base(windowsQemuScriptPath))
		})
	}
}

func TestWindowsArm64UnattendIsoScriptUsesUDFCapableExtraction(t *testing.T) {
	t.Parallel()

	got := readRepoFile(t, windowsAutounattendIsoPath)
	assertContainsAll(t, windowsAutounattendIsoPath, got,
		`extract_windows_source_iso`,
		`try_extract_windows_source_iso`,
		`windows_source_extraction_is_complete`,
		`command -v 7z`,
		`command -v 7zz`,
		`command -v bsdtar`,
		`tar_supports_libarchive`,
		`hdiutil attach -readonly`,
		`find_extracted_efisys_bin`,
		`Windows 11 ARM64 source ISO extraction appears incomplete.`,
		`-append_partition 2 0xef "$efisys_bin_path"`,
	)
	if strings.Contains(got, `xorriso -osirrox on`) {
		t.Errorf("expected %q not to use xorriso for source ISO extraction; Windows media is UDF", windowsAutounattendIsoPath)
	}
}

func TestLinuxDependencyInstallerIncludesWindowsIsoExtractionTools(t *testing.T) {
	t.Parallel()

	assertContainsAll(t, linuxDependencyInstallerPath, readRepoFile(t, linuxDependencyInstallerPath),
		`apt-cache show 7zip`,
		`p7zip-full`,
		`libarchive-tools`,
		`xorriso`,
	)
}

// The shell fallback must pick the same Python as resolvePythonVenvCommand,
// or it fails in pip on macOS where /usr/bin/python3 is 3.9.
func TestWindowsQemuScriptRequiresSupportedPython(t *testing.T) {
	t.Parallel()

	got := readRepoFile(t, windowsQemuScriptPath)
	assertContainsAll(t, windowsQemuScriptPath, got,
		fmt.Sprintf(`sys.version_info < (3, %d)`, minPythonMinor),
		`candidates=(python3 python3.14 python3.13 python3.12 python3.11 python3.10 python)`,
		`candidates+=(/opt/homebrew/bin/python3 /usr/local/bin/python3)`,
		`python_is_supported .venv/bin/python3`,
		`"$python_bin" -m venv .venv`,
	)
	if strings.Contains(got, "python3 -m venv") {
		t.Errorf("expected %q to create the venv with the resolved interpreter, not python3", windowsQemuScriptPath)
	}
}

func TestArm64UefiDownloadScriptUsesSamePinAsGo(t *testing.T) {
	t.Parallel()

	got := readRepoFile(t, arm64UefiDownloadScriptPath)
	assertContainsAll(t, arm64UefiDownloadScriptPath, got,
		`QEMU_EFI_AARCH64_VERSION="`+qemuEfiAarch64Version+`"`,
		`QEMU_EFI_AARCH64_SHA256="`+qemuEfiAarch64SHA256+`"`,
		`QEMU_EFI_AARCH64_SNAPSHOT_TIMESTAMP="`+qemuEfiAarch64SnapshotTimestamp+`"`,
		`pool/main/e/edk2/qemu-efi-aarch64_${QEMU_EFI_AARCH64_VERSION}_all.deb`,
		`.qemu-efi-aarch64.sha256`,
		`tmp_deb="$(mktemp "${DEB_PATH}.XXXXXX")"`,
	)
	if strings.Contains(got, "Packages.gz") {
		t.Errorf("expected %q not to resolve the latest firmware from the Debian index", arm64UefiDownloadScriptPath)
	}
}

// Renovate's shared regex captures a quoted hex value on the line after the version as
// its digest. The comment below each qemu-efi-aarch64 version keeps the SHA-256 out of
// that match; reformatting or deleting it would let Renovate treat the SHA-256 as a digest.
func TestRenovateDoesNotCaptureQemuEfiAarch64SHA256AsDigest(t *testing.T) {
	t.Parallel()

	var config struct {
		CustomManagers []struct {
			MatchStrings []string `json:"matchStrings"`
		} `json:"customManagers"`
	}
	if err := json.Unmarshal([]byte(readRepoFile(t, "renovate.json")), &config); err != nil {
		t.Fatalf("failed to parse renovate.json: %v", err)
	}

	for _, path := range []string{"pkg/build/dependencies.go", arm64UefiDownloadScriptPath} {
		content := readRepoFile(t, path)
		matched := false
		for _, manager := range config.CustomManagers {
			for _, matchString := range manager.MatchStrings {
				pattern, err := regexp.Compile(matchString)
				if err != nil {
					continue
				}
				for _, match := range pattern.FindAllStringSubmatch(content, -1) {
					depName := pattern.SubexpIndex("depName")
					digest := pattern.SubexpIndex("currentDigest")
					if depName < 0 || match[depName] != "qemu-efi-aarch64" {
						continue
					}
					matched = true
					if digest >= 0 && match[digest] != "" {
						t.Errorf("%s: Renovate captures %q as the qemu-efi-aarch64 digest; keep the comment directly below the version", path, match[digest])
					}
				}
			}
		}
		if !matched {
			t.Errorf("%s: no Renovate matchString finds the qemu-efi-aarch64 version", path)
		}
	}
}
