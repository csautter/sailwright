package build

import (
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

const ubuntuQemuTestAptProxy = "http://10.0.2.2:3142"

func TestUbuntuQemuProvisioningSwitches(t *testing.T) {
	t.Parallel()

	const expression = `{
		cloudinit = local.cloudinit_commands,
		apt_base = local.apt_base_commands,
		apt_desktop = local.apt_desktop_commands,
		finalize = local.finalize_commands,
	}`
	// Packer console accepts one expression on a single line.
	expressionLine := strings.Join(strings.Fields(expression), " ")
	for _, variant := range []string{"server", "desktop"} {
		t.Run(variant, func(t *testing.T) {
			t.Parallel()

			caseName := "linux-arm64-tcg-" + variant
			baseline := evalUbuntuQemuJSON(t, caseName, nil, nil, expressionLine)
			for phase, raw := range baseline {
				commands := raw.([]any)
				if len(commands) < 2 || commands[0] != "echo 'SW_BENCH_PHASE "+phase+" start'" ||
					commands[len(commands)-1] != "echo 'SW_BENCH_PHASE "+phase+" end'" {
					t.Errorf("missing enclosing phase markers for %s: %v", phase, commands)
				}
			}
			for _, tc := range []struct {
				flag    string
				setup   []string
				cleanup []string
			}{
				{"perf_mask_apt_timers", []string{"systemctl mask --runtime apt-daily.timer apt-daily-upgrade.timer apt-daily.service apt-daily-upgrade.service unattended-upgrades.service", "systemctl stop apt-daily.timer apt-daily-upgrade.timer"},
					[]string{"systemctl unmask --runtime apt-daily.timer apt-daily-upgrade.timer apt-daily.service apt-daily-upgrade.service unattended-upgrades.service"}},
				{"perf_unsafe_dpkg_io", []string{"'force-unsafe-io' | sudo -A tee /etc/dpkg/dpkg.cfg.d/99-sailwright-build-io", "man-db/auto-update boolean false", "rm -f /var/lib/man-db/auto-update"},
					[]string{"rm -f /etc/dpkg/dpkg.cfg.d/99-sailwright-build-io", "SET man-db/auto-update true", "touch /var/lib/man-db/auto-update"}},
				{"perf_initramfs_lz4", []string{"'COMPRESS=lz4' | sudo -A tee /etc/initramfs-tools/conf.d/zz-sailwright-build-compress"},
					[]string{"rm -f /etc/initramfs-tools/conf.d/zz-sailwright-build-compress"}},
			} {
				t.Run(tc.flag, func(t *testing.T) {
					got := evalUbuntuQemuJSON(t, caseName, map[string]string{tc.flag: "true"}, nil, expressionLine)
					assertContainsAll(t, "setup commands", fmt.Sprint(got["cloudinit"]), tc.setup...)
					assertContainsAll(t, "cleanup commands", fmt.Sprint(got["finalize"]), append(tc.cleanup, "fstrim -av")...)
					for _, command := range append(slices.Concat(tc.setup, tc.cleanup), "fstrim -av") {
						if strings.Contains(fmt.Sprint(baseline), command) {
							t.Errorf("baseline unexpectedly includes %q", command)
						}
					}
					if tc.flag == "perf_initramfs_lz4" {
						assertContainsAll(t, "base packages", fmt.Sprint(got["apt_base"]), " lz4")
					}
				})
			}
			t.Run("perf_keep_installer_kernel", func(t *testing.T) {
				assertContainsAll(t, "baseline base packages", fmt.Sprint(baseline["apt_base"]), "linux-virtual", "linux-tools-virtual")
				got := evalUbuntuQemuJSON(t, caseName, map[string]string{"perf_keep_installer_kernel": "true"}, nil, expressionLine)
				base := fmt.Sprint(got["apt_base"])
				assertContainsAll(t, "base packages", base, "linux-cloud-tools-common")
				if strings.Contains(base, "linux-virtual") || strings.Contains(base, "linux-tools-virtual") {
					t.Errorf("installer kernel switch left a virtual kernel package in %s", base)
				}
			})
			t.Run("perf_batch_apt", func(t *testing.T) {
				got := evalUbuntuQemuJSON(t, caseName, map[string]string{"perf_batch_apt": "true"}, nil, expressionLine)
				base, desktop := fmt.Sprint(got["apt_base"]), fmt.Sprint(got["apt_desktop"])
				assertContainsAll(t, "apt update", base, "apt-get -o Acquire::Languages=none update -q")
				const install = "apt-get -o Acquire::Languages=none install -y --no-install-recommends"
				if strings.Count(base+desktop, " install -y") != 1 {
					t.Errorf("expected a single apt install, got %s %s", base, desktop)
				}
				if variant == "desktop" {
					assertContainsAll(t, "combined desktop install", desktop, install, "openssh-server", "ubuntu-desktop-minimal")
				} else {
					assertContainsAll(t, "server install", base, install, "openssh-server", "linux-tools-generic")
				}
			})
			t.Run("perf_apt_proxy", func(t *testing.T) {
				for _, batch := range []string{"false", "true"} {
					off := evalUbuntuQemuJSON(t, caseName, map[string]string{"perf_batch_apt": batch}, nil, expressionLine)
					on := evalUbuntuQemuJSON(t, caseName, map[string]string{"perf_batch_apt": batch}, map[string]string{
						"PKR_VAR_perf_apt_proxy": ubuntuQemuTestAptProxy,
					}, expressionLine)
					prefix := "sudo -A apt-get"
					if batch == "true" {
						prefix += " -o Acquire::Languages=none"
					}
					for _, phase := range []string{"apt_base", "apt_desktop"} {
						want := strings.ReplaceAll(fmt.Sprint(off[phase]), prefix,
							prefix+" -o 'Acquire::http::Proxy="+ubuntuQemuTestAptProxy+"'")
						if got := fmt.Sprint(on[phase]); got != want {
							t.Errorf("%s with batching %s:\n got %s\nwant %s", phase, batch, got, want)
						}
					}
					const removeProxy = "sudo -A rm -f /etc/apt/apt.conf.d/90curtin-aptproxy"
					if !slices.Contains(on["finalize"].([]any), any(removeProxy)) ||
						slices.Contains(off["finalize"].([]any), any(removeProxy)) {
						t.Errorf("expected removal of the Curtin drop-in only in proxy-mode finalization, got %v", on["finalize"])
					}
				}
			})
		})
	}
}

func TestUbuntuQemuBindsProvisionersInPhaseOrder(t *testing.T) {
	t.Parallel()

	template := readRepoFile(t, ubuntuQemuTemplatePath)
	file, diags := hclsyntax.ParseConfig([]byte(template), ubuntuQemuTemplatePath, hcl.InitialPos)
	if diags.HasErrors() {
		t.Fatal(diags)
	}
	var provisioners []*hclsyntax.Block
	for _, build := range file.Body.(*hclsyntax.Body).Blocks {
		if build.Type == "build" {
			for _, block := range build.Body.Blocks {
				if block.Type == "provisioner" {
					provisioners = append(provisioners, block)
				}
			}
		}
	}
	phases := []string{"cloudinit_commands", "apt_base_commands", "apt_desktop_commands", "finalize_commands"}
	if len(provisioners) != len(phases)+1 {
		t.Fatalf("expected four phase provisioners and one validity provisioner, got %d", len(provisioners))
	}
	for i, local := range phases {
		attr := provisioners[i].Body.Attributes["inline"]
		if attr == nil || !isHCLTraversal(attr.Expr, "local", local) {
			t.Errorf("provisioner %d does not run local.%s", i, local)
		}
	}
	last := provisioners[len(phases)].Body.Attributes
	expression := func(name string) string {
		attr := last[name]
		if attr == nil {
			t.Fatalf("final provisioner has no %s", name)
		}
		source := attr.Expr.Range()
		return template[source.Start.Byte:source.End.Byte]
	}
	if !strings.HasSuffix(expression("script"), "/cloud-init/qemu-server/validate.sh\"") {
		t.Fatal("final provisioner does not run guest validation")
	}
	config := fmt.Sprintf("{except = %s, env = %s}", expression("except"), expression("environment_vars"))
	config = strings.Join(strings.Fields(config), " ")
	for _, enabled := range []string{"false", "true"} {
		env := map[string]string{"PKR_VAR_perf_validate": enabled, "PKR_VAR_perf_validate_strict": enabled}
		result := evalUbuntuQemuJSON(t, "linux-amd64-tcg-desktop", nil, env, config)
		exclude := result["except"].([]any)
		if enabled == "true" && len(exclude) != 0 ||
			enabled == "false" && (len(exclude) != 1 || exclude[0] != "qemu.ubuntu") {
			t.Errorf("perf_validate=%s has unexpected source exclusion %v", enabled, exclude)
		}
		if !slices.Contains(result["env"].([]any), any("SW_VALIDATE_STRICT="+enabled)) {
			t.Errorf("perf_validate_strict=%s did not reach guest validation", enabled)
		}
	}
}

func TestUbuntuQemuAptProxyCleanup(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("proxy cleanup uses GNU sed in the Ubuntu guest")
	}

	got := evalUbuntuQemuJSON(t, "linux-amd64-tcg-server", map[string]string{
		"perf_apt_proxy": ubuntuQemuTestAptProxy,
	}, nil, `{finalize = local.finalize_commands}`)
	dir := t.TempDir()
	const proxyFile = "etc/apt/apt.conf.d/90curtin-aptproxy"
	writeQemuTestFile(t, dir, proxyFile, `Acquire::http::Proxy "`+ubuntuQemuTestAptProxy+`";`+"\n", 0o600)
	writeQemuTestFile(t, dir, "etc/environment",
		"LANG=C\n# example\nhttp_proxy="+ubuntuQemuTestAptProxy+"\n export HTTPS_PROXY="+ubuntuQemuTestAptProxy+"\n", 0o600)
	writeQemuTestFile(t, dir, "bin/sudo", "#!/bin/sh\nshift\nexec \"$@\"\n", 0o700)

	var script strings.Builder
	for _, command := range got["finalize"].([]any) {
		script.WriteString(strings.ReplaceAll(command.(string), "/etc/", "etc/") + "\n")
	}
	cmd := exec.Command("sh", "-e")
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(script.String())
	cmd.Env = append(os.Environ(), "PATH="+filepath.Join(dir, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("finalize failed: %v\n%s", err, output)
	}
	if _, err := os.Stat(filepath.Join(dir, proxyFile)); !os.IsNotExist(err) {
		t.Errorf("Curtin proxy drop-in should be absent, stat returned %v", err)
	}
	environment, err := os.ReadFile(filepath.Join(dir, "etc/environment"))
	if err != nil {
		t.Fatal(err)
	}
	if string(environment) != "LANG=C\n# example\n" {
		t.Errorf("unexpected environment after cleanup: %q", environment)
	}
}

func TestUbuntuQemuValidityCheckReportsAllResults(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the guest validation script needs a Unix shell")
	}
	const (
		nextKernel = "6.8.0-60-generic"
		oldKernel  = "6.8.0-55-generic"
	)
	for _, tc := range []struct {
		name       string
		config     map[string]string
		port       bool
		buildHacks bool
		proxyFile  string
		proxyEnv   string
		failed     []string
		exitCode   int
	}{
		{name: "baseline upgrade and static agent awaiting port"},
		{name: "keep installer with no virtual metapackage", config: map[string]string{
			"SW_KEEP_INSTALLER_KERNEL": "true", "TEST_RUNNING": nextKernel, "TEST_VIRTUAL": "",
		}},
		{name: "autoinstall virtual and keep installer", config: map[string]string{
			"SW_KEEP_INSTALLER_KERNEL": "true", "SW_AUTOINSTALL_VIRTUAL_KERNEL": "true", "TEST_RUNNING": nextKernel,
			"SW_UBUNTU_TYPE": "desktop", "SW_VALIDATE_STRICT": "true", "TEST_AGENT_ACTIVE": "active",
		}, port: true},
		{name: "unexpected next-boot kernel", config: map[string]string{"TEST_VIRTUAL": oldKernel}, failed: []string{"kernel"}},
		{name: "installer kernel replaced", config: map[string]string{"SW_KEEP_INSTALLER_KERNEL": "true"}, failed: []string{"kernel"}},
		{name: "wrong running kernel flavour", config: map[string]string{"TEST_RUNNING": "6.8.0-60-lowlatency"}, failed: []string{"kernel"}},
		{name: "static agent inactive despite connected port", port: true, failed: []string{"guest_agent"}},
		{name: "disabled agent", config: map[string]string{"TEST_AGENT_ENABLED": "disabled"}, failed: []string{"guest_agent"}},
		{name: "masked GDM", config: map[string]string{"SW_UBUNTU_TYPE": "desktop", "TEST_DISPLAY_STATE": "masked"}, failed: []string{"gdm3"}},
		{name: "proxy apt configuration",
			config: map[string]string{"SW_VALIDATE_STRICT": "true", "TEST_APT_CONFIG": `Acquire::https::Proxy::mirror "` + ubuntuQemuTestAptProxy + `";`},
			failed: []string{"apt_proxy"}, exitCode: 1},
		{name: "proxy drop-in", proxyFile: "90curtin-aptproxy", failed: []string{"apt_proxy"}},
		{name: "proxy environment", proxyEnv: "  export HTTP_PROXY=" + ubuntuQemuTestAptProxy, failed: []string{"apt_proxy"}},
		{name: "empty proxy value", config: map[string]string{"TEST_APT_CONFIG": `Acquire::http::Proxy "";`}},
		{name: "degraded and build overrides left behind, report only", config: map[string]string{"TEST_SYSTEM_STATE": "degraded"}, buildHacks: true,
			failed: []string{"systemd", "apt_timers", "dpkg_io", "man_db", "initramfs"}},
		{name: "strict records every failure", config: map[string]string{
			"SW_VALIDATE_STRICT": "true", "SW_UBUNTU_TYPE": "desktop", "TEST_SYSTEM_STATE": "degraded", "TEST_NETWORK": "", "TEST_DNS": "fail",
			"TEST_DISPLAY_MANAGER": "lightdm.service", "TEST_RENDERER": "networkd", "TEST_AGENT_ENABLED": "masked",
		}, buildHacks: true, failed: []string{"systemd", "network", "dns", "guest_agent", "gdm3", "renderer", "apt_timers", "dpkg_io", "man_db", "initramfs"}, exitCode: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			validator := readRepoFile(t, ubuntuQemuSeedDir+"/qemu-server/validate.sh")
			for _, path := range []string{"/boot/", "/dev/virtio-ports/", "/var/lib/man-db/", "/usr/lib/udev/rules.d/", "/etc/"} {
				validator = strings.ReplaceAll(validator, path, dir+path)
			}
			writeQemuTestFile(t, dir, "validate.sh", validator, 0o600)
			writeQemuTestFile(t, dir, "boot/grub/grub.cfg", " linux /boot/vmlinuz-"+nextKernel+" root=test\n", 0o600)
			writeQemuTestFile(t, dir, "boot/vmlinuz-"+nextKernel, "", 0o600)
			writeQemuTestFile(t, dir, "boot/initrd.img-"+nextKernel, "", 0o600)
			writeQemuTestFile(t, dir, "usr/lib/udev/rules.d/60-qemu-guest-agent.rules",
				`SUBSYSTEM=="virtio-ports", ATTR{name}=="org.qemu.guest_agent.0", \
  TAG+="systemd", ENV{SYSTEMD_WANTS}="qemu-guest-agent.service"`, 0o600)
			if tc.port {
				writeQemuTestFile(t, dir, "dev/virtio-ports/org.qemu.guest_agent.0", "", 0o600)
			}
			if tc.proxyFile != "" {
				writeQemuTestFile(t, dir, "etc/apt/apt.conf.d/"+tc.proxyFile, "", 0o600)
			}
			if tc.proxyEnv != "" {
				writeQemuTestFile(t, dir, "etc/environment", tc.proxyEnv+"\n", 0o600)
			}
			const shim = `#!/bin/sh
case "${0##*/}" in
    sudo) shift; exec "$@" ;;
    uname) echo "$TEST_RUNNING" ;;
    dpkg-query)
        if [ "$3" = linux-image-virtual ]; then
            [ -n "$TEST_VIRTUAL" ] && echo "linux-image-$TEST_VIRTUAL (= 1.0)"
        else
            echo installed
        fi ;;
    systemctl)
        case "$1 $2" in
            "is-system-running ") echo "$TEST_SYSTEM_STATE"; [ "$TEST_SYSTEM_STATE" = running ] ;;
            "list-units --failed") echo "fixture.service loaded failed failed test" ;;
            "is-active qemu-guest-agent.service") echo "$TEST_AGENT_ACTIVE"; [ "$TEST_AGENT_ACTIVE" = active ] ;;
            "is-enabled qemu-guest-agent.service") echo "$TEST_AGENT_ENABLED" ;;
            "is-enabled apt-daily.timer") echo "$TEST_APT_TIMER" ;;
            "is-enabled "*) echo static ;;
            "show -p")
                if [ "$3" = Id ]; then echo "$TEST_DISPLAY_MANAGER"; else echo "$TEST_DISPLAY_STATE"; fi ;;
            *) exit 99 ;;
        esac ;;
    ip) echo "$TEST_NETWORK" ;;
    apt-get) echo "https://mirror/ubuntu" ;;
    apt-config) printf '%s\n' "$TEST_APT_CONFIG" ;;
    getent) [ "$1 $2" = "ahostsv4 mirror" ] && [ "$TEST_DNS" = pass ] ;;
    netplan) echo "$TEST_RENDERER" ;;
    debconf-communicate) echo "$TEST_MAN_DB" ;;
    *) exit 99 ;;
esac
`
			for _, command := range []string{"sudo", "uname", "dpkg-query", "systemctl", "ip", "apt-get", "apt-config", "getent", "netplan", "debconf-communicate"} {
				writeQemuTestFile(t, dir, "bin/"+command, shim, 0o700)
			}
			env := map[string]string{
				"PATH":                          filepath.Join(dir, "bin") + string(os.PathListSeparator) + os.Getenv("PATH"),
				"SW_VALIDATE_STRICT":            "false",
				"SW_UBUNTU_TYPE":                "server",
				"SW_KEEP_INSTALLER_KERNEL":      "false",
				"SW_AUTOINSTALL_VIRTUAL_KERNEL": "false",
				"SW_APT_UNITS":                  "apt-daily.timer apt-daily-upgrade.timer unattended-upgrades.service",
				"SW_DPKG_IO_CONFIG":             filepath.Join(dir, "dpkg-io"),
				"SW_INITRAMFS_CONFIG":           filepath.Join(dir, "initramfs-conf"),
				"TEST_APT_TIMER":                "enabled",
				"TEST_RUNNING":                  oldKernel,
				"TEST_VIRTUAL":                  nextKernel,
				"TEST_SYSTEM_STATE":             "running",
				"TEST_AGENT_ACTIVE":             "inactive",
				"TEST_AGENT_ENABLED":            "static",
				"TEST_NETWORK":                  "IPv4 fixture",
				"TEST_DNS":                      "pass",
				"TEST_DISPLAY_MANAGER":          "gdm.service",
				"TEST_DISPLAY_STATE":            "loaded",
				"TEST_RENDERER":                 "NetworkManager",
				"TEST_MAN_DB":                   "0 true",
			}
			if tc.buildHacks {
				for _, path := range []string{"dpkg-io", "initramfs-conf"} {
					writeQemuTestFile(t, dir, path, "", 0o600)
				}
				env["TEST_MAN_DB"] = "0 false"
				env["TEST_APT_TIMER"] = "masked-runtime"
			} else {
				writeQemuTestFile(t, dir, "var/lib/man-db/auto-update", "", 0o600)
			}
			maps.Copy(env, tc.config)
			cmd := exec.Command("sh", filepath.Join(dir, "validate.sh"))
			for key, value := range env {
				cmd.Env = append(cmd.Env, key+"="+value)
			}
			output, err := cmd.CombinedOutput()
			result := 0
			if err != nil {
				if failure, ok := err.(*exec.ExitError); ok {
					result = failure.ExitCode()
				} else {
					t.Fatal(err)
				}
			}
			if result != tc.exitCode {
				t.Errorf("validity check exited %d, want %d\n%s", result, tc.exitCode, output)
			}

			names := []string{"kernel", "systemd", "network", "dns", "guest_agent"}
			if env["SW_UBUNTU_TYPE"] == "desktop" {
				names = append(names, "gdm3", "renderer")
			}
			names = append(names, "apt_timers", "apt_proxy", "dpkg_io", "man_db", "initramfs")
			format := regexp.MustCompile(`^SW_BENCH_CHECK ([a-z0-9_]+) (pass|fail) (.+)$`)
			var got, failed []string
			for _, line := range strings.Split(strings.TrimSpace(string(output)), "\n") {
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
			if !slices.Equal(got, names) || !slices.Equal(failed, tc.failed) {
				t.Errorf("checks %v failed %v, want checks %v failed %v\n%s", got, failed, names, tc.failed, output)
			}
		})
	}
}
