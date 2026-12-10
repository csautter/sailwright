package build

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	ubuntuCloudImageTemplatePath = "build/packer/linux/ubuntu/linux-ubuntu-qemu-cloudimg.pkr.hcl"
	ubuntuCloudImageSeedDir      = ubuntuQemuSeedDir + "/qemu-cloudimg"
)

// cloudImageTemplateVars returns the variables the wrappers pass to the cloud image
// template, with the scratch paths replaced by fixed test values.
func cloudImageTemplateVars(hostOS, hostArch, arch string, extra map[string]string) map[string]string {
	vars := map[string]string{
		"host_os":                   hostOS,
		"host_arch":                 hostArch,
		"arch":                      arch,
		"use_hardware_acceleration": "true",
		"is_ci":                     "false",
		"cache_dir":                 "/cache",
		"build_output_dir":          "/out",
		"qmp_socket_path":           "/qmp.sock",
		"artifact_output_path":      "/cache/ubuntu/qemu-ubuntu-server-packer-" + arch + ".qcow2",
		"iso_url":                   "/cache/linux/cloud.img",
		"iso_checksum":              "sha256:" + strings.Repeat("0", 64),
		"cidata_iso_path":           "/seed/cidata.iso",
		"ubuntu_type":               "server",
		"headless":                  "true",
		"vnc_port":                  "5959",
		"cpus":                      "4",
		"memory":                    "4096",
	}
	for key, value := range extra {
		vars[key] = value
	}
	return vars
}

// evalCloudImageTemplate evaluates expression with packer console on the cloud
// image template.
func evalCloudImageTemplate(t *testing.T, vars map[string]string, expression string) (string, error) {
	t.Helper()

	return evalCloudImageTemplateWithEnv(t, vars, nil, expression)
}

// evalCloudImageTemplateWithEnv is evalCloudImageTemplate with extra environment,
// such as the PKR_VAR_* defaults the build passes to the wrapper.
func evalCloudImageTemplateWithEnv(t *testing.T, vars, env map[string]string, expression string) (string, error) {
	t.Helper()

	packer := requirePacker(t)
	keys := make([]string, 0, len(vars))
	for key := range vars {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	args := []string{"console"}
	for _, key := range keys {
		args = append(args, "-var", key+"="+vars[key])
	}
	args = append(args, ubuntuCloudImageTemplatePath)

	// #nosec G204 -- fixed packer subcommand with test-controlled arguments.
	cmd := exec.Command(packer, args...)
	cmd.Dir = repoPath(t, ".")
	cmd.Env = packerConsoleEnv(t, env)
	cmd.Stdin = strings.NewReader(expression + "\n")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("packer console: %w\n%s%s", err, stdout.String(), stderr.String())
	}
	return strings.TrimSpace(stdout.String()), nil
}

type cloudImageRendering struct {
	QemuArgs      [][]string     `json:"qemu_args"`
	Source        map[string]any `json:"source"`
	UserData      string         `json:"user_data"`
	MetaData      string         `json:"meta_data"`
	NetworkConfig string         `json:"network_config"`
	Cloudinit     []string       `json:"cloudinit"`
	AptBase       []string       `json:"apt_base"`
	Packages      []string       `json:"packages"`
	Environment   []string       `json:"environment"`
}

func renderCloudImageTemplate(t *testing.T, vars map[string]string) cloudImageRendering {
	t.Helper()

	raw, err := evalCloudImageTemplate(t, vars, "jsonencode({"+strings.Join([]string{
		"qemu_args = local.qemu_args[var.arch]",
		"source = local.qemu_source",
		"user_data = local.user_data",
		"meta_data = local.meta_data",
		"network_config = local.network_config",
		"cloudinit = local.cloudinit_commands",
		"apt_base = local.apt_base_commands",
		"packages = local.base_packages",
		"environment = local.finalize_environment",
	}, ", ")+"})")
	if err != nil {
		t.Fatal(err)
	}
	var rendering cloudImageRendering
	if err := json.Unmarshal([]byte(raw), &rendering); err != nil {
		t.Fatalf("decode cloud image rendering %q: %v", raw, err)
	}
	return rendering
}

func flattenQemuArgs(args [][]string) string {
	parts := make([]string, 0, len(args))
	for _, arg := range args {
		parts = append(parts, strings.Join(arg, " "))
	}
	return strings.Join(parts, "\n")
}

func TestUbuntuCloudImageTemplateRendersBothArchitectures(t *testing.T) {
	t.Parallel()

	installerPassword := regexp.MustCompile(`password: "(\$6\$[^"]+)"`).FindStringSubmatch(readRepoFile(t, ubuntuQemuSeedDir+"/qemu-server/user-data.pkrtpl"))
	if installerPassword == nil {
		t.Fatal("no password hash in the installer seed")
	}
	installerPackages := evalUbuntuQemuJSON(t, "linux-amd64-kvm-server", nil, nil, `{packages = local.base_packages}`)["packages"]

	for _, tc := range []struct {
		name, hostOS, hostArch, arch string
		wantArgs                     []string
		rejectArgs                   []string
	}{
		{name: "linux-amd64-kvm", hostOS: "linux", hostArch: "amd64", arch: "amd64",
			wantArgs: []string{
				"-machine q35,vmport=off,i8042=off,hpet=off",
				"-accel kvm",
				"-global PIIX4_PM.disable_s3=1",
				"-netdev user,id=user.0,hostfwd=tcp:127.0.0.1:{{ .SSHHostPort }}-:22",
			},
			rejectArgs: []string{"pflash", "efivars"}},
		{name: "linux-arm64-kvm", hostOS: "linux", hostArch: "arm64", arch: "arm64",
			wantArgs: []string{
				"-machine virt,highmem=on",
				"-cpu host",
				"-drive file=/cache/qemu-uefi/usr/share/AAVMF/AAVMF_CODE.no-secboot.fd,if=pflash,unit=0,format=raw,readonly=on",
				"-drive file={{ .OutputDir }}/efivars.fd,if=pflash,unit=1,format=raw",
			}},
		{name: "darwin-arm64-hvf", hostOS: "darwin", hostArch: "arm64", arch: "arm64",
			wantArgs: []string{"-accel hvf", "-machine virt-10.0,highmem=on"}},
		{name: "linux-arm64-tcg", hostOS: "linux", hostArch: "amd64", arch: "arm64",
			wantArgs: []string{"-accel tcg,thread=multi,tb-size=1024"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := renderCloudImageTemplate(t, cloudImageTemplateVars(tc.hostOS, tc.hostArch, tc.arch, nil))
			args := flattenQemuArgs(r.QemuArgs)
			assertContainsAll(t, "qemu args", args, append(tc.wantArgs,
				"-device virtio-blk-pci,drive=disk,serial=deadbeef,bootindex=0",
				"-drive if=none,media=disk,id=disk,format=qcow2,file.filename=/cache/ubuntu/qemu-ubuntu-server-packer-"+tc.arch+".qcow2,discard=unmap,detect-zeroes=unmap",
				"-drive if=none,id=cidata,format=raw,file=/seed/cidata.iso,readonly=true",
				"-device virtio-blk-pci,drive=cidata",
			)...)
			for _, reject := range tc.rejectArgs {
				if strings.Contains(args, reject) {
					t.Errorf("qemu args contain %q:\n%s", reject, args)
				}
			}
			// The cloud image in the cache is never a VM drive: the VM boots the converted copy.
			if strings.Contains(args, "/cache/linux/cloud.img") {
				t.Errorf("qemu args attach the cached cloud image:\n%s", args)
			}

			for key, want := range map[string]any{
				"disk_image":       true,
				"use_backing_file": true,
				"skip_resize_disk": true,
				"iso_url":          "/cache/linux/cloud.img",
				"iso_checksum":     "sha256:" + strings.Repeat("0", 64),
				"vm_name":          "linux-ubuntu-server-cloudimg-packer-" + tc.arch,
				"efi_boot":         tc.arch == "arm64",
				"output_directory": "/out",
			} {
				if got := r.Source[key]; got != want {
					t.Errorf("qemu source %s = %v, want %v", key, got, want)
				}
			}
			if tc.arch == "arm64" && r.Source["efi_firmware_vars"] != "/cache/qemu-uefi/usr/share/AAVMF/AAVMF_VARS.fd" {
				t.Errorf("arm64 must start from the pristine AAVMF vars template, got %v", r.Source["efi_firmware_vars"])
			}

			assertContainsAll(t, "user-data", r.UserData,
				"#cloud-config\n",
				"  - name: packer\n",
				"groups: [adm, cdrom, dip, lxd, plugdev, sudo, users]",
				`passwd: "`+installerPassword[1]+`"`,
				"lock_passwd: false",
				"ssh_pwauth: true",
				"disable_root: true",
				"locale: de_DE.UTF-8",
				"keyboard:\n  layout: de\n",
				"timezone: Etc/UTC",
				"growpart:\n  mode: auto\n",
				"resize_rootfs: true",
				"package_update: false",
				"package_upgrade: false",
			)
			for _, reject := range []string{"- default", "NOPASSWD", "apt:", "proxy"} {
				if strings.Contains(r.UserData, reject) {
					t.Errorf("user-data contains %q:\n%s", reject, r.UserData)
				}
			}
			if !regexp.MustCompile(`^instance-id: sailwright-cloudimg-[0-9a-f-]{36}\nlocal-hostname: ubuntu-server\n$`).MatchString(r.MetaData) {
				t.Errorf("unexpected meta-data %q", r.MetaData)
			}
			if r.NetworkConfig != "version: 2\nethernets:\n  default:\n    match:\n      name: \"e*\"\n    dhcp4: true\n    dhcp6: true\n" {
				t.Errorf("unexpected network-config %q", r.NetworkConfig)
			}

			got := make([]any, 0, len(r.Packages))
			for _, pkg := range r.Packages {
				got = append(got, pkg)
			}
			if fmt.Sprint(got) != fmt.Sprint(installerPackages) {
				t.Errorf("packages %v, want the installer list %v", got, installerPackages)
			}
			for _, pkg := range r.Packages {
				if strings.HasPrefix(pkg, "linux-cloud-tools") || pkg == "hyperv-daemons" {
					t.Errorf("cloud image build installs the Hyper-V guest tool %s", pkg)
				}
			}

			cloudinit := strings.Join(r.Cloudinit, "\n")
			assertContainsAll(t, "cloud-init wait", cloudinit,
				"echo 'SW_BENCH_PHASE cloudinit start'",
				"sudo -A cloud-init status --wait >/dev/null || cloud_init_rc=$?",
				"/tmp/sailwright-cloud-init-status",
				`if [ "$cloud_init_rc" -ne 0 ]`,
				"cloud-init status --long",
				"/var/log/cloud-init.log",
				"exit 1",
				"echo 'SW_BENCH_PHASE cloudinit end'",
			)
			// The default upgrade mode is batch: wait for the APT timer jobs, then
			// one full-upgrade with phased updates.
			var timerWait string
			if len(r.AptBase) > 6 {
				timerWait = r.AptBase[6]
			}
			assertContainsAll(t, "APT timer wait", timerWait, "apt-daily.service apt-daily-upgrade.service")
			wantApt := []string{
				"echo 'SW_BENCH_PHASE apt_base start'",
				"echo 'Updating package lists...'",
				"sudo -A apt-get update -q --error-on=any",
				"echo 'Installing base packages...'",
				"sudo -A env NEEDRESTART_SUSPEND=1 apt-get install -y " + strings.Join(r.Packages, " "),
				"echo 'SW_BENCH_CLOUDIMG_UPGRADE batch'",
				timerWait,
				"sudo -A env NEEDRESTART_SUSPEND=1 DEBIAN_FRONTEND=noninteractive apt-get full-upgrade -y" +
					" -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold" +
					" -o DPkg::Lock::Timeout=600 -o APT::Get::Always-Include-Phased-Updates=true",
				"sudo -A env NEEDRESTART_SUSPEND=1 DEBIAN_FRONTEND=noninteractive apt-get autoremove --purge -y" +
					" -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold -o DPkg::Lock::Timeout=600",
				"echo 'SW_BENCH_PHASE apt_base end'",
			}
			if !slices.Equal(r.AptBase, wantApt) {
				t.Errorf("apt_base commands\n%q\nwant\n%q", r.AptBase, wantApt)
			}
			if !slices.Contains(r.Environment, "SW_DISK_SIZE_BYTES=68719476736") {
				t.Errorf("finalize environment %v lacks the 64 GiB default disk size", r.Environment)
			}
		})
	}
}

func TestUbuntuCloudImageTemplateSuspendsNeedrestart(t *testing.T) {
	t.Parallel()

	// Match transactions directly in the template so every branch is checked
	// without Packer, including any newly added apt-get upgrade or remove.
	transaction := regexp.MustCompile(`(?m)^[ \t]*"([^"\n]*\b(?:apt-get\b[^\n]* (?:install|upgrade|full-upgrade|dist-upgrade|autoremove|remove|purge|reinstall)\b|unattended-upgrade\b)[^\n]*)",`)
	commands := transaction.FindAllStringSubmatch(readRepoFile(t, ubuntuCloudImageTemplatePath), -1)
	if len(commands) == 0 {
		t.Fatal("no package transactions found in the cloud image template")
	}
	for _, match := range commands {
		if !strings.HasPrefix(match[1], "sudo -A env NEEDRESTART_SUSPEND=1 ") {
			t.Errorf("package transaction does not suspend needrestart: %s", match[1])
		}
	}
}

func TestUbuntuCloudImageTemplateGivesEachBuildANewInstanceID(t *testing.T) {
	t.Parallel()

	vars := cloudImageTemplateVars("linux", "amd64", "amd64", nil)
	first := renderCloudImageTemplate(t, vars).MetaData
	second := renderCloudImageTemplate(t, vars).MetaData
	if first == second {
		t.Errorf("two renderings share the instance-id: %q", first)
	}
}

func TestUbuntuCloudImageTemplateAppliesPerfSwitches(t *testing.T) {
	t.Parallel()

	r := renderCloudImageTemplate(t, cloudImageTemplateVars("linux", "amd64", "amd64", map[string]string{
		"perf_apt_proxy":          "http://10.0.2.2:3142",
		"perf_disable_dhcp6":      "true",
		"perf_batch_apt":          "true",
		"perf_disk_cache":         "unsafe",
		"perf_disk_discard":       "ignore",
		"perf_disk_detect_zeroes": "off",
		"cloud_disk_size_gib":     "20",
	}))
	assertContainsAll(t, "user-data", r.UserData, "apt:\n  proxy: \"http://10.0.2.2:3142\"\n")
	if !strings.Contains(r.NetworkConfig, "dhcp6: false") {
		t.Errorf("network-config keeps DHCPv6: %q", r.NetworkConfig)
	}
	assertContainsAll(t, "apt_base", strings.Join(r.AptBase, "\n"),
		"sudo -A apt-get -o Acquire::Languages=none -o 'Acquire::http::Proxy=http://10.0.2.2:3142' update -q --error-on=any")
	assertContainsAll(t, "qemu args", flattenQemuArgs(r.QemuArgs), "discard=ignore,detect-zeroes=off,cache=unsafe")
	for _, want := range []string{"SW_APT_PROXY=true", "SW_DISABLE_DHCP6=true", "SW_DISK_SIZE_BYTES=21474836480"} {
		if !slices.Contains(r.Environment, want) {
			t.Errorf("finalize environment %v lacks %s", r.Environment, want)
		}
	}
}

// The cloud image desktop installs the installer desktop's packages with the same
// apt command, after the server provisioning, and hands the network to
// NetworkManager in finalize.sh.
func TestUbuntuCloudImageTemplateRendersDesktop(t *testing.T) {
	t.Parallel()

	for _, arch := range []string{"amd64", "arm64"} {
		for _, batch := range []string{"false", "true"} {
			t.Run(arch+"/perf_batch_apt="+batch, func(t *testing.T) {
				t.Parallel()

				vars := cloudImageTemplateVars("linux", arch, arch, map[string]string{
					"ubuntu_type":          "desktop",
					"perf_batch_apt":       batch,
					"build_output_dir":     "",
					"artifact_output_path": "/cache/ubuntu/qemu-ubuntu-desktop-packer-" + arch + ".qcow2",
				})
				raw, err := evalCloudImageTemplate(t, vars, `jsonencode({source = local.qemu_source, meta_data = local.meta_data, apt_base = local.apt_base_commands, apt_desktop = local.apt_desktop_commands, base_packages = local.base_packages, desktop_packages = local.desktop_packages, environment = local.finalize_environment})`)
				if err != nil {
					t.Fatal(err)
				}
				var r struct {
					Source          map[string]any `json:"source"`
					MetaData        string         `json:"meta_data"`
					AptBase         []string       `json:"apt_base"`
					AptDesktop      []string       `json:"apt_desktop"`
					BasePackages    []string       `json:"base_packages"`
					DesktopPackages []string       `json:"desktop_packages"`
					Environment     []string       `json:"environment"`
				}
				if err := json.Unmarshal([]byte(raw), &r); err != nil {
					t.Fatalf("decode %q: %v", raw, err)
				}

				if got := r.Source["vm_name"]; got != "linux-ubuntu-desktop-cloudimg-packer-"+arch {
					t.Errorf("vm_name = %v", got)
				}
				if got := r.Source["output_directory"]; got != "/cache/ubuntu/qemu-out-ubuntu-desktop-cloudimg-"+arch {
					t.Errorf("output_directory = %v", got)
				}
				if !regexp.MustCompile(`^instance-id: sailwright-cloudimg-[0-9a-f-]{36}\nlocal-hostname: ubuntu-desktop\n$`).MatchString(r.MetaData) {
					t.Errorf("unexpected meta-data %q", r.MetaData)
				}

				// Keep the desktop package list in step with the installer template.
				installer := evalUbuntuQemuJSON(t, "linux-"+arch+"-tcg-desktop", map[string]string{"perf_batch_apt": batch}, nil,
					`{packages = local.desktop_packages, apt_desktop = local.apt_desktop_commands}`)
				if fmt.Sprint(r.DesktopPackages) != fmt.Sprint(installer["packages"]) {
					t.Errorf("desktop packages %v, want the installer list %v", r.DesktopPackages, installer["packages"])
				}
				if want := arch == "amd64"; slices.Contains(r.DesktopPackages, "xserver-xorg-video-qxl") != want {
					t.Errorf("%s desktop packages %v: xserver-xorg-video-qxl expected %t", arch, r.DesktopPackages, want)
				}

				aptBase := strings.Join(r.AptBase, "\n")
				assertContainsAll(t, "apt_base", aptBase, "echo 'SW_BENCH_PHASE apt_base start'", "update -q --error-on=any",
					"SW_BENCH_CLOUDIMG_UPGRADE batch", "full-upgrade -y", "echo 'SW_BENCH_PHASE apt_base end'")
				if strings.Contains(aptBase, "Installing base packages") == (batch == "true") {
					t.Errorf("apt_base with perf_batch_apt=%s:\n%s", batch, aptBase)
				}

				want := r.DesktopPackages
				if batch == "true" {
					want = append(slices.Clone(r.BasePackages), r.DesktopPackages...)
				}
				install := "sudo -A env NEEDRESTART_SUSPEND=1 apt-get" + map[string]string{"true": " -o Acquire::Languages=none", "false": ""}[batch] +
					" install -y --no-install-recommends " + strings.Join(want, " ")
				if len(r.AptDesktop) != 4 || r.AptDesktop[0] != "echo 'SW_BENCH_PHASE apt_desktop start'" ||
					r.AptDesktop[2] != install || r.AptDesktop[3] != "echo 'SW_BENCH_PHASE apt_desktop end'" {
					t.Errorf("apt_desktop = %q, want the install %q between the phase markers", r.AptDesktop, install)
				}
				installerInstall := ""
				for _, command := range installer["apt_desktop"].([]any) {
					if strings.Contains(command.(string), " install ") {
						installerInstall = command.(string)
					}
				}
				// The base list of the combined install has its own parity test.
				if batch == "false" && installerInstall != install {
					t.Errorf("desktop install %q differs from the installer's %q", install, installerInstall)
				}

				if !slices.Contains(r.Environment, "SW_UBUNTU_TYPE=desktop") {
					t.Errorf("finalize environment %v lacks SW_UBUNTU_TYPE=desktop", r.Environment)
				}
			})
		}
	}

	server := renderCloudImageTemplate(t, cloudImageTemplateVars("linux", "amd64", "amd64", nil))
	for _, value := range server.Environment {
		if strings.HasPrefix(value, "SW_UBUNTU_TYPE=") {
			t.Errorf("server finalize environment sets %s", value)
		}
	}

	// The desktop provisioner runs for desktops only, with the installer's retry
	// and timeout; validate.sh learns the type from the template.
	template := readRepoFile(t, ubuntuCloudImageTemplatePath)
	assertContainsAll(t, "cloud image template", template,
		"    except           = local.desktop ? [] : [\"qemu.ubuntu\"]\n    environment_vars = concat(local.provisioner_locale_env, [\"DEBIAN_FRONTEND=noninteractive\", \"SUDO_ASKPASS=/tmp/askpass.sh\"])\n    inline           = local.apt_desktop_commands\n    max_retries      = 2\n    pause_before     = \"10s\"\n    timeout          = \"120m\"\n",
		"\"SW_UBUNTU_TYPE=${var.ubuntu_type}\",",
	)
	if apt, finalize := strings.Index(template, "local.apt_desktop_commands"), strings.Index(template, "qemu-cloudimg/finalize.sh\""); apt < 0 || apt > finalize ||
		strings.Index(template, "local.apt_base_commands\n") > apt {
		t.Error("the apt_desktop provisioner must run between apt_base and finalize")
	}
}

func TestUbuntuCloudImageUpgradeModes(t *testing.T) {
	t.Parallel()

	render := func(extra map[string]string) cloudImageRendering {
		t.Helper()
		return renderCloudImageTemplate(t, cloudImageTemplateVars("linux", "amd64", "arm64", extra))
	}
	implicit := render(nil)
	batch := render(map[string]string{"perf_cloudimg_upgrade": "batch"})
	// Each console invocation generates a fresh instance ID.
	implicit.MetaData, batch.MetaData = "", ""
	if !reflect.DeepEqual(implicit, batch) {
		t.Errorf("implicit and explicit batch renderings differ:\n%#v\n%#v", implicit, batch)
	}
	base := implicit.AptBase[:5]
	end := implicit.AptBase[len(implicit.AptBase)-1]

	unattended := render(map[string]string{"perf_cloudimg_upgrade": "unattended"})
	wantUnattended := slices.Concat(base, []string{"echo 'SW_BENCH_CLOUDIMG_UPGRADE unattended'", "echo 'Installing security updates...'", "sudo -A env NEEDRESTART_SUSPEND=1 unattended-upgrade --verbose", end})
	if !slices.Equal(unattended.AptBase, wantUnattended) {
		t.Errorf("unattended apt_base = %q, want %q", unattended.AptBase, wantUnattended)
	}

	off := render(map[string]string{"perf_cloudimg_upgrade": "off"})
	wantOff := slices.Concat(base, []string{"echo 'SW_BENCH_CLOUDIMG_UPGRADE off'", end})
	if !slices.Equal(off.AptBase, wantOff) {
		t.Errorf("off apt_base = %q, want %q", off.AptBase, wantOff)
	}

	const upgrade = "sudo -A env NEEDRESTART_SUSPEND=1 DEBIAN_FRONTEND=noninteractive apt-get"
	const options = " full-upgrade -y -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold" +
		" -o DPkg::Lock::Timeout=600 -o APT::Get::Always-Include-Phased-Updates=true"
	const autoremoveOptions = " autoremove --purge -y -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold" +
		" -o DPkg::Lock::Timeout=600"
	if len(batch.AptBase) != len(base)+5 {
		t.Fatalf("batch apt_base = %q, expected base install, mode marker, timer wait, upgrade, autoremove and phase end", batch.AptBase)
	}
	wait := batch.AptBase[len(base)+1]
	assertContainsAll(t, "APT timer wait", wait,
		"systemctl show --property=ActiveState --value apt-daily.service apt-daily-upgrade.service",
		"^(active|activating|deactivating|reloading)$",
		"sleep 2",
		"Waiting for apt-daily jobs to finish",
	)
	wantBatch := slices.Concat(base, []string{"echo 'SW_BENCH_CLOUDIMG_UPGRADE batch'", wait, upgrade + options, upgrade + autoremoveOptions, end})
	if !slices.Equal(batch.AptBase, wantBatch) {
		t.Errorf("batch apt_base = %q, want %q", batch.AptBase, wantBatch)
	}

	batchWithOptions := render(map[string]string{
		"perf_cloudimg_upgrade": "batch",
		"perf_batch_apt":        "true",
		"perf_apt_proxy":        ubuntuQemuTestAptProxy,
	})
	wantUpgrade := upgrade + " -o Acquire::Languages=none -o 'Acquire::http::Proxy=" + ubuntuQemuTestAptProxy + "'" + options
	if !slices.Contains(batchWithOptions.AptBase, wantUpgrade) {
		t.Errorf("batch apt_base lacks upgrade command %q: %q", wantUpgrade, batchWithOptions.AptBase)
	}
	wantAutoremove := upgrade + " -o Acquire::Languages=none -o 'Acquire::http::Proxy=" + ubuntuQemuTestAptProxy + "'" + autoremoveOptions
	if !slices.Contains(batchWithOptions.AptBase, wantAutoremove) {
		t.Errorf("batch apt_base lacks autoremove command %q: %q", wantAutoremove, batchWithOptions.AptBase)
	}
}

// Masking running apt timers makes them fail, so the cloud-init phase must stop
// them before masking and wait for running apt-daily jobs afterwards. Any timer
// still failed is logged and cleared by finalization, which also refuses to
// seal timers that are not enabled.
func TestUbuntuCloudImageMaskedAptTimersRecoverAfterDefaultUpgrade(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("finalize.sh needs a Unix shell")
	}

	r := renderCloudImageTemplate(t, cloudImageTemplateVars("linux", "amd64", "amd64", map[string]string{
		"perf_mask_apt_timers": "true",
	}))
	const units = "apt-daily.timer apt-daily-upgrade.timer apt-daily.service apt-daily-upgrade.service unattended-upgrades.service"
	stopIndex := slices.Index(r.Cloudinit, "sudo -A systemctl stop apt-daily.timer apt-daily-upgrade.timer")
	maskIndex := slices.Index(r.Cloudinit, "sudo -A systemctl mask --runtime "+units)
	waitIndex := slices.IndexFunc(r.Cloudinit, func(command string) bool {
		return strings.Contains(command, "while systemctl is-active --quiet apt-daily.service apt-daily-upgrade.service; do")
	})
	if stopIndex < 0 || maskIndex != stopIndex+1 || waitIndex != maskIndex+1 {
		t.Fatalf("cloudinit must stop the apt timers, then mask the apt units, then wait (stop %d, mask %d, wait %d): %q",
			stopIndex, maskIndex, waitIndex, r.Cloudinit)
	}
	assertContainsAll(t, "apt_base", strings.Join(r.AptBase, "\n"), "echo 'SW_BENCH_CLOUDIMG_UPGRADE batch'", " full-upgrade -y ", " autoremove --purge -y ")
	for _, want := range []string{"SW_MASK_APT_TIMERS=true", "SW_APT_UNITS=" + units} {
		if !slices.Contains(r.Environment, want) {
			t.Fatalf("finalize environment %v lacks %s", r.Environment, want)
		}
	}

	// Run finalize.sh with every privileged command recorded instead of run.
	const shim = `#!/bin/sh
printf '%s %s\n' "${0##*/}" "$*" >> "$TEST_CALLS"
case "${0##*/}" in
    sudo) cat >/dev/null ;;
    systemctl)
        case "$1 $2" in
            "is-failed --quiet")
                case " $TEST_FAILED_UNITS " in *" $3 "*) exit 0 ;; esac
                exit 1 ;;
            "is-enabled "*)
                case " $TEST_UNENABLED_UNITS " in *" $2 "*) echo disabled; exit 1 ;; esac
                echo enabled ;;
            "show -p")
                printf 'LoadState=loaded\nActiveState=failed\nSubState=failed\nResult=resources\n' ;;
            *) exit 99 ;;
        esac ;;
esac
`
	const failedTimers = "apt-daily-upgrade.timer fwupd-refresh.service apt-daily.timer"
	const diagnostic = "SW_APT_UNIT_FAILED apt-daily.timer LoadState=loaded ActiveState=failed SubState=failed Result=resources"
	const upgradeDiagnostic = "SW_APT_UNIT_FAILED apt-daily-upgrade.timer LoadState=loaded ActiveState=failed SubState=failed Result=resources"
	for _, tc := range []struct {
		name      string
		mask      string
		failed    string
		unenabled string
		wantFail  bool
		want      []string
		output    []string
		noOutput  []string
	}{
		{name: "masked and failed", mask: "true", failed: failedTimers, want: []string{
			"sudo -A systemctl unmask --runtime " + units,
			"sudo -A journalctl -b -u apt-daily.timer --no-pager -n 10 -o short-monotonic",
			"sudo -A systemctl reset-failed apt-daily.timer",
			"sudo -A journalctl -b -u apt-daily-upgrade.timer --no-pager -n 10 -o short-monotonic",
			"sudo -A systemctl reset-failed apt-daily-upgrade.timer",
		}, output: []string{diagnostic, upgradeDiagnostic}, noOutput: []string{"fwupd-refresh"}},
		{name: "masked and healthy", mask: "true", want: []string{"sudo -A systemctl unmask --runtime " + units},
			noOutput: []string{"SW_APT_UNIT_FAILED", "SW_APT_TIMER_NOT_ENABLED"}},
		{name: "masked and a timer not enabled", mask: "true", unenabled: "apt-daily-upgrade.timer", wantFail: true,
			want:   []string{"sudo -A systemctl unmask --runtime " + units},
			output: []string{"SW_APT_TIMER_NOT_ENABLED apt-daily-upgrade.timer disabled"}},
		{name: "unmasked", mask: "false", failed: failedTimers, unenabled: "apt-daily.timer",
			noOutput: []string{"SW_APT_UNIT_FAILED", "SW_APT_TIMER_NOT_ENABLED"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			finalize := strings.ReplaceAll(readRepoFile(t, ubuntuCloudImageSeedDir+"/finalize.sh"), "/tmp/", dir+"/tmp/")
			writeQemuTestFile(t, dir, "finalize.sh", finalize, 0o600)
			writeQemuTestFile(t, dir, "tmp/sailwright-check-root-size.sh", "exit 0\n", 0o600)
			for _, command := range []string{"sudo", "systemctl"} {
				writeQemuTestFile(t, dir, "bin/"+command, shim, 0o700)
			}
			calls := filepath.Join(dir, "calls")
			cmd := exec.Command("sh", filepath.Join(dir, "finalize.sh"))
			for _, entry := range r.Environment {
				if !strings.HasPrefix(entry, "SW_MASK_APT_TIMERS=") {
					cmd.Env = append(cmd.Env, entry)
				}
			}
			cmd.Env = append(cmd.Env,
				"SW_MASK_APT_TIMERS="+tc.mask,
				"PATH="+filepath.Join(dir, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"),
				"TEST_CALLS="+calls,
				// An unrelated failed unit must stay failed for guest validation.
				"TEST_FAILED_UNITS="+tc.failed,
				"TEST_UNENABLED_UNITS="+tc.unenabled,
			)
			output, err := cmd.CombinedOutput()
			if (err != nil) != tc.wantFail {
				t.Fatalf("finalize.sh error = %v, want failure %t\n%s", err, tc.wantFail, output)
			}
			for _, want := range tc.output {
				if !strings.Contains(string(output), want) {
					t.Errorf("finalize.sh output lacks %q\n%s", want, output)
				}
			}
			for _, unwanted := range tc.noOutput {
				if strings.Contains(string(output), unwanted) {
					t.Errorf("finalize.sh output contains %q\n%s", unwanted, output)
				}
			}
			var got []string
			raw, err := os.ReadFile(calls)
			if err != nil {
				t.Fatal(err)
			}
			for _, call := range strings.Split(string(raw), "\n") {
				if strings.HasPrefix(call, "sudo ") && (strings.Contains(call, "unmask") || strings.Contains(call, "failed") || strings.Contains(call, "apt-daily")) {
					got = append(got, call)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("apt unit calls = %q, want %q", got, tc.want)
			}
		})
	}
}

// The guest scripts use GNU timeout, which need not exist on the test host.
// The fixture supports their integer-second SIGKILL calls and kills the whole
// process group so a blocked probe cannot keep the poll's pipes open.
const cloudImageTimeoutShim = `#!/usr/bin/env python3
import json
import os
import signal
import subprocess
import sys
import time

args = sys.argv[1:]
real_timeout = os.environ.get("TEST_REAL_TIMEOUT")
poll_timing = os.environ.get("TEST_DNS_POLL_TIMING") if args[-4:] == ["--poll", "link_dns", "ens3", "empty"] else None
diagnostic_timing = os.environ.get("TEST_DIAGNOSTIC_TIMING") if args[-2:] == ["resolvectl", "dns"] else None
timing_file = poll_timing or diagnostic_timing
if real_timeout and not timing_file:
    os.execv(real_timeout, [real_timeout, *args])

stderr = subprocess.PIPE if poll_timing else None
started = time.monotonic()
if real_timeout:
    result = subprocess.run([real_timeout, *args], stderr=stderr)
    status, poll_stderr = result.returncode, result.stderr
else:
    option, limit, *command = args
    if option != "--signal=KILL":
        sys.exit("unsupported timeout option: " + option)
    with subprocess.Popen(command, start_new_session=True, stderr=stderr) as process:
        try:
            status = process.wait(timeout=int(limit))
        except subprocess.TimeoutExpired:
            os.killpg(process.pid, signal.SIGKILL)
            status = process.wait()
        if poll_timing:
            # A surviving probe or sleep child keeps this pipe open after the
            # poll shell exits. Include the wait for EOF in the poll timing.
            _, poll_stderr = process.communicate()

if timing_file:
    record = {"args": args, "status": status, "seconds": time.monotonic() - started}
    if poll_timing:
        record["stderr"] = poll_stderr.decode(errors="replace")
    with open(timing_file, "w") as timing:
        json.dump(record, timing)
sys.exit(status if status >= 0 else 128 - status)
`

// A desktop proves the persisted netplan files offline, then hands the live
// link to NetworkManager in order: networkd releases it first, because
// systemd-resolved rejects per-link DNS for a link networkd manages, then
// NetworkManager activates the netplan profile and resolved must report a DNS
// server for the link. A server still only generates its networkd
// configuration in place.
func TestUbuntuCloudImageFinalizeNetworkHandover(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("finalize.sh needs a Unix shell")
	}

	// sudo runs only commands on the test root and the network tools and
	// records the rest. netplan models its backends: an NM profile per
	// NetworkManager file, a networkd file otherwise. networkctl, nmcli and
	// resolvectl model the handover: networkd lets the link go on reload,
	// resolved then flushes the link's DNS and reports NetworkManager's DNS
	// after activation. The mount shim preserves an open cwd in the disk copy
	// while redirecting fresh lookups to the runtime state.
	const shim = `#!/bin/sh
printf '%s %s\n' "${0##*/}" "$*" >> "$TEST_CALLS"
state=$TEST_ROOT/state
mkdir -p "$state"
case "${0##*/}" in
    sudo)
        shift
        case "$1" in nmcli|networkctl) exec "$@" ;; esac
        case "$1 $2" in "timeout --signal=KILL"|"sh -e"|"systemctl stop"|"systemctl reset-failed") exec "$@" ;; esac
        case "$*" in *"$TEST_ROOT"*) exec "$@" ;; esac
        cat >/dev/null ;;
    systemctl)
        case "$*" in
            "stop systemd-networkd-wait-online.service") : > "$state/wait-stopped" ;;
            "is-failed --quiet systemd-networkd-wait-online.service") [ -n "$TEST_WAIT_ONLINE_FAILED" ] ;;
            "reset-failed systemd-networkd-wait-online.service") [ -e "$state/wait-stopped" ] ;;
            "--failed --no-pager --plain --no-legend") echo 'systemd-networkd-wait-online.service loaded failed failed' ;;
            "show -p MainPID --value NetworkManager.service") echo 123 ;;
            *) exit 99 ;;
        esac ;;
    journalctl)
        case "$*" in
            "-b -u systemd-networkd-wait-online.service --no-pager -n 10 -o short-monotonic") echo 'wait-online journal' ;;
            "-b -u NetworkManager.service --no-pager -o cat") ;;
            *) exit 99 ;;
        esac ;;
    netplan)
        [ "$1 $2" = "generate --root-dir" ] || exit 0
        [ -z "$TEST_NETPLAN_FAIL" ] || exit 1
        for file in "$3"/etc/netplan/*.yaml; do
            name=$(basename "$file" .yaml)
            if grep -q 'renderer: NetworkManager' "$file"; then
                mkdir -p "$3/run/NetworkManager/system-connections"
                profiles=$3/run/NetworkManager/system-connections
                printf '[connection]\nid=netplan-default\n[match]\ninterface-name=%s\n' "${TEST_NM_MATCH:-e*}" > "$profiles/netplan-default.nmconnection"
                if [ -n "$TEST_NM_MATCH" ]; then
                    printf '[connection]\nid=netplan-unrelated\n[match]\ninterface-name=e*;\n' > "$profiles/netplan-unrelated.nmconnection"
                fi
            else
                mkdir -p "$3/run/systemd/network"
                printf '[Match]\nName=e*\n' > "$3/run/systemd/network/10-netplan-$name.network"
            fi
        done ;;
    ip)
        if [ "$*" = "-4 route show default" ] && [ -z "$TEST_NO_ROUTE" ]; then
            echo 'default via 10.0.2.2 dev ens3 proto dhcp metric 100'
        fi ;;
    networkctl)
        case "$1" in
            reload) [ -n "$TEST_NETWORKD_KEEP" ] || : > "$state/released" ;;
            list)
                setup=configured
                [ ! -e "$state/released" ] || setup=unmanaged
                if [ -e "$state/ups" ] && [ -n "$TEST_NETWORKD_RECLAIM" ]; then setup=configured; fi
                status=${TEST_NETWORKD_STATUS-"2 ens3 ether routable $setup"}
                [ -z "$status" ] || printf '%s\n' "$status"
                exit "${TEST_NETWORKD_RC:-0}" ;;
        esac ;;
    nmcli)
        case "$*" in
            "--wait 60 connection up netplan-default ifname ens3")
                echo up >> "$state/ups"
                exit "${TEST_NM_UP_RC:-0}" ;;
            "-g GENERAL.CONNECTION device show ens3")
                [ ! -e "$state/ups" ] || echo "${TEST_NM_PROFILE:-netplan-default}" ;;
        esac ;;
    resolvectl)
        [ "$*" = "dns ens3" ] || exit 0
        if [ -n "$TEST_DNS_SLOW" ]; then
            trap '' TERM
            echo 'slow DNS probe started' >&2
            sleep 5
            echo 'slow DNS probe finished' >&2
            exit 0
        fi
        if [ ! -e "$state/released" ] || [ -n "$TEST_DNS_STALE" ]; then
            echo 'Link 2 (ens3): 10.0.2.2'
        elif [ -e "$state/ups" ]; then
            if [ -n "$TEST_DNS_MISSING" ] || { [ -n "$TEST_DNS_DELAYED" ] && [ ! -e "$state/dns-queried" ]; }; then
                : > "$state/dns-queried"
                echo 'Link 2 (ens3):'
            else
                printf 'Link 2 (ens3): %s\n' "${TEST_POST_DNS-10.0.2.2}"
            fi
            exit "${TEST_POST_DNS_RC:-0}"
        else
            echo 'Link 2 (ens3):'
        fi
        exit "${TEST_PRE_DNS_RC:-0}" ;;
    nm-online) exit "${TEST_NM_ONLINE_RC:-0}" ;;
    NetworkManager) [ "$*" = --print-config ] && echo 'dns=systemd-resolved' ;;
    systemd-mount)
        [ "$1 $2 $3" = "--type=none --options=bind --property=Before=NetworkManager.service" ] || exit 99
        mv "$5" "$state/nm-on-disk"
        ln -s "$4" "$5" ;;
    find)
        if [ "$*" = ". -mindepth 1 -delete" ] && [ -n "$TEST_KEEP_NM_STATE" ]; then exit 0; fi
        exec "$TEST_FIND" "$@" ;;
    *) exit 99 ;;
esac
`
	const handover = "sudo -A systemctl disable systemd-networkd.service systemd-networkd.socket systemd-networkd-wait-online.service"
	const stopWaitOnline = "sudo -A systemctl stop systemd-networkd-wait-online.service"
	const resetWaitOnline = "sudo -A systemctl reset-failed systemd-networkd-wait-online.service"
	const activate = "nmcli --wait 60 connection up netplan-default ifname ens3"
	for _, tc := range []struct {
		name        string
		ubuntuType  string
		config      map[string]string
		extra       bool
		netplanFail bool
		wantFail    string
		wantUps     int
	}{
		{name: "desktop", ubuntuType: "desktop", wantUps: 1},
		{name: "desktop with IPv4 and wrapped IPv6 DNS", ubuntuType: "desktop",
			config: map[string]string{"TEST_POST_DNS": "10.0.2.2\n        " + netip.IPv6Loopback().String()}, wantUps: 1},
		{name: "desktop with failed networkd wait-online", ubuntuType: "desktop",
			config: map[string]string{"TEST_WAIT_ONLINE_FAILED": "true"}, wantUps: 1},
		{name: "desktop DNS arrives on the next poll", ubuntuType: "desktop",
			config: map[string]string{"TEST_DNS_DELAYED": "true"}, wantUps: 1},
		{name: "desktop without DNS in resolved", ubuntuType: "desktop",
			config:   map[string]string{"TEST_DNS_MISSING": "true"},
			wantFail: "SW_NETWORK_HANDOVER_FAILED could not confirm systemd-resolved has DNS for ens3", wantUps: 1},
		{name: "desktop with malformed DNS", ubuntuType: "desktop",
			config:   map[string]string{"TEST_POST_DNS": "not-a-dns-address"},
			wantFail: "SW_NETWORK_HANDOVER_FAILED could not confirm systemd-resolved has DNS for ens3", wantUps: 1},
		{name: "desktop with valid and malformed DNS", ubuntuType: "desktop",
			config:   map[string]string{"TEST_POST_DNS": "10.0.2.2\n        not-a-dns-address"},
			wantFail: "SW_NETWORK_HANDOVER_FAILED could not confirm systemd-resolved has DNS for ens3", wantUps: 1},
		{name: "desktop link kept by networkd", ubuntuType: "desktop",
			config:   map[string]string{"TEST_NETWORKD_KEEP": "true"},
			wantFail: "SW_NETWORK_HANDOVER_FAILED could not confirm systemd-networkd released ens3"},
		{name: "desktop networkd query fails with plausible data", ubuntuType: "desktop",
			config:   map[string]string{"TEST_NETWORKD_RC": "1"},
			wantFail: "SW_NETWORK_HANDOVER_FAILED could not confirm systemd-networkd released ens3"},
		{name: "desktop networkd query returns no status", ubuntuType: "desktop",
			config:   map[string]string{"TEST_NETWORKD_STATUS": ""},
			wantFail: "SW_NETWORK_HANDOVER_FAILED could not confirm systemd-networkd released ens3"},
		{name: "desktop networkd query returns a malformed row", ubuntuType: "desktop",
			config:   map[string]string{"TEST_NETWORKD_STATUS": "idx ens3 ether routable unmanaged"},
			wantFail: "SW_NETWORK_HANDOVER_FAILED could not confirm systemd-networkd released ens3"},
		{name: "desktop networkd query returns another link", ubuntuType: "desktop",
			config:   map[string]string{"TEST_NETWORKD_STATUS": "3 ens4 ether routable unmanaged"},
			wantFail: "SW_NETWORK_HANDOVER_FAILED could not confirm systemd-networkd released ens3"},
		{name: "desktop link reclaimed by networkd", ubuntuType: "desktop",
			config:   map[string]string{"TEST_NETWORKD_RECLAIM": "true"},
			wantFail: "SW_NETWORK_HANDOVER_FAILED could not confirm ens3 remains unmanaged by systemd-networkd", wantUps: 1},
		{name: "desktop resolved keeps stale DNS", ubuntuType: "desktop",
			config:   map[string]string{"TEST_DNS_STALE": "true"},
			wantFail: "SW_NETWORK_HANDOVER_FAILED could not confirm systemd-resolved cleared DNS for ens3"},
		{name: "desktop resolved query fails before activation", ubuntuType: "desktop",
			config:   map[string]string{"TEST_PRE_DNS_RC": "1"},
			wantFail: "SW_NETWORK_HANDOVER_FAILED could not confirm systemd-resolved cleared DNS for ens3"},
		{name: "desktop resolved query fails after activation", ubuntuType: "desktop",
			config:   map[string]string{"TEST_POST_DNS_RC": "1"},
			wantFail: "SW_NETWORK_HANDOVER_FAILED could not confirm systemd-resolved has DNS for ens3", wantUps: 1},
		{name: "desktop resolved probe overruns the poll deadline", ubuntuType: "desktop",
			config:   map[string]string{"TEST_DNS_SLOW": "true"},
			wantFail: "SW_NETWORK_HANDOVER_FAILED could not confirm systemd-resolved cleared DNS for ens3"},
		{name: "desktop activation fails", ubuntuType: "desktop",
			config:   map[string]string{"TEST_NM_UP_RC": "4"},
			wantFail: "SW_NETWORK_HANDOVER_FAILED NetworkManager could not activate netplan-default on ens3", wantUps: 1},
		{name: "desktop NetworkManager offline", ubuntuType: "desktop",
			config:   map[string]string{"TEST_NM_ONLINE_RC": "1"},
			wantFail: "SW_NETWORK_HANDOVER_FAILED NetworkManager is not online", wantUps: 1},
		{name: "desktop link on another profile", ubuntuType: "desktop",
			config:   map[string]string{"TEST_NM_PROFILE": "netplan-unrelated"},
			wantFail: "SW_NETWORK_HANDOVER_FAILED ens3 is on netplan-unrelated", wantUps: 1},
		{name: "desktop without default route", ubuntuType: "desktop",
			config:   map[string]string{"TEST_NO_ROUTE": "true"},
			wantFail: "SW_NETWORK_HANDOVER_FAILED no IPv4 default route"},
		{name: "desktop e* match belongs to another rendered profile", ubuntuType: "desktop",
			config:   map[string]string{"TEST_NM_MATCH": "lo"},
			wantFail: "SW_NETWORK_HANDOVER_FAILED expected rendered netplan-default profile for e* and no networkd files; networkd files: 0"},
		{name: "desktop netplan still renders networkd", ubuntuType: "desktop", extra: true,
			wantFail: "SW_NETWORK_HANDOVER_FAILED expected rendered netplan-default profile for e* and no networkd files; networkd files: 1"},
		{name: "desktop netplan render fails", ubuntuType: "desktop", netplanFail: true,
			wantFail: "SW_NETWORK_HANDOVER_FAILED netplan could not render the persisted configuration"},
		{name: "desktop seal assertion detects persistent state", ubuntuType: "desktop",
			config:   map[string]string{"TEST_KEEP_NM_STATE": "true"},
			wantFail: "SW_BENCH_CHECK nm_build_state fail", wantUps: 1},
		{name: "server", ubuntuType: "server"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			finalize := readRepoFile(t, ubuntuCloudImageSeedDir+"/finalize.sh")
			// Shorten the poll periods for the fixture.
			finalize = strings.NewReplacer("wait_for 30 ", "wait_for 2 ", "wait_for 10 ", "wait_for 2 ").Replace(finalize)
			for _, path := range []string{"/tmp/", "/etc/netplan", "/usr/lib/netplan", "/var/lib/NetworkManager", "/run/sailwright-networkmanager.", "/proc/"} {
				finalize = strings.ReplaceAll(finalize, path, dir+path)
			}
			writeQemuTestFile(t, dir, "finalize.sh", finalize, 0o600)
			writeQemuTestFile(t, dir, "tmp/sailwright-check-root-size.sh", "exit 0\n", 0o600)
			writeQemuTestFile(t, dir, "tmp/sailwright-parse-link-dns.py", readRepoFile(t, ubuntuCloudImageSeedDir+"/parse-link-dns.py"), 0o600)
			writeQemuTestFile(t, dir, "etc/netplan/50-cloud-init.yaml", "network: {}\n", 0o600)
			if tc.extra {
				writeQemuTestFile(t, dir, "etc/netplan/60-extra.yaml", "network: {}\n", 0o600)
			}
			stateFiles := map[string]string{"internal-lease.lease": "build address", "secret_key": "build key", "timestamps": "build timestamps"}
			for name, content := range stateFiles {
				writeQemuTestFile(t, dir, "var/lib/NetworkManager/"+name, content, 0o600)
			}
			if err := os.MkdirAll(filepath.Join(dir, "run"), 0o700); err != nil {
				t.Fatal(err)
			}
			procDir := filepath.Join(dir, "proc/123")
			if err := os.MkdirAll(procDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("/", filepath.Join(procDir, "root")); err != nil {
				t.Fatal(err)
			}
			find, err := exec.LookPath("find")
			if err != nil {
				t.Fatal(err)
			}
			for _, command := range []string{"sudo", "systemctl", "journalctl", "netplan", "ip", "networkctl", "nmcli", "resolvectl", "nm-online", "NetworkManager", "systemd-mount", "find"} {
				writeQemuTestFile(t, dir, "bin/"+command, shim, 0o700)
			}
			writeQemuTestFile(t, dir, "bin/timeout", cloudImageTimeoutShim, 0o700)
			calls := filepath.Join(dir, "calls")
			finalizePath := filepath.Join(dir, "finalize.sh")
			slowDNS := tc.config["TEST_DNS_SLOW"] != ""
			timingPath := filepath.Join(dir, "dns-poll-timing.json")
			ctx := t.Context()
			if slowDNS {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, time.Minute)
				defer cancel()
			}
			cmd := exec.CommandContext(ctx, "sh", finalizePath)
			cmd.Env = []string{
				"SW_UBUNTU_TYPE=" + tc.ubuntuType,
				"SW_DISK_SIZE_BYTES=21474836480",
				"PATH=" + filepath.Join(dir, "bin") + string(os.PathListSeparator) + os.Getenv("PATH"),
				"TEST_CALLS=" + calls,
				"TEST_ROOT=" + dir,
				"TEST_FIND=" + find,
			}
			if slowDNS {
				cmd.Env = append(cmd.Env, "TEST_DNS_POLL_TIMING="+timingPath)
				cmd.WaitDelay = time.Second
			}
			dns := "10.0.2.2"
			if override, ok := tc.config["TEST_POST_DNS"]; ok {
				dns = override
			}
			if tc.netplanFail {
				cmd.Env = append(cmd.Env, "TEST_NETPLAN_FAIL=true")
			}
			for key, value := range tc.config {
				cmd.Env = append(cmd.Env, key+"="+value)
			}
			output, err := cmd.CombinedOutput()
			if slowDNS && ctx.Err() != nil {
				t.Fatalf("finalize.sh watchdog expired: %v\n%s", ctx.Err(), output)
			}
			if (err != nil) != (tc.wantFail != "") || !strings.Contains(string(output), tc.wantFail) {
				t.Fatalf("finalize.sh error = %v, want failure %q\n%s", err, tc.wantFail, output)
			}
			if slowDNS {
				if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 {
					t.Errorf("finalize.sh should exit 1 after the timed-out DNS poll, got %v\n%s", err, output)
				}
				var timing struct {
					Args    []string
					Status  int
					Seconds float64
					Stderr  string
				}
				data, err := os.ReadFile(timingPath)
				if err != nil {
					t.Errorf("read DNS poll timing: %v", err)
				} else if err := json.Unmarshal(data, &timing); err != nil {
					t.Errorf("decode DNS poll timing: %v", err)
				} else {
					wantArgs := []string{"--signal=KILL", "2", "sh", finalizePath, "--poll", "link_dns", "ens3", "empty"}
					if !slices.Equal(timing.Args, wantArgs) || timing.Status != -int(syscall.SIGKILL) ||
						timing.Seconds < 1.9 || timing.Seconds >= 4 {
						t.Errorf("DNS poll process group was not killed near its two-second deadline: %+v", timing)
					}
					if !strings.Contains(timing.Stderr, "slow DNS probe started") ||
						strings.Contains(timing.Stderr, "slow DNS probe finished") {
						t.Errorf("slow DNS probe should start and be killed before finishing: %q", timing.Stderr)
					}
					t.Logf("DNS poll status %d, poll exited and probe stderr closed after %.3fs", timing.Status, timing.Seconds)
				}
			}
			raw, err := os.ReadFile(calls)
			if err != nil {
				t.Fatal(err)
			}
			var netplanCalls, callLines []string
			for _, call := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
				callLines = append(callLines, call)
				if strings.HasPrefix(call, "netplan ") || strings.HasPrefix(call, "sudo -A netplan ") {
					netplanCalls = append(netplanCalls, call)
				}
			}
			disabled := strings.Contains(string(raw), handover+"\n")
			ups := strings.Count(string(raw), "\n"+activate+"\n")
			stoppedAt := slices.Index(callLines, stopWaitOnline)
			resetAt := slices.Index(callLines, resetWaitOnline)
			completedHandover := tc.wantFail == "" || strings.HasPrefix(tc.wantFail, "SW_BENCH_CHECK")
			wantStop := tc.ubuntuType == "desktop" && completedHandover
			wantReset := tc.config["TEST_WAIT_ONLINE_FAILED"] != ""
			if (stoppedAt >= 0) != wantStop || (resetAt >= 0) != wantReset ||
				(wantStop && stoppedAt <= slices.Index(callLines, handover)) ||
				(wantReset && resetAt <= stoppedAt) ||
				strings.Count(string(raw), "sudo -A systemctl reset-failed") != strings.Count(string(raw), resetWaitOnline) {
				t.Errorf("wait-online stop/reset order or scope is wrong\n%s", raw)
			}

			if tc.name == "server" {
				if !slices.Equal(netplanCalls, []string{"sudo -A netplan generate"}) || disabled || ups != 0 ||
					strings.Contains(string(raw), "NetworkManager") || strings.Contains(string(raw), "networkctl") ||
					strings.Contains(string(output), "nm_build_state") {
					t.Errorf("server netplan calls %q, networkd disabled %t\n%s", netplanCalls, disabled, raw)
				}
				return
			}
			// The persisted files are proven offline before anything changes the
			// live /run.
			renderRoot := regexp.MustCompile(`^netplan generate --root-dir ` + regexp.QuoteMeta(dir) + `/tmp/sailwright-netplan\.[A-Za-z0-9]+$`)
			proven := len(netplanCalls) > 0 && renderRoot.MatchString(netplanCalls[0])
			if !proven || len(netplanCalls) > 2 ||
				(len(netplanCalls) == 2 && netplanCalls[1] != "sudo -A netplan generate") {
				t.Errorf("desktop netplan calls %q, want the offline render, then the live generate", netplanCalls)
			}
			if leftover, _ := filepath.Glob(filepath.Join(dir, "tmp", "sailwright-netplan.*")); len(leftover) > 0 {
				t.Errorf("render root left behind: %v", leftover)
			}
			if _, err := os.Stat(filepath.Join(dir, "etc/netplan/50-cloud-init.yaml")); !os.IsNotExist(err) {
				t.Errorf("cloud-init netplan file not removed: %v", err)
			}
			if persisted, err := os.ReadFile(filepath.Join(dir, "etc/netplan/90-sailwright-network.yaml")); err != nil ||
				!strings.Contains(string(persisted), "renderer: NetworkManager") {
				t.Errorf("persisted netplan %q, %v lacks the NetworkManager renderer", persisted, err)
			}
			if ups != tc.wantUps {
				t.Errorf("%d NetworkManager activations, want %d\n%s", ups, tc.wantUps, raw)
			}
			// networkd lets the link go before NetworkManager activates it, and
			// NetworkManager runs with the netplan configuration loaded.
			order := []string{"sudo -A netplan generate", "sudo -A systemctl start NetworkManager.service",
				"sudo -A networkctl reload", "networkctl list --no-legend --no-pager ens3", "resolvectl dns ens3",
				"sudo -A nmcli general reload conf", "sudo -A nmcli connection reload",
				"sudo -A nmcli device set ens3 managed yes", "sudo -A " + activate}
			if tc.wantUps > 0 {
				next := 0
				for _, call := range callLines {
					if next < len(order) && call == order[next] {
						next++
					}
				}
				if next != len(order) {
					t.Errorf("handover calls out of order, missing %q\n%s", order[next], raw)
				}
			}
			// The units change only once the live handover is proven; a failed
			// handover prints the bounded diagnostic dump.
			if disabled != completedHandover ||
				strings.Contains(string(raw), "sudo -A systemctl enable NetworkManager.service\n") != completedHandover {
				t.Errorf("handover units changed %t with failure %q\n%s", disabled, tc.wantFail, raw)
			}
			diagnostics := strings.Count(string(output), "SW_NETWORK_DIAG ")
			wantDiagnostics := !completedHandover || wantReset
			if (diagnostics > 0) != wantDiagnostics || diagnostics > 80 {
				t.Errorf("%d network diagnostic lines with failure %q\n%s", diagnostics, tc.wantFail, output)
			}
			for _, line := range []string{
				"SW_NETWORK_DIAG systemd-networkd-wait-online.service loaded failed failed",
				"SW_NETWORK_DIAG wait-online journal",
			} {
				if strings.Contains(string(output), line) != wantDiagnostics {
					t.Errorf("expected diagnostic %q present = %t\n%s", line, wantDiagnostics, output)
				}
			}
			wantSummary := "SW_NETWORK_HANDOVER ens3 NetworkManager=netplan-default dns=" + strings.Join(strings.Fields(dns), ",") + "\n"
			if strings.Contains(string(output), wantSummary) != completedHandover {
				t.Errorf("handover summary %q, want present %t\n%s", wantSummary, completedHandover, output)
			}
			wantSealed := tc.wantFail == ""
			if strings.Contains(string(output), "SW_BENCH_CHECK nm_build_state pass") != wantSealed {
				t.Errorf("unexpected seal result, want success %t\n%s", wantSealed, output)
			}
			if !wantSealed {
				return
			}
			if files, err := os.ReadDir(filepath.Join(dir, "state/nm-on-disk")); err != nil || len(files) != 0 {
				t.Errorf("persistent NetworkManager state = %v, %v", files, err)
			}
			for name, want := range stateFiles {
				content, err := os.ReadFile(filepath.Join(dir, "var/lib/NetworkManager", name))
				if err != nil || string(content) != want {
					t.Errorf("live NetworkManager state %s = %q, %v, want %q", name, content, err, want)
				}
			}
		})
	}
}

// packer console does not run variable validation blocks and packer validate needs
// the QEMU plugin, so evaluate each validation condition directly.
func TestUbuntuCloudImageTemplateRejectsUnsupportedSettings(t *testing.T) {
	t.Parallel()

	template := readRepoFile(t, ubuntuCloudImageTemplatePath)
	for _, tc := range []struct {
		name, invalid, message string
	}{
		{"ubuntu_type", "minimal", "must be server or desktop"},
		{"cidata_iso_path", "", "must name the CIDATA ISO"},
		{"cloud_disk_size_gib", "3", "whole number of at least 4"},
		{"cloud_disk_size_gib", "10.5", "whole number of at least 4"},
		{"perf_amd64_disk_interface", "virtio", "does not apply to the cloud image install source"},
		{"perf_export_method", "mv", "does not apply to the cloud image install source"},
		{"perf_minimal_source", "true", "does not apply to the cloud image install source"},
		{"perf_autoinstall_virtual_kernel", "true", "does not apply to the cloud image install source"},
		{"perf_keep_installer_kernel", "true", "does not apply to the cloud image install source"},
		{"perf_skip_optional_software", "true", "does not apply to the cloud image install source"},
		{"perf_cloudimg_upgrade", "security", "must be 'unattended', 'batch' or 'off'"},
		{"perf_cloudimg_upgrade", "", "must be 'unattended', 'batch' or 'off'"},
	} {
		t.Run(tc.name+"="+tc.invalid, func(t *testing.T) {
			t.Parallel()

			block, ok := textBetween(template, "variable \""+tc.name+"\" {\n", "\n}\n")
			if !ok {
				t.Fatalf("variable %s is not declared", tc.name)
			}
			condition := regexp.MustCompile(`(?m)^\s*condition\s*=\s*(.+)$`).FindStringSubmatch(block)
			message := regexp.MustCompile(`(?m)^\s*error_message\s*=\s*"(.+)"$`).FindStringSubmatch(block)
			if condition == nil || message == nil || !strings.Contains(message[1], tc.message) {
				t.Fatalf("variable %s has no validation with a message about %q", tc.name, tc.message)
			}
			// The wrappers' values and the defaults pass; the invalid value fails.
			invalid := cloudImageTemplateVars("linux", "amd64", "amd64", map[string]string{tc.name: tc.invalid})
			for want, vars := range map[string]map[string]string{
				"true":  cloudImageTemplateVars("linux", "amd64", "amd64", nil),
				"false": invalid,
			} {
				got, err := evalCloudImageTemplate(t, vars, condition[1])
				if err != nil {
					t.Fatal(err)
				}
				if got != want {
					t.Errorf("validation of %s=%q: got %s, want %s", tc.name, vars[tc.name], got, want)
				}
			}
		})
	}
}

// The installer template, its seed and its wrapper arguments stay untouched by the
// cloud image: the golden tests cover the template, this covers the wrapper argv.
func TestQemuUbuntuBuildArgsAddInstallSourceOnlyForCloudImage(t *testing.T) {
	base := VirtualMachineConfig{
		OS: "ubuntu", UbuntuType: "server", Arch: "amd64",
		HostOs: HostOsLinux, VirtualizationEngine: VirtualizationEngineQemu,
		VncPort: 5901, Cpus: 2, MemoryMB: 2048,
	}
	for source, want := range map[string]bool{"": false, InstallSourceInstaller: false, InstallSourceCloudImage: true} {
		config := base
		config.InstallSource = source
		args := qemuUbuntuBuildArgs(config, "/wrapper.sh")
		index := slices.Index(args, "--install-source")
		if got := index >= 0; got != want {
			t.Errorf("install source %q: --install-source present = %v, want %v (%v)", source, got, want, args)
		}
		if want && (index+1 >= len(args) || args[index+1] != InstallSourceCloudImage) {
			t.Errorf("install source %q: args %v", source, args)
		}
	}
}

func TestValidateInstallSource(t *testing.T) {
	server := VirtualMachineConfig{OS: "ubuntu", UbuntuType: "server", Arch: "arm64", HostOs: HostOsLinux, VirtualizationEngine: VirtualizationEngineQemu}
	for _, tc := range []struct {
		name   string
		modify func(*VirtualMachineConfig)
		want   string
	}{
		{name: "empty means installer", modify: func(c *VirtualMachineConfig) { c.OS = "windows11"; c.UbuntuType = "" }},
		{name: "installer everywhere", modify: func(c *VirtualMachineConfig) { c.InstallSource = InstallSourceInstaller; c.UbuntuType = "desktop" }},
		{name: "cloud image on Linux QEMU", modify: func(c *VirtualMachineConfig) { c.InstallSource = InstallSourceCloudImage }},
		{name: "cloud image on macOS UTM", modify: func(c *VirtualMachineConfig) {
			c.InstallSource = InstallSourceCloudImage
			c.HostOs = HostOsDarwin
			c.VirtualizationEngine = VirtualizationEngineUtm
		}},
		{name: "unknown source", modify: func(c *VirtualMachineConfig) { c.InstallSource = "netboot" }, want: `invalid install source "netboot"`},
		{name: "desktop on Linux QEMU", modify: func(c *VirtualMachineConfig) {
			c.InstallSource = InstallSourceCloudImage
			c.UbuntuType = "desktop"
		}},
		{name: "desktop on macOS UTM", modify: func(c *VirtualMachineConfig) {
			c.InstallSource = InstallSourceCloudImage
			c.UbuntuType = "desktop"
			c.HostOs = HostOsDarwin
			c.VirtualizationEngine = VirtualizationEngineUtm
		}, want: "desktop type only on Linux hosts with QEMU"},
		{name: "unknown type", modify: func(c *VirtualMachineConfig) {
			c.InstallSource = InstallSourceCloudImage
			c.UbuntuType = "minimal"
		}, want: "only available for the server and desktop types"},
		{name: "other OS", modify: func(c *VirtualMachineConfig) {
			c.InstallSource = InstallSourceCloudImage
			c.OS = "windows11"
		}, want: "only available for ubuntu"},
		{name: "Hyper-V", modify: func(c *VirtualMachineConfig) {
			c.InstallSource = InstallSourceCloudImage
			c.HostOs = HostOsWindows
			c.VirtualizationEngine = VirtualizationEngineHyperv
		}, want: "only available for QEMU builds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := server
			tc.modify(&config)
			err := ValidateInstallSource(config)
			if tc.want == "" && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("error %v, want %q", err, tc.want)
			}
		})
	}
}

func TestUbuntuCloudImagePinsAreConsistent(t *testing.T) {
	t.Parallel()

	serialFormat := regexp.MustCompile(`^[0-9]{8}(\.[0-9]+)?$`)
	shaFormat := regexp.MustCompile(`^[0-9a-f]{64}$`)
	for _, arch := range []string{"amd64", "arm64"} {
		serial, sha, err := ubuntuCloudImagePin(arch)
		if err != nil {
			t.Fatal(err)
		}
		if !serialFormat.MatchString(serial) || !shaFormat.MatchString(sha) {
			t.Errorf("%s pin %q / %q is malformed", arch, serial, sha)
		}
		wantURL := "https://cloud-images.ubuntu.com/releases/noble/release-" + serial + "/ubuntu-24.04-server-cloudimg-" + arch + ".img"
		if got := ubuntuCloudImageURL(arch, serial); got != wantURL {
			t.Errorf("URL %q, want %q", got, wantURL)
		}
		dep := ubuntuCloudImageDependency(arch)
		if dep.Source != wantURL || dep.Checksum != "sha256:"+sha {
			t.Errorf("%s dependency %s %s does not follow the pin", arch, dep.Source, dep.Checksum)
		}
		if filepath.Base(dep.LocalPath) != "ubuntu-24.04-server-cloudimg-"+serial+"-"+arch+".img" {
			t.Errorf("%s cache name %q does not carry the serial", arch, filepath.Base(dep.LocalPath))
		}

		upper := strings.ToUpper(arch)
		for _, script := range []string{ubuntuQemuScriptPath, ubuntuMacOSQemuScriptPath} {
			wrapper := readRepoFile(t, script)
			assertContainsAll(t, script, wrapper,
				fmt.Sprintf("UBUNTU_CLOUDIMG_%s_SERIAL=\"%s\"\n", upper, serial),
				fmt.Sprintf("UBUNTU_CLOUDIMG_%s_SHA256=\"%s\"\n", upper, sha),
				"https://cloud-images.ubuntu.com/releases/noble/release-${serial}/ubuntu-24.04-server-cloudimg-${arch}.img",
				"$cache_dir/linux/ubuntu-24.04-server-cloudimg-${serial}-${arch}.img",
			)
		}
	}
	if _, _, err := ubuntuCloudImagePin("riscv64"); err == nil {
		t.Error("an unpinned architecture returned a pin")
	}
}

// Renovate updates the serial and the digest of each architecture together, from
// the Simple Streams index, in one grouped pull request.
func TestRenovateUpdatesUbuntuCloudImagePins(t *testing.T) {
	t.Parallel()

	var config struct {
		CustomManagers []struct {
			ManagerFilePatterns []string `json:"managerFilePatterns"`
			MatchStrings        []string `json:"matchStrings"`
			DepNameTemplate     string   `json:"depNameTemplate"`
		} `json:"customManagers"`
		CustomDatasources map[string]struct {
			DefaultRegistryURLTemplate string   `json:"defaultRegistryUrlTemplate"`
			Format                     string   `json:"format"`
			Transform                  []string `json:"transformTemplates"`
		} `json:"customDatasources"`
		PackageRules []struct {
			MatchPackageNames []string `json:"matchPackageNames"`
			GroupName         string   `json:"groupName"`
		} `json:"packageRules"`
	}
	if err := json.Unmarshal([]byte(readRepoFile(t, "renovate.json")), &config); err != nil {
		t.Fatal(err)
	}
	grouped := map[string]bool{}
	for _, rule := range config.PackageRules {
		if rule.GroupName == "Ubuntu cloud images" {
			for _, name := range rule.MatchPackageNames {
				grouped[name] = true
			}
		}
	}

	for _, arch := range []string{"amd64", "arm64"} {
		depName := "ubuntu-cloudimg-noble-" + arch
		datasource, ok := config.CustomDatasources[depName]
		if !ok {
			t.Fatalf("no custom datasource %s", depName)
		}
		if datasource.Format != "json" || datasource.DefaultRegistryURLTemplate != "https://cloud-images.ubuntu.com/releases/streams/v1/com.ubuntu.cloud:released:download.json" ||
			len(datasource.Transform) != 1 || !strings.Contains(datasource.Transform[0], `"com.ubuntu.cloud:server:24.04:`+arch+`"`) ||
			!strings.Contains(datasource.Transform[0], `"digest"`) {
			t.Errorf("datasource %s does not read serial and digest of %s from the Simple Streams index: %+v", depName, arch, datasource)
		}
		if !grouped[depName] {
			t.Errorf("%s is not in the Ubuntu cloud images group", depName)
		}

		serial, sha, err := ubuntuCloudImagePin(arch)
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{"pkg/build/dependencies.go", ubuntuQemuScriptPath, ubuntuMacOSQemuScriptPath} {
			content := readRepoFile(t, path)
			found := false
			for _, manager := range config.CustomManagers {
				covers := false
				for _, pattern := range manager.ManagerFilePatterns {
					re, err := regexp.Compile(strings.TrimSuffix(strings.TrimPrefix(pattern, "/"), "/"))
					if err == nil && re.MatchString(path) {
						covers = true
					}
				}
				if !covers {
					continue
				}
				for _, matchString := range manager.MatchStrings {
					re, err := regexp.Compile(matchString)
					if err != nil {
						continue
					}
					for _, match := range re.FindAllStringSubmatch(content, -1) {
						name := match[re.SubexpIndex("depName")]
						if re.SubexpIndex("depName") < 0 || name != depName {
							continue
						}
						found = true
						if got := match[re.SubexpIndex("currentValue")]; got != serial {
							t.Errorf("%s: Renovate captures serial %q, want %q", path, got, serial)
						}
						if index := re.SubexpIndex("currentDigest"); index < 0 || match[index] != sha {
							t.Errorf("%s: Renovate does not capture the %s digest next to the serial", path, arch)
						}
					}
				}
			}
			if !found {
				t.Errorf("%s: no Renovate regex manager updates %s", path, depName)
			}
		}
	}
}

func TestUbuntuCloudImageDependenciesFollowInstallSource(t *testing.T) {
	t.Parallel()

	config := func(ubuntuType, arch, source string) VirtualMachineConfig {
		return VirtualMachineConfig{OS: "ubuntu", UbuntuType: ubuntuType, Arch: arch, HostOs: HostOsLinux,
			VirtualizationEngine: VirtualizationEngineQemu, InstallSource: source}
	}
	matching := func(vm VirtualMachineConfig) []string {
		var names []string
		for _, dep := range getWebFileDependencies() {
			if webFileDependencyMatchesVMConfig(dep, vm) {
				names = append(names, filepath.Base(dep.LocalPath))
			}
		}
		return names
	}
	for _, buildType := range []string{"server", "desktop"} {
		for _, arch := range []string{"amd64", "arm64"} {
			serial, _, err := ubuntuCloudImagePin(arch)
			if err != nil {
				t.Fatal(err)
			}
			cloudImage := ubuntuCloudImageCacheName(arch, serial)
			cloud := matching(config(buildType, arch, InstallSourceCloudImage))
			if !slices.Contains(cloud, cloudImage) {
				t.Errorf("%s %s cloud image build does not download %s: %v", buildType, arch, cloudImage, cloud)
			}
			for _, name := range cloud {
				if strings.Contains(name, "live-server") {
					t.Errorf("%s cloud image build downloads the installer ISO %s", arch, name)
				}
			}
			for _, source := range []string{"", InstallSourceInstaller} {
				if slices.Contains(matching(config(buildType, arch, source)), cloudImage) {
					t.Errorf("%s installer build downloads the cloud image", arch)
				}
			}
			if arch == "arm64" && !slices.ContainsFunc(cloud, func(name string) bool { return strings.HasPrefix(name, "qemu-efi-aarch64") }) {
				t.Errorf("arm64 %s cloud image build does not download the AAVMF firmware: %v", buildType, cloud)
			}
		}
	}

	// macOS keeps the cloud image for the server type only.
	utmDesktop := VirtualMachineConfig{OS: "ubuntu", UbuntuType: "desktop", Arch: "arm64", HostOs: HostOsDarwin,
		VirtualizationEngine: VirtualizationEngineUtm, InstallSource: InstallSourceCloudImage}
	for _, name := range matching(utmDesktop) {
		if strings.Contains(name, "cloudimg") {
			t.Errorf("macOS desktop downloads the cloud image %s", name)
		}
	}
}

func TestBuildReusesArtifactOnlyFromRequestedInstallSource(t *testing.T) {
	t.Parallel()

	newConfig := func(t *testing.T, ubuntuType, source string) (VirtualMachineConfig, string) {
		artifact := filepath.Join(t.TempDir(), "qemu-ubuntu-"+ubuntuType+"-packer-amd64.qcow2")
		return VirtualMachineConfig{OS: "ubuntu", UbuntuType: ubuntuType, Arch: "amd64", HostOs: HostOsLinux,
			VirtualizationEngine: VirtualizationEngineQemu, InstallSource: source,
			ExpectedBuildArtifacts: []string{artifact}}, artifact
	}
	for _, tc := range []struct {
		name      string
		recorded  string
		unmarked  bool
		requested string
		reuse     bool
	}{
		{name: "unmarked counts as installer", unmarked: true, requested: "", reuse: true},
		{name: "unmarked rebuilds for cloud image", unmarked: true, requested: InstallSourceCloudImage},
		{name: "installer reused by installer", recorded: InstallSourceInstaller, requested: InstallSourceInstaller, reuse: true},
		{name: "installer rebuilt for cloud image", recorded: "", requested: InstallSourceCloudImage},
		{name: "cloud image reused by cloud image", recorded: InstallSourceCloudImage, requested: InstallSourceCloudImage, reuse: true},
		{name: "cloud image rebuilt for installer", recorded: InstallSourceCloudImage, requested: ""},
	} {
		// The desktop records and compares its install source like the server.
		for _, ubuntuType := range []string{"server", "desktop"} {
			t.Run(ubuntuType+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				config, artifact := newConfig(t, ubuntuType, tc.requested)
				writeTestFile(t, artifact, "image")
				if !tc.unmarked {
					// A cloud image marker of this version records the upgrade mode
					// (see TestBuildReusesCloudImageOnlyWithRequestedUpgradeMode).
					if err := markBuildArtifactsCompleteWithBuildInputs([]string{artifact}, false, tc.recorded, "batch"); err != nil {
						t.Fatal(err)
					}
				}
				reuse, err := checkIfBuildArtifactsExistWithEnv(config, noEnv)
				if err != nil {
					t.Fatal(err)
				}
				if reuse != tc.reuse {
					t.Errorf("build reuses the artifact = %v, want %v", reuse, tc.reuse)
				}
				// Deploys use any usable artifact, whatever it was built from.
				exists, err := BuildArtifactsExistQuiet(config)
				if err != nil || !exists {
					t.Errorf("deploy existence check = %v, %v; want true", exists, err)
				}
			})
		}
	}
}

func TestInstallerCompletionMarkerHasNoInstallSource(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	installer := filepath.Join(dir, "installer.qcow2")
	cloud := filepath.Join(dir, "cloud.qcow2")
	writeTestFile(t, installer, "image")
	writeTestFile(t, cloud, "image")
	if err := markBuildArtifactsCompleteWithInstallSource([]string{installer}, false, InstallSourceInstaller); err != nil {
		t.Fatal(err)
	}
	if err := markBuildArtifactsCompleteWithInstallSource([]string{cloud}, false, InstallSourceCloudImage); err != nil {
		t.Fatal(err)
	}
	read := func(artifact string) string {
		data, err := os.ReadFile(artifactCompletionMarkerPath(artifact))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	if marker := read(installer); strings.Contains(marker, "install_source") {
		t.Errorf("installer marker records an install source: %s", marker)
	}
	if marker := read(cloud); !regexp.MustCompile(`"install_source":\s*"cloudimg"`).MatchString(marker) {
		t.Errorf("cloud image marker lacks its install source: %s", marker)
	}
	assertArtifactState(t, ArtifactStateExists, installer, cloud)
}

// cloudImageWrapperFixture prepares a project root with the wrappers, both templates,
// the seed helpers and shims for the host tools.
func cloudImageWrapperFixture(t *testing.T, script string) string {
	t.Helper()

	root := t.TempDir()
	writeTemplateInto(t, root, readRepoFile(t, ubuntuQemuTemplatePath))
	writeQemuTestFile(t, root, ubuntuCloudImageTemplatePath, readRepoFile(t, ubuntuCloudImageTemplatePath), 0o600)
	for _, file := range []string{"user-data.pkrtpl", "meta-data.pkrtpl", "network-config.pkrtpl", "finalize.sh", "check-root-size.sh", "parse-link-dns.py"} {
		path := ubuntuCloudImageSeedDir + "/" + file
		writeQemuTestFile(t, root, path, readRepoFile(t, path), 0o600)
	}
	for _, path := range []string{script, filepath.Dir(script) + "/cloud-image-build.sh", ubuntuQemuSeedDir + "/qemu-server/create-cidata.sh", ubuntuQemuSeedDir + "/qemu-server/validate.sh"} {
		writeQemuTestFile(t, root, path, readRepoFile(t, path), 0o600)
	}
	writeQemuTestFile(t, root, "scripts/macos/download-arm64-uefi.sh", "exit 0\n", 0o600)
	for _, firmware := range []string{"AAVMF_CODE.no-secboot.fd", "AAVMF_VARS.fd"} {
		writeQemuTestFile(t, root, "cache/qemu-uefi/usr/share/AAVMF/"+firmware, "fixture", 0o600)
	}
	const shim = `#!/usr/bin/env bash
printf '%s\n' "${0##*/} $*" >> "$TEST_CALLS"
case "${0##*/}" in
    uname) if [[ "$1" == -s ]]; then echo "$TEST_HOST_OS"; else echo x86_64; fi ;;
    sha256sum|shasum)
        if [[ -z "$TEST_DOWNLOAD_PLAN" || "$(<"${@: -1}")" == verified ]]; then
            echo "$TEST_IMAGE_CHECKSUM fixture"
        else
            printf '%064d fixture\n' 0
        fi ;;
    curl)
        [[ -n "$TEST_DOWNLOAD_PLAN" && "${*:1:7}" == '--fail --no-buffer --retry 10 -L -# -o' ]] || exit 99
        dest=$8
        printf '%s\n' "$dest" >> "$TEST_DOWNLOAD_PATHS"
        [[ -f "$dest" && "${dest%/*}" == "${TEST_IMAGE%/*}" && ! -e "$TEST_IMAGE" ]] || exit 99
        # The mode of the file curl writes into, while the download is in progress.
        { stat -c %a "$dest" 2>/dev/null || stat -f %Lp "$dest"; } >> "$TEST_DOWNLOAD_MODES" || exit 99
        attempt=$(wc -l < "$TEST_DOWNLOAD_PATHS" | tr -d ' ')
        result=$(sed -n "${attempt}p" "$TEST_DOWNLOAD_PLAN")
        printf '%s\n' "$result" > "$dest"
        [[ "$result" == verified || "$result" == corrupt ]] ;;
    qemu-img)
        case "$1" in
            info) if [[ "$2" == --output=json ]]; then printf '{\n    "virtual-size": %s,\n    "format": "qcow2"\n}\n' "$TEST_VIRTUAL_SIZE"; fi ;;
            convert) echo 'unsealed disk' > "$5"; [[ "$TEST_FAIL_TOOL" != convert ]] ;;
            resize) [[ "$TEST_FAIL_TOOL" != resize ]] ;;
            *) exit 99 ;;
        esac ;;
    packer)
        case "$1" in
            init) exit 0 ;;
            console) [[ "$TEST_FAIL_TOOL" != console ]] || exit 1; exec "$TEST_PACKER" "$@" ;;
            build)
                printf 'cloudimg_upgrade=%s\n' "${PKR_VAR_perf_cloudimg_upgrade:-}" >> "$TEST_CALLS"
                printf '%s\n' "$@" > "$TEST_BUILD_ARGS"
                [[ "$TEST_FAIL_TOOL" != build ]] || exit 1
                for arg in "$@"; do
                    case "$arg" in artifact_output_path=*) echo 'sealed disk' > "${arg#*=}" ;; esac
                done ;;
            *) exit 99 ;;
        esac ;;
    *) exit 99 ;;
esac
`
	for _, name := range []string{"uname", "sha256sum", "shasum", "qemu-img", "packer", "curl"} {
		writeQemuTestFile(t, root, "bin/"+name, shim, 0o700)
	}
	return root
}

func TestUbuntuQemuWrappersPrepareCloudImage(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the Ubuntu wrappers need a Unix shell")
	}
	packer := requirePacker(t)
	if _, err := exec.LookPath("xorriso"); err != nil {
		t.Skip("xorriso is needed to create and extract the CIDATA seed")
	}

	for script, host := range map[string]string{
		ubuntuQemuScriptPath:      "Linux",
		ubuntuMacOSQemuScriptPath: "Darwin",
	} {
		type wrapperCase struct {
			name, arch, ubuntuType, diskSize, checksum string
			virtualSize                                int64
			wantError, failTool                        string
			darwinError                                string
			downloads                                  []string
			option, optionValue                        string
			managedPath, managedAlias, omitOutput      bool
			managedBuild                               bool
		}
		cases := []wrapperCase{
			{name: "amd64", arch: "amd64", ubuntuType: "server"},
			{name: "arm64 with 20G and unattended upgrade", arch: "arm64", ubuntuType: "server", diskSize: "20", option: "perf_cloudimg_upgrade", optionValue: "unattended"},
			{name: "managed staged publication", arch: "amd64", ubuntuType: "server", managedBuild: true},
			{name: "managed final path", arch: "amd64", ubuntuType: "server", managedPath: true, wantError: "use sailwright build ubuntu"},
			{name: "managed final path alias", arch: "amd64", ubuntuType: "server", managedPath: true, managedAlias: true, wantError: "use sailwright build ubuntu"},
			{name: "no explicit output", arch: "amd64", ubuntuType: "server", managedPath: true, omitOutput: true, wantError: "require --artifact-output-path"},
			{name: "image conversion fails", arch: "amd64", ubuntuType: "server", failTool: "convert"},
			{name: "image resize fails", arch: "amd64", ubuntuType: "server", failTool: "resize"},
			{name: "seed render fails", arch: "amd64", ubuntuType: "server", failTool: "console"},
			{name: "packer build fails", arch: "amd64", ubuntuType: "server", failTool: "build"},
			{name: "checksum mismatch", arch: "amd64", ubuntuType: "server", checksum: strings.Repeat("f", 64), wantError: "Checksum mismatch"},
			{name: "retry corrupt download", arch: "amd64", ubuntuType: "server", downloads: []string{"corrupt", "verified"}},
			{name: "retry partial transfer", arch: "amd64", ubuntuType: "server", downloads: []string{"partial", "verified"}},
			{name: "exhaust corrupt downloads", arch: "amd64", ubuntuType: "server", downloads: []string{"corrupt", "corrupt", "corrupt"}, wantError: "Checksum mismatch"},
			{name: "exhaust partial transfers", arch: "amd64", ubuntuType: "server", downloads: []string{"partial", "partial", "partial"}, wantError: "Failed to download the Ubuntu cloud image"},
			{name: "disk smaller than image", arch: "amd64", ubuntuType: "server", diskSize: "4", virtualSize: 5 << 30, wantError: "smaller than the cloud image"},
			{name: "invalid disk size", arch: "amd64", ubuntuType: "server", diskSize: "3", wantError: "Invalid cloud disk size"},
			// Only the Linux wrapper builds the desktop from the cloud image.
			{name: "desktop", arch: "amd64", ubuntuType: "desktop", darwinError: "builds only the server type"},
			{name: "arm64 desktop", arch: "arm64", ubuntuType: "desktop", darwinError: "builds only the server type"},
			{name: "managed desktop staged publication", arch: "amd64", ubuntuType: "desktop", managedBuild: true, darwinError: "builds only the server type"},
		}
		for _, option := range []struct{ name, value string }{
			{"perf_amd64_disk_interface", "ide"}, {"perf_export_method", "cp"}, {"perf_minimal_source", "false"},
			{"perf_autoinstall_virtual_kernel", "false"}, {"perf_keep_installer_kernel", "false"}, {"perf_skip_optional_software", "false"},
			{"perf_minimal_source", ""},
		} {
			cases = append(cases, wrapperCase{name: option.name + "=" + option.value, arch: "amd64", ubuntuType: "server",
				option: option.name, optionValue: option.value, wantError: "PKR_VAR_" + option.name + " does not apply"})
		}
		for _, tc := range cases {
			t.Run(host+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				if host == "Darwin" && tc.darwinError != "" {
					tc.wantError = tc.darwinError
				}
				root := cloudImageWrapperFixture(t, script)
				serial, sha, err := ubuntuCloudImagePin(tc.arch)
				if err != nil {
					t.Fatal(err)
				}
				image := filepath.Join(root, "cache/linux", ubuntuCloudImageCacheName(tc.arch, serial))
				if len(tc.downloads) == 0 {
					writeQemuTestFile(t, filepath.Dir(image), filepath.Base(image), "fixture", 0o600)
				}
				checksum := sha
				if tc.checksum != "" {
					checksum = tc.checksum
				}
				virtualSize := tc.virtualSize
				if virtualSize == 0 {
					virtualSize = 3758096384
				}
				dir := t.TempDir()
				calls := filepath.Join(dir, "calls")
				buildArgs := filepath.Join(dir, "build.args")
				artifact := filepath.Join(dir, "output.qcow2")
				if tc.managedPath || tc.managedBuild {
					artifact = filepath.Join(root, "cache/ubuntu/qemu-ubuntu-"+tc.ubuntuType+"-packer-"+tc.arch+".qcow2")
				}
				writeQemuTestFile(t, filepath.Dir(artifact), filepath.Base(artifact), "previous disk", 0o600)
				outputPath := artifact
				if tc.managedAlias {
					alias := filepath.Join(dir, "cache-alias")
					if err := os.Symlink(filepath.Dir(artifact), alias); err != nil {
						t.Fatal(err)
					}
					outputPath = filepath.Join(alias, strings.ToUpper(filepath.Base(artifact)))
				}
				var finish func(bool) error
				if tc.managedBuild {
					if err := markBuildArtifactsCompleteWithInstallSource([]string{artifact}, false, InstallSourceInstaller); err != nil {
						t.Fatal(err)
					}
					config, err := withStagedBuildArtifacts(VirtualMachineConfig{
						OS: "ubuntu", UbuntuType: tc.ubuntuType, Arch: tc.arch, VirtualizationEngine: VirtualizationEngineQemu,
						InstallSource: InstallSourceCloudImage, ExpectedBuildArtifacts: []string{artifact},
					})
					if err != nil {
						t.Fatal(err)
					}
					outputPath, _ = firstStagedBuildArtifact(config)
					var reuse bool
					reuse, finish, err = prepareBuildArtifactsForBuild(config)
					if err != nil || reuse {
						t.Fatalf("prepare staged rebuild: reuse=%t err=%v", reuse, err)
					}
				}
				packerOutput := filepath.Join(dir, "packer-output")
				writeQemuTestFile(t, packerOutput, "keep", "previous Packer output", 0o600)
				env := map[string]string{
					"PATH":                     filepath.Join(root, "bin") + string(os.PathListSeparator) + os.Getenv("PATH"),
					"DEV_ALCHEMY_APP_DATA_DIR": root,
					"DEV_ALCHEMY_QEMU_FORCE_SOFTWARE_EMULATION": "true",
					"TEST_HOST_OS":        host,
					"TEST_IMAGE_CHECKSUM": checksum,
					"TEST_VIRTUAL_SIZE":   fmt.Sprint(virtualSize),
					"TEST_PACKER":         packer,
					"TEST_CALLS":          calls,
					"TEST_BUILD_ARGS":     buildArgs,
					"TEST_FAIL_TOOL":      tc.failTool,
				}
				if tc.diskSize != "" {
					env["PKR_VAR_cloud_disk_size_gib"] = tc.diskSize
				}
				if tc.option != "" {
					env["PKR_VAR_"+tc.option] = tc.optionValue
				}
				if len(tc.downloads) > 0 {
					writeQemuTestFile(t, dir, "download-plan", strings.Join(tc.downloads, "\n")+"\n", 0o600)
					writeQemuTestFile(t, root, "bin/sleep", "#!/bin/sh\nexit 0\n", 0o700)
					writeQemuTestFile(t, filepath.Dir(image), filepath.Base(image)+".part.other", "other download", 0o600)
					env["TEST_DOWNLOAD_PLAN"] = filepath.Join(dir, "download-plan")
					env["TEST_DOWNLOAD_PATHS"] = filepath.Join(dir, "download-paths")
					env["TEST_DOWNLOAD_MODES"] = filepath.Join(dir, "download-modes")
					env["TEST_IMAGE"] = image
				}
				args := []string{script, "--project-root", root, "--arch", tc.arch, "--ubuntu-type", tc.ubuntuType,
					"--install-source", "cloudimg", "--build-output-dir", packerOutput}
				if !tc.omitOutput {
					args = append(args, "--artifact-output-path", outputPath)
				}
				cmd := exec.Command("bash", args...)
				cmd.Dir = root
				cmd.Env = packerConsoleEnv(t, env)
				output, err := cmd.CombinedOutput()
				callLog, _ := os.ReadFile(calls)
				assertFileContent := func(path, want string) {
					t.Helper()
					if content, err := os.ReadFile(path); err != nil || string(content) != want {
						t.Fatalf("file %s = %q, %v, want %q", path, content, err, want)
					}
				}
				assertFileContent(filepath.Join(packerOutput, "keep"), "previous Packer output")
				if len(tc.downloads) > 0 {
					paths, err := os.ReadFile(env["TEST_DOWNLOAD_PATHS"])
					if err != nil {
						t.Fatalf("read download attempts: %v\n%s", err, output)
					}
					attempts := strings.Split(strings.TrimSpace(string(paths)), "\n")
					if len(attempts) != len(tc.downloads) {
						t.Fatalf("download attempt paths %q, want %d attempts\n%s", attempts, len(tc.downloads), output)
					}
					modeData, err := os.ReadFile(env["TEST_DOWNLOAD_MODES"])
					if err != nil {
						t.Fatalf("read download modes: %v\n%s", err, output)
					}
					// The transfer must stay private until it is verified and published.
					modes := strings.Split(strings.TrimSpace(string(modeData)), "\n")
					if len(modes) != len(attempts) {
						t.Fatalf("download modes %q, want one per attempt %q", modes, attempts)
					}
					for i, mode := range modes {
						if mode != "600" {
							t.Errorf("attempt %d downloaded into a file with mode %s, want 600", i+1, mode)
						}
					}
					seen := make(map[string]bool)
					for i, path := range attempts {
						if path == image || filepath.Dir(path) != filepath.Dir(image) || seen[path] {
							t.Errorf("attempt %d did not use a private path beside the cache entry: %q", i+1, path)
						}
						seen[path] = true
						if _, err := os.Stat(path); !os.IsNotExist(err) {
							t.Errorf("download path %q still present or inaccessible: %v", path, err)
						}
						hashed := strings.Contains(string(callLog), "sha256sum "+path+"\n") ||
							strings.Contains(string(callLog), "shasum -a 256 "+path+"\n")
						if hashed != (tc.downloads[i] != "partial") {
							t.Errorf("attempt %d checksum verification = %t for a %s transfer", i+1, hashed, tc.downloads[i])
						}
					}
					assertFileContent(image+".part.other", "other download")
					if tc.wantError == "" {
						assertFileContent(image, "verified\n")
						// The private mktemp file is 0600; the cache entry must
						// end up world-readable like a plain download, whatever
						// the umask.
						if info, err := os.Stat(image); err != nil || info.Mode().Perm() != 0o644 {
							t.Errorf("cached cloud image mode = %v, %v, want 0644", info, err)
						}
					} else if _, err := os.Stat(image); !os.IsNotExist(err) {
						t.Errorf("cache entry present or inaccessible after download failures: %v", err)
					}
				}
				for _, parent := range []string{filepath.Dir(artifact), dir} {
					if dirs, err := filepath.Glob(filepath.Join(parent, ".cloudimg*")); err != nil || len(dirs) != 0 {
						t.Errorf("cloud scratch left after wrapper exit: %v, %v", dirs, err)
					}
				}
				if tc.failTool != "" {
					if err == nil {
						t.Fatalf("wrapper succeeded after %s failed:\n%s", tc.failTool, output)
					}
					assertFileContent(artifact, "previous disk")
					return
				}
				if tc.wantError != "" {
					if err == nil || !strings.Contains(string(output), tc.wantError) {
						t.Fatalf("wrapper error %v, want %q\n%s", err, tc.wantError, output)
					}
					if strings.Contains(string(callLog), "qemu-img convert") || strings.Contains(string(callLog), "packer build") {
						t.Errorf("wrapper continued after the failure:\n%s", callLog)
					}
					if tc.option != "" && len(callLog) != 0 {
						t.Errorf("explicit installer switch reached host tools:\n%s", callLog)
					}
					assertFileContent(artifact, "previous disk")
					return
				}
				if err != nil {
					t.Fatalf("wrapper failed: %v\n%s", err, output)
				}
				if tc.managedBuild {
					assertFileContent(artifact, "previous disk")
					if err := finish(true); err != nil {
						t.Fatal(err)
					}
					if source := artifactInstallSource(artifact); source != InstallSourceCloudImage {
						t.Errorf("managed artifact source is %q, want %q", source, InstallSourceCloudImage)
					}
				}
				assertFileContent(artifact, "sealed disk\n")

				size := "64G"
				if tc.diskSize != "" {
					size = tc.diskSize + "G"
				}
				if strings.Contains(string(callLog), "qemu-img create") {
					t.Errorf("cloud image build created an empty disk:\n%s", callLog)
				}
				data, err := os.ReadFile(buildArgs)
				if err != nil {
					t.Fatal(err)
				}
				packerArgs := strings.Split(strings.TrimSpace(string(data)), "\n")
				if packerArgs[len(packerArgs)-1] != ubuntuCloudImageTemplatePath {
					t.Errorf("packer build template %q, want %q", packerArgs[len(packerArgs)-1], ubuntuCloudImageTemplatePath)
				}
				var cidata, workingDisk string
				for _, arg := range packerArgs {
					if value, ok := strings.CutPrefix(arg, "cidata_iso_path="); ok {
						cidata = value
					}
					if value, ok := strings.CutPrefix(arg, "artifact_output_path="); ok {
						workingDisk = value
					}
				}
				if workingDisk == "" || workingDisk == artifact || workingDisk == outputPath {
					t.Errorf("Packer did not use a private disk path: %q", workingDisk)
				}
				assertContainsAll(t, "tool calls", string(callLog),
					"qemu-img convert -O qcow2 "+image+" "+workingDisk+"\n",
					"qemu-img resize "+workingDisk+" "+size+"\n",
				)
				if tc.option == "perf_cloudimg_upgrade" {
					assertContainsAll(t, "Packer build environment", string(callLog), "cloudimg_upgrade="+tc.optionValue+"\n")
				}
				assertContainsAll(t, "packer build args", string(data),
					"iso_url="+image+"\n",
					"iso_checksum=sha256:"+sha+"\n",
					"ubuntu_type="+tc.ubuntuType+"\n",
					"cloud_disk_size_gib="+strings.TrimSuffix(size, "G")+"\n",
				)
				if cidata == "" || strings.HasPrefix(cidata, root) {
					t.Errorf("the CIDATA seed %q must be outside the cache and the project", cidata)
				}
				if _, err := os.Stat(cidata); !os.IsNotExist(err) {
					t.Errorf("the CIDATA seed %s outlives the build: %v", cidata, err)
				}
				if strings.Contains(string(callLog), "live-server") {
					t.Errorf("cloud image build touched the installer ISO:\n%s", callLog)
				}
			})
		}
	}
}

func TestUbuntuQemuInstallerWrappersRejectCloudImageUpgrade(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the Ubuntu wrappers need a Unix shell")
	}

	for _, script := range []string{ubuntuQemuScriptPath, ubuntuMacOSQemuScriptPath} {
		t.Run(filepath.Base(script), func(t *testing.T) {
			root := cloudImageWrapperFixture(t, script)
			for _, mode := range []string{"batch", "unattended", ""} {
				calls := filepath.Join(t.TempDir(), "calls")
				cmd := exec.Command("bash", script)
				cmd.Dir = root
				cmd.Env = packerConsoleEnv(t, map[string]string{
					"PATH":                          filepath.Join(root, "bin") + string(os.PathListSeparator) + os.Getenv("PATH"),
					"PKR_VAR_perf_cloudimg_upgrade": mode,
					"TEST_CALLS":                    calls,
				})
				if output, err := cmd.CombinedOutput(); err == nil ||
					!strings.Contains(string(output), "\nPKR_VAR_perf_cloudimg_upgrade requires --install-source cloudimg.\n") {
					t.Errorf("installer with mode %q: %v\n%s", mode, err, output)
				}
				if called, err := os.ReadFile(calls); !os.IsNotExist(err) {
					t.Errorf("installer with mode %q reached host tools: %v\n%s", mode, err, called)
				}
			}
		})
	}
}

// The wrapper renders the CIDATA seed into a separate directory; this extracts it to
// check that the three NoCloud files carry the template's renderings.
func TestUbuntuCloudImageSeedHasNoCloudFiles(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the seed helper needs a Unix shell")
	}
	packer := requirePacker(t)
	if _, err := exec.LookPath("xorriso"); err != nil {
		t.Skip("xorriso is needed to create and extract the CIDATA seed")
	}

	root := cloudImageWrapperFixture(t, ubuntuQemuScriptPath)
	dir := t.TempDir()
	seed := filepath.Join(dir, "cidata.iso")
	vars := cloudImageTemplateVars("linux", "amd64", "amd64", map[string]string{"perf_disable_dhcp6": "true"})
	args := []string{ubuntuQemuSeedDir + "/qemu-server/create-cidata.sh", ubuntuCloudImageTemplatePath, "cloudimg"}
	keys := make([]string, 0, len(vars))
	for key := range vars {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		args = append(args, "-var", key+"="+vars[key])
	}
	cmd := exec.Command("bash", args...)
	cmd.Dir = root
	cmd.Env = packerConsoleEnv(t, map[string]string{
		"PATH":          filepath.Join(root, "bin") + string(os.PathListSeparator) + os.Getenv("PATH"),
		"CIDATA_OUTPUT": seed,
		"TEST_PACKER":   packer,
		"TEST_CALLS":    filepath.Join(dir, "calls"),
	})
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("seed helper failed: %v\n%s", err, output)
	}
	extract := filepath.Join(dir, "seed")
	if output, err := exec.Command("xorriso", "-osirrox", "on", "-indev", seed, "-extract", "/", extract).CombinedOutput(); err != nil {
		t.Fatalf("extract seed: %v\n%s", err, output)
	}
	if output, err := exec.Command("xorriso", "-indev", seed, "-pvd_info").CombinedOutput(); err != nil || !regexp.MustCompile(`Volume Id\s*:\s*cidata\b`).Match(output) {
		t.Errorf("seed volume is not cidata: %v\n%s", err, output)
	}
	read := func(name string) string {
		data, err := os.ReadFile(filepath.Join(extract, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	assertContainsAll(t, "user-data", read("user-data"), "#cloud-config\n", "ssh_pwauth: true")
	assertContainsAll(t, "meta-data", read("meta-data"), "instance-id: sailwright-cloudimg-", "local-hostname: ubuntu-server")
	assertContainsAll(t, "network-config", read("network-config"), "version: 2\n", "dhcp6: false")
}

func TestUbuntuQemuSeedRequiresNoCloudInputs(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the seed helper needs a Unix shell")
	}
	for _, tc := range []struct{ source, missing string }{
		{"server", "meta-data"}, {"cloudimg", "meta-data"}, {"cloudimg", "network-config"}, {"server", ""},
	} {
		t.Run(tc.source+"/"+tc.missing, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			helper := ubuntuQemuSeedDir + "/qemu-server/create-cidata.sh"
			writeQemuTestFile(t, root, helper, readRepoFile(t, helper), 0o600)
			seedDir := ubuntuQemuSeedDir + "/qemu-" + tc.source
			writeQemuTestFile(t, root, seedDir+"/cidata.iso", "previous seed", 0o600)
			writeQemuTestFile(t, root, "override.iso", "unrelated seed", 0o600)
			for _, name := range []string{"meta-data", "network-config"} {
				if name != tc.missing && (name == "meta-data" || tc.source == "cloudimg") {
					writeQemuTestFile(t, root, seedDir+"/"+name, name+"\n", 0o600)
				}
			}
			writeQemuTestFile(t, root, "bin/packer", "#!/bin/sh\ncat >/dev/null\nprintf 'dXNlci1kYXRhCg=='\n", 0o700)
			writeQemuTestFile(t, root, "bin/xorriso", "#!/bin/sh\ncat \"$7\" \"$8\" > \"$6\"\n", 0o700)
			cmd := exec.Command("bash", helper, ubuntuQemuTemplatePath, tc.source)
			cmd.Dir = root
			cmd.Env = append(os.Environ(), "PATH="+filepath.Join(root, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"),
				"CIDATA_OUTPUT="+filepath.Join(root, "override.iso"))
			output, err := cmd.CombinedOutput()
			wantSeed := "user-data\nmeta-data\n"
			if tc.missing != "" {
				if err == nil || !strings.Contains(string(output), "Missing required NoCloud seed file: "+seedDir+"/"+tc.missing) {
					t.Fatalf("missing %s: err=%v\n%s", tc.missing, err, output)
				}
				wantSeed = "previous seed"
			} else if err != nil {
				t.Fatalf("installer seed helper: %v\n%s", err, output)
			}
			for path, want := range map[string]string{seedDir + "/cidata.iso": wantSeed, "override.iso": "unrelated seed"} {
				if data, err := os.ReadFile(filepath.Join(root, path)); err != nil || string(data) != want {
					t.Errorf("%s = %q, %v, want %q", path, data, err, want)
				}
			}
		})
	}
}

func TestUbuntuCloudImageSSHHostKeyUnitGraph(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("the offline systemd verifier needs Linux")
	}
	verifier, err := exec.LookPath("systemd-analyze")
	if err != nil {
		t.Skip("systemd-analyze is needed to verify the generated units")
	}
	root := t.TempDir()
	// Model Noble's ssh.socket (Accept=no) and its boot-target ordering.
	for name, content := range map[string]string{
		"ssh.service":       "[Unit]\nAfter=network.target nss-user-lookup.target auditd.service\n[Service]\nExecStartPre=/usr/sbin/sshd -t\nExecStart=/usr/sbin/sshd -D\n",
		"ssh.socket":        "[Unit]\nBefore=sockets.target\n[Socket]\nListenStream=22\nAccept=no\n",
		"sockets.target":    "[Unit]\nWants=ssh.socket\n",
		"basic.target":      "[Unit]\nRequires=sysinit.target\nWants=sockets.target\nAfter=sysinit.target sockets.target\n",
		"multi-user.target": "[Unit]\nRequires=basic.target\nAfter=basic.target\n",
		"sysinit.target":    "[Unit]\n",
		"shutdown.target":   "[Unit]\n",
	} {
		writeQemuTestFile(t, root, "usr/lib/systemd/system/"+name, content, 0o600)
	}
	for _, binary := range []string{"usr/bin/ssh-keygen", "usr/sbin/sshd"} {
		writeQemuTestFile(t, root, binary, "#!/bin/sh\nexit 0\n", 0o700)
	}

	// Verify the unit and drop-in emitted by finalization without touching host units.
	unitPattern := regexp.MustCompile(`(?ms)^sudo -A tee (/etc/systemd/system/[^ ]+) >/dev/null <<'UNIT'\n(.*?)^UNIT$`)
	finalize := readRepoFile(t, ubuntuCloudImageSeedDir+"/finalize.sh")
	units := unitPattern.FindAllStringSubmatch(finalize, -1)
	if len(units) != 2 {
		t.Fatalf("finalization emitted %d systemd files, want the key service and SSH drop-in", len(units))
	}
	for _, unit := range units {
		writeQemuTestFile(t, root, strings.TrimPrefix(unit[1], "/"), unit[2], 0o600)
	}
	verify := func() ([]byte, error) {
		cmd := exec.Command(verifier, "--root="+root, "--man=no", "verify", "multi-user.target", "ssh.service")
		cmd.Env = append(os.Environ(), "LC_ALL=C", "SYSTEMD_LOG_LEVEL=info")
		return cmd.CombinedOutput()
	}
	cycleOrDroppedJob := regexp.MustCompile(`(?i)ordering cycle|deleted.*job|job.*deleted`)
	if output, err := verify(); err != nil || cycleOrDroppedJob.Match(output) {
		t.Fatalf("invalid socket-activated unit graph: %v\n%s", err, output)
	}
	writeQemuTestFile(t, root, "etc/systemd/system/sailwright-ssh-host-keys.service.d/cycle.conf", "[Unit]\nBefore=ssh.socket\n", 0o600)
	if output, err := verify(); !cycleOrDroppedJob.Match(output) {
		t.Fatalf("verifier did not detect the deliberately cyclic ordering: %v\n%s", err, output)
	}
}

// isDeadlineKillStatus reports whether status is one of the encodings the
// timeout shim records when the diagnostic resolver is killed at its ten
// second deadline. The shim delegates to a host GNU timeout on Linux, which
// exits with 124 when a command reaches its deadline, or with 137 (128+9)
// when the command was sent the KILL signal; a coreutils build that kills
// the whole process group is itself terminated by SIGKILL. The shim's Python
// fallback kills the resolver's process group with SIGKILL as well, and
// Python represents a child terminated by signal N as -N, so either SIGKILL
// death is recorded as -9, that is -int(syscall.SIGKILL). Any other status
// means the resolver was not killed at the deadline; 0 would mean it ran to
// completion.
func isDeadlineKillStatus(status int) bool {
	return status == 124 || status == 137 || status == -int(syscall.SIGKILL)
}

func TestUbuntuQemuValidityCheckCloudImageChecks(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the guest validation script needs a Unix shell")
	}
	const diskBytes = "21474836480" // 20 GiB
	const nmNetplan = "network:\n  version: 2\n  renderer: NetworkManager\n  ethernets:\n    default:\n      match:\n        name: \"e*\"\n      dhcp4: true\n"
	desktopFiles := map[string]string{
		"etc/netplan/90-sailwright-network.yaml": nmNetplan,
		"lib/systemd/system/gdm3.service":        "",
	}
	for _, tc := range []struct {
		name    string
		desktop bool
		config  map[string]string
		files   map[string]string
		failed  []string
	}{
		{name: "sealed image with upstream boot partitions"},
		{name: "desktop handed over to NetworkManager", desktop: true, files: desktopFiles},
		{name: "desktop with IPv4 and wrapped IPv6 DNS", desktop: true, files: desktopFiles,
			config: map[string]string{"TEST_DNS": "10.0.2.2\n        " + netip.IPv6Loopback().String()}},
		// finalize.sh hands the live link over; the persisted files alone do
		// not prove that the dns check resolved through NetworkManager.
		{name: "desktop build link still on networkd", desktop: true, files: desktopFiles,
			config: map[string]string{"TEST_NETWORKD_SETUP": "configured"}, failed: []string{"nm_connection"}},
		{name: "desktop networkd query fails with plausible data", desktop: true, files: desktopFiles,
			config: map[string]string{"TEST_NETWORKD_RC": "1"}, failed: []string{"nm_connection"}},
		{name: "desktop networkd query has no setup status", desktop: true, files: desktopFiles,
			config: map[string]string{"TEST_NETWORKD_SETUP": ""}, failed: []string{"nm_connection"}},
		{name: "desktop networkd query reports the wrong link", desktop: true, files: desktopFiles,
			config: map[string]string{"TEST_NETWORKD_LINK": "ens4"}, failed: []string{"nm_connection"}},
		{name: "desktop resolved query fails with plausible data", desktop: true, files: desktopFiles,
			config: map[string]string{"TEST_DNS_RC": "1"}, failed: []string{"nm_connection"}},
		{name: "desktop resolved query has no current DNS", desktop: true, files: desktopFiles,
			config: map[string]string{"TEST_DNS": ""}, failed: []string{"nm_connection"}},
		{name: "desktop diagnostic resolver ignores TERM", desktop: true, files: desktopFiles,
			config: map[string]string{"TEST_DNS": "", "TEST_SLOW_DIAG_DNS": "true"}, failed: []string{"nm_connection"}},
		{name: "desktop resolved query has malformed DNS", desktop: true, files: desktopFiles,
			config: map[string]string{"TEST_DNS": "not-a-dns-address"}, failed: []string{"nm_connection"}},
		{name: "desktop resolved query has valid and malformed DNS", desktop: true, files: desktopFiles,
			config: map[string]string{"TEST_DNS": "10.0.2.2\n        not-a-dns-address"}, failed: []string{"nm_connection"}},
		{name: "desktop build link on another NetworkManager profile", desktop: true, files: desktopFiles,
			config: map[string]string{"TEST_NM_LIVE": "Wired connection 1"}, failed: []string{"nm_connection"}},
		{name: "desktop build link on another netplan profile", desktop: true, files: desktopFiles,
			config: map[string]string{"TEST_NM_LIVE": "netplan-unrelated"}, failed: []string{"nm_connection"}},
		{name: "desktop left on systemd-networkd", desktop: true, files: map[string]string{
			"etc/netplan/50-cloud-init.yaml": "network: {}\n",
		}, config: map[string]string{
			"TEST_DEFAULT_TARGET": "multi-user.target", "TEST_NM_STATE": "disabled",
			"TEST_NETWORKD_STATE": "enabled", "TEST_WAIT_ONLINE_STATE": "enabled",
			"TEST_NM_LIVE": "", "TEST_NETWORKD_SETUP": "configured",
		}, failed: []string{"display_manager", "default_target", "network_manager", "nm_connection", "networkd_disabled", "cloud_init_netplan"}},
		{name: "desktop with both network backends", desktop: true, files: map[string]string{
			"etc/netplan/90-sailwright-network.yaml": nmNetplan,
			"etc/netplan/60-extra.yaml":              "network: {}\n",
			"lib/systemd/system/gdm3.service":        "",
		}, failed: []string{"nm_connection"}},
		{name: "desktop with networkd socket enabled", desktop: true, files: desktopFiles,
			config: map[string]string{"TEST_NETWORKD_SOCKET": "enabled"}, failed: []string{"networkd_disabled"}},
		{name: "desktop with a generated networkd wait-online dependency", desktop: true, files: desktopFiles,
			config: map[string]string{"TEST_ONLINE_WANTS": "NetworkManager-wait-online.service systemd-networkd-wait-online.service"},
			failed: []string{"networkd_disabled"}},
		{name: "desktop without a NetworkManager wait-online dependency", desktop: true, files: desktopFiles,
			config: map[string]string{"TEST_ONLINE_WANTS": ""}, failed: []string{"networkd_disabled"}},
		{name: "desktop with NetworkManager wait-online masked", desktop: true, files: desktopFiles,
			config: map[string]string{"TEST_NM_WAIT_STATE": "masked"}, failed: []string{"networkd_disabled"}},
		{name: "desktop e* match belongs to another rendered profile", desktop: true, files: desktopFiles,
			config: map[string]string{"TEST_NM_MATCH": "lo"}, failed: []string{"nm_connection"}},
		{name: "desktop netplan render fails", desktop: true, files: desktopFiles,
			config: map[string]string{"TEST_NETPLAN_FAIL": "true"}, failed: []string{"nm_connection"}},
		{name: "degraded cloud-init", files: map[string]string{"tmp/sailwright-cloud-init-status": "2\n"}, failed: []string{"cloud_init"}},
		{name: "cloud-init still enabled and keys left", files: map[string]string{
			"etc/cloud/cloud-init.disabled": "", "etc/ssh/ssh_host_ed25519_key": "key",
		}, failed: []string{"cloud_init_disabled", "ssh_host_keys"}},
		{name: "root file system not grown", config: map[string]string{"TEST_FS_BYTES": "3000000000"}, failed: []string{"rootfs"}},
		{name: "root partition not grown", config: map[string]string{"TEST_PARTITION_BYTES": "20000000000", "TEST_FS_BYTES": "19500000000"}, failed: []string{"rootfs"}},
		{name: "disk not resized", config: map[string]string{"TEST_DISK_BYTES": "3758096384"}, failed: []string{"rootfs"}},
		{name: "host key unit masked and password auth off", config: map[string]string{
			"TEST_HOST_KEY_LOAD": "masked", "TEST_PASSWORD_AUTH": "no",
		}, failed: []string{"ssh_host_key_unit", "ssh_password_auth"}},
		{name: "host key unit only wanted", config: map[string]string{"TEST_HOST_KEY_REQUIRES": ""}, failed: []string{"ssh_host_key_unit"}},
		{name: "host key unit not ordered", config: map[string]string{"TEST_HOST_KEY_AFTER": ""}, failed: []string{"ssh_host_key_unit"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			validator := readRepoFile(t, ubuntuQemuSeedDir+"/qemu-server/validate.sh")
			for _, path := range []string{"/etc/", "/tmp/sailwright-", "/usr/lib/netplan"} {
				validator = strings.ReplaceAll(validator, path, dir+path)
			}
			writeQemuTestFile(t, dir, "tmp/sailwright-check-root-size.sh", readRepoFile(t, ubuntuCloudImageSeedDir+"/check-root-size.sh"), 0o600)
			writeQemuTestFile(t, dir, "tmp/sailwright-parse-link-dns.py", readRepoFile(t, ubuntuCloudImageSeedDir+"/parse-link-dns.py"), 0o600)
			// Only the cloud image checks matter here: stop the generic checks early.
			start := strings.Index(validator, "# Cloud image builds")
			if start < 0 {
				t.Fatal("validate.sh has no cloud image section")
			}
			validator = validator[:strings.Index(validator, "# Ubuntu's linux-virtual")] + validator[start:]
			writeQemuTestFile(t, dir, "validate.sh", validator, 0o600)
			files := map[string]string{
				"tmp/sailwright-cloud-init-status": "0\n",
				"etc/cloud/cloud-init.disabled":    "",
			}
			for name, content := range tc.files {
				if _, ok := files[name]; ok && content == "" {
					delete(files, name)
					continue
				}
				files[name] = content
			}
			for name, content := range files {
				writeQemuTestFile(t, dir, name, content, 0o600)
			}
			if _, ok := files["lib/systemd/system/gdm3.service"]; ok {
				link := filepath.Join(dir, "etc/systemd/system/display-manager.service")
				if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(dir, "lib/systemd/system/gdm3.service"), link); err != nil {
					t.Fatal(err)
				}
			}
			const shim = `#!/bin/sh
case "${0##*/}" in
    sudo) shift; exec "$@" ;;
    findmnt) echo /dev/vda1 ;;
    lsblk)
        case "$*" in
            "-dno PKNAME /dev/vda1") echo vda ;;
            "-dno START /dev/vda1") echo 2306048 ;;
            "-bdno SIZE /dev/vda") echo "$TEST_DISK_BYTES" ;;
            "-bdno SIZE /dev/vda1") echo "$TEST_PARTITION_BYTES" ;;
            *) exit 99 ;;
        esac ;;
    df) printf '        1B-blocks\n%s\n' "$TEST_FS_BYTES" ;;
    systemctl)
        case "$*" in
            "show -p LoadState --value sailwright-ssh-host-keys.service") echo "$TEST_HOST_KEY_LOAD" ;;
            "show -p Requires --value ssh.service") echo "$TEST_HOST_KEY_REQUIRES" ;;
            "show -p After --value ssh.service") echo "$TEST_HOST_KEY_AFTER" ;;
            get-default) echo "$TEST_DEFAULT_TARGET" ;;
            "is-enabled NetworkManager.service") echo "$TEST_NM_STATE" ;;
            "is-enabled NetworkManager-wait-online.service") echo "$TEST_NM_WAIT_STATE" ;;
            "is-enabled systemd-networkd.service") echo "$TEST_NETWORKD_STATE" ;;
            "is-enabled systemd-networkd.socket") echo "$TEST_NETWORKD_SOCKET" ;;
            "is-enabled systemd-networkd-wait-online.service") echo "$TEST_WAIT_ONLINE_STATE" ;;
            "show -p Wants --value network-online.target") echo "$TEST_ONLINE_WANTS" ;;
            *) exit 99 ;;
        esac ;;
    ssh-keygen) : > "$7"; : > "$7.pub" ;;
    sshd) [ "$1" = -T ] || exit 99; echo "passwordauthentication $TEST_PASSWORD_AUTH" ;;
    netplan)
        # Model netplan's backends: an NM profile per NetworkManager file, a
        # networkd file otherwise. Only an offline render may run.
        echo "netplan $*" >> "$TEST_NETPLAN_LOG"
        [ "$1 $2" = "generate --root-dir" ] || exit 99
        [ -z "$TEST_NETPLAN_FAIL" ] || exit 1
        for file in "$3"/etc/netplan/*.yaml; do
            name=$(basename "$file" .yaml)
            if grep -q 'renderer: NetworkManager' "$file"; then
                mkdir -p "$3/run/NetworkManager/system-connections"
                profiles=$3/run/NetworkManager/system-connections
                printf '[connection]\nid=netplan-default\n[match]\ninterface-name=%s;\n' "${TEST_NM_MATCH:-e*}" > "$profiles/netplan-default.nmconnection"
                if [ -n "$TEST_NM_MATCH" ]; then
                    printf '[connection]\nid=netplan-unrelated\n[match]\ninterface-name=e*;\n' > "$profiles/netplan-unrelated.nmconnection"
                fi
            else
                mkdir -p "$3/run/systemd/network"
                printf '[Match]\nName=e*\n' > "$3/run/systemd/network/10-netplan-$name.network"
            fi
        done ;;
    ip) [ "$*" != "-4 route show default" ] || echo 'default via 10.0.2.2 dev ens3 proto dhcp metric 100' ;;
    nmcli) [ "$*" != "-g GENERAL.CONNECTION device show ens3" ] || echo "$TEST_NM_LIVE" ;;
    networkctl)
        [ "$1" != list ] || echo "2 ${TEST_NETWORKD_LINK:-ens3} ether routable $TEST_NETWORKD_SETUP"
        exit "${TEST_NETWORKD_RC:-0}" ;;
    resolvectl)
        if [ "$*" = "dns" ] && [ -n "$TEST_SLOW_DIAG_DNS" ]; then
            trap '' TERM
            echo 'diagnostic resolver started'
            # Keep the blocking sleep off the inherited diagnostic pipes. A
            # host timeout that kills only this shell (older coreutils) would
            # leave the child holding the pipeline, and the test output pipe
            # with it, for the sleep's full 30s instead of closing when the
            # resolver dies at its 10s deadline.
            sleep 30 >/dev/null 2>&1
            echo 'diagnostic resolver finished'
        fi
        [ "$*" = "dns ens3" ] || exit 0
        printf 'Link 2 (ens3): %s\n' "$TEST_DNS"
        exit "${TEST_DNS_RC:-0}" ;;
    *) exit 99 ;;
esac
`
			for _, command := range []string{"sudo", "findmnt", "lsblk", "df", "systemctl", "ssh-keygen", "sshd", "netplan", "ip", "nmcli", "networkctl", "resolvectl"} {
				writeQemuTestFile(t, dir, "bin/"+command, shim, 0o700)
			}
			env := map[string]string{
				"PATH":                   filepath.Join(dir, "bin") + string(os.PathListSeparator) + os.Getenv("PATH"),
				"SW_INSTALL_SOURCE":      "cloudimg",
				"SW_DISK_SIZE_BYTES":     diskBytes,
				"SW_VALIDATE_STRICT":     "true",
				"TEST_DISK_BYTES":        diskBytes,
				"TEST_PARTITION_BYTES":   "20293070848",
				"TEST_FS_BYTES":          "19800000000",
				"TEST_HOST_KEY_LOAD":     "loaded",
				"TEST_HOST_KEY_REQUIRES": "sysinit.target sailwright-ssh-host-keys.service",
				"TEST_HOST_KEY_AFTER":    "network.target sailwright-ssh-host-keys.service ssh.socket",
				"TEST_PASSWORD_AUTH":     "yes",
				"TEST_DEFAULT_TARGET":    "graphical.target",
				"TEST_NM_STATE":          "enabled",
				"TEST_NM_WAIT_STATE":     "enabled",
				"TEST_NETWORKD_STATE":    "disabled",
				"TEST_NETWORKD_SOCKET":   "disabled",
				"TEST_WAIT_ONLINE_STATE": "disabled",
				"TEST_ONLINE_WANTS":      "NetworkManager-wait-online.service",
				"TEST_NETPLAN_LOG":       filepath.Join(dir, "netplan.log"),
				"TEST_NM_LIVE":           "netplan-default",
				"TEST_NETWORKD_SETUP":    "unmanaged",
				"TEST_DNS":               "10.0.2.2",
			}
			if tc.desktop {
				env["SW_UBUNTU_TYPE"] = "desktop"
			}
			for key, value := range tc.config {
				env[key] = value
			}
			slowDiagnostic := tc.config["TEST_SLOW_DIAG_DNS"] != ""
			watchdog := 15 * time.Second
			timingPath := filepath.Join(dir, "diagnostic-timing.json")
			if slowDiagnostic {
				// Measure only the diagnostic invocation. The watchdog also
				// covers the rest of the validator, including the offline
				// render and diagnostics before and after the resolver.
				watchdog = time.Minute
				env["TEST_DIAGNOSTIC_TIMING"] = timingPath
				if runtime.GOOS == "linux" {
					timeout, err := exec.LookPath("timeout")
					if err != nil {
						t.Fatal(err)
					}
					env["TEST_REAL_TIMEOUT"] = timeout
				}
			}
			if slowDiagnostic || runtime.GOOS != "linux" {
				writeQemuTestFile(t, dir, "bin/timeout", cloudImageTimeoutShim, 0o700)
			}
			ctx, cancel := context.WithTimeout(t.Context(), watchdog)
			defer cancel()
			cmd := exec.CommandContext(ctx, "sh", filepath.Join(dir, "validate.sh"))
			cmd.WaitDelay = time.Second
			for key, value := range env {
				cmd.Env = append(cmd.Env, key+"="+value)
			}
			output, err := cmd.CombinedOutput()
			if (err != nil) != (len(tc.failed) > 0) {
				t.Errorf("strict validity check error %v with failures %v\n%s", err, tc.failed, output)
			}
			if slowDiagnostic {
				if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 {
					t.Errorf("strict validator should exit 1 after the timed-out diagnostic, got %v\n%s", err, output)
				}
				if !strings.Contains(string(output), "SW_NETWORK_DIAG diagnostic resolver started") ||
					strings.Contains(string(output), "diagnostic resolver finished") {
					t.Errorf("diagnostic resolver should start and be killed before finishing\n%s", output)
				}
				var timing struct {
					Args    []string
					Status  int
					Seconds float64
				}
				data, err := os.ReadFile(timingPath)
				if err != nil {
					t.Errorf("read diagnostic resolver timing: %v", err)
				} else if err := json.Unmarshal(data, &timing); err != nil {
					t.Errorf("decode diagnostic resolver timing: %v", err)
				} else if !slices.Equal(timing.Args, []string{"--signal=KILL", "10", "resolvectl", "dns"}) ||
					!isDeadlineKillStatus(timing.Status) || timing.Seconds < 9 || timing.Seconds >= 20 {
					t.Errorf("diagnostic resolver was not killed near its ten-second deadline: %+v", timing)
				}
			}
			format := regexp.MustCompile(`^SW_BENCH_CHECK ([a-z0-9_]+) (pass|fail) (.+)$`)
			var got, failed []string
			diagnostics := 0
			for _, line := range strings.Split(strings.TrimSpace(string(output)), "\n") {
				if strings.HasPrefix(line, "SW_NETWORK_DIAG ") {
					diagnostics++
					continue
				}
				match := format.FindStringSubmatch(line)
				if match == nil {
					t.Errorf("unexpected validity check output %q", line)
					continue
				}
				got = append(got, match[1])
				if match[2] == "fail" {
					failed = append(failed, match[1])
				}
			}
			// A failed desktop network check dumps the network state, bounded.
			networkFailed := slices.ContainsFunc(tc.failed, func(check string) bool {
				return slices.Contains([]string{"network_manager", "nm_connection", "networkd_disabled"}, check)
			})
			if (diagnostics > 0) != networkFailed || diagnostics > 80 {
				t.Errorf("%d network diagnostic lines with failed checks %v\n%s", diagnostics, tc.failed, output)
			}
			// Validation renders netplan offline only, never into the live /run.
			if calls, err := os.ReadFile(filepath.Join(dir, "netplan.log")); err == nil {
				for _, call := range strings.Split(strings.TrimSpace(string(calls)), "\n") {
					if !strings.HasPrefix(call, "netplan generate --root-dir ") {
						t.Errorf("validate.sh ran %q", call)
					}
				}
			} else if tc.desktop {
				t.Errorf("desktop validation did not render netplan: %v", err)
			}
			want := []string{"cloud_init", "cloud_init_disabled", "rootfs", "ssh_host_key_unit", "ssh_host_keys", "ssh_password_auth"}
			if tc.desktop {
				want = append(want, "display_manager", "default_target", "network_manager", "nm_connection", "networkd_disabled", "cloud_init_netplan")
			}
			if !slices.Equal(got, want) || !slices.Equal(failed, tc.failed) {
				t.Errorf("checks %v failed %v, want checks %v failed %v\n%s", got, failed, want, tc.failed, output)
			}
		})
	}
}
