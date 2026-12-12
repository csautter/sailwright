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
				assertContainsAll(t, "base packages", base, "net-tools", "qemu-guest-agent")
				if strings.Contains(base, "linux-virtual") || strings.Contains(base, "linux-tools-virtual") {
					t.Errorf("installer kernel switch left a virtual kernel package in %s", base)
				}
			})
			t.Run("no Hyper-V guest tools", func(t *testing.T) {
				for _, vars := range []map[string]string{
					nil,
					{"perf_keep_installer_kernel": "true"},
					{"perf_autoinstall_virtual_kernel": "true"},
					{"perf_batch_apt": "true"},
					{"perf_initramfs_lz4": "true"},
				} {
					got := evalUbuntuQemuJSON(t, caseName, vars, nil, expressionLine)
					apt := fmt.Sprint(got["apt_base"], got["apt_desktop"])
					if strings.Contains(apt, "linux-cloud-tools") || strings.Contains(apt, "hyperv-daemons") {
						t.Errorf("QEMU build with %v installs Hyper-V guest tools: %s", vars, apt)
					}
				}
			})
			t.Run("perf_batch_apt", func(t *testing.T) {
				got := evalUbuntuQemuJSON(t, caseName, map[string]string{"perf_batch_apt": "true"}, nil, expressionLine)
				base, desktop := fmt.Sprint(got["apt_base"]), fmt.Sprint(got["apt_desktop"])
				assertContainsAll(t, "apt update", base, "apt-get -o Acquire::Languages=none update -q")
				const install = "sudo -A env NEEDRESTART_SUSPEND=1 apt-get -o Acquire::Languages=none install -y --no-install-recommends"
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
					prefix := "apt-get"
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

func ubuntuQemuProvisioners(t *testing.T, path string) (string, []*hclsyntax.Block) {
	t.Helper()

	template := readRepoFile(t, path)
	file, diags := hclsyntax.ParseConfig([]byte(template), path, hcl.InitialPos)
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
	return template, provisioners
}

func qemuProvisionerExpression(t *testing.T, template string, provisioner *hclsyntax.Block, name string) string {
	t.Helper()

	attr := provisioner.Body.Attributes[name]
	if attr == nil {
		t.Fatalf("provisioner at %s has no %s", provisioner.Range(), name)
	}
	source := attr.Expr.Range()
	return template[source.Start.Byte:source.End.Byte]
}

func TestUbuntuQemuBindsProvisionersInPhaseOrder(t *testing.T) {
	t.Parallel()

	template, provisioners := ubuntuQemuProvisioners(t, ubuntuQemuTemplatePath)
	phases := []string{"cloudinit_commands", "apt_base_commands", "apt_desktop_commands", "finalize_commands"}
	if len(provisioners) != len(phases)+2 {
		t.Fatalf("expected four phase provisioners, validation and optional trim, got %d", len(provisioners))
	}
	for i, local := range phases {
		attr := provisioners[i].Body.Attributes["inline"]
		if attr == nil || !isHCLTraversal(attr.Expr, "local", local) {
			t.Errorf("provisioner %d does not run local.%s", i, local)
		}
	}
	validate := provisioners[len(phases)]
	expression := func(name string) string {
		return qemuProvisionerExpression(t, template, validate, name)
	}
	if !strings.HasSuffix(expression("script"), "/cloud-init/qemu-server/validate.sh\"") {
		t.Fatal("expected guest validation after finalization")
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

func TestUbuntuQemuPerfFstrim(t *testing.T) {
	t.Parallel()

	cases := loadQemuArgvCases(t)
	const trim = "sudo -A fstrim -av"
	for _, source := range []struct {
		name, path, disk, finalize string
		eval                       func(*testing.T, string, map[string]string, string) (string, error)
	}{
		{"installer", ubuntuQemuTemplatePath, "local.qemu_source.disk_detect_zeroes", "local.finalize_commands",
			func(t *testing.T, arch string, vars map[string]string, expression string) (string, error) {
				return evalUbuntuQemuExpression(t, cases, cases.find(t, "linux-"+arch+"-kvm-server"), vars, nil, expression)
			}},
		{"cloudimg", ubuntuCloudImageTemplatePath, "local.qemu_args[var.arch]", "local.finalize_environment",
			func(t *testing.T, arch string, vars map[string]string, expression string) (string, error) {
				return evalCloudImageTemplate(t, cloudImageTemplateVars("linux", arch, arch, vars), expression)
			}},
	} {
		t.Run(source.name, func(t *testing.T) {
			t.Parallel()
			template, provisioners := ubuntuQemuProvisioners(t, source.path)
			if len(provisioners) < 2 {
				t.Fatal("expected validation and a final provisioner")
			}
			validation := slices.IndexFunc(provisioners, func(p *hclsyntax.Block) bool {
				script := p.Body.Attributes["script"]
				if script == nil {
					return false
				}
				source := script.Expr.Range()
				return strings.HasSuffix(template[source.Start.Byte:source.End.Byte], "/cloud-init/qemu-server/validate.sh\"")
			})
			last := provisioners[len(provisioners)-1]
			if validation < 0 || validation == len(provisioners)-1 || !slices.Equal(last.Labels, []string{"shell"}) {
				t.Fatal("expected a final shell provisioner after guest validation and before builder shutdown")
			}
			if source.name == "cloudimg" {
				if validation+3 != len(provisioners)-1 {
					t.Fatal("expected guest identity and download before the final provisioner")
				}
				guest, report := provisioners[validation+1], provisioners[validation+2]
				guestScript := qemuProvisionerExpression(t, template, guest, "script")
				if !strings.HasSuffix(guestScript, "/cloud-init/qemu-cloudimg/oci-guest-report.sh\"") ||
					!slices.Equal(report.Labels, []string{"file"}) ||
					qemuProvisionerExpression(t, template, report, "direction") != `"download"` ||
					qemuProvisionerExpression(t, template, report, "destination") != "var.oci_guest_report" {
					t.Fatal("OCI identity must come from the validated guest before final disk cleanup")
				}
			}
			attr := func(name string) string { return qemuProvisionerExpression(t, template, last, name) }
			if timeout := attr("timeout"); timeout != `"10m"` {
				t.Fatalf("final trim provisioner timeout = %s, want 10m", timeout)
			}
			expression := fmt.Sprintf("jsonencode({except = %s, inline = %s, env = %s, finalize = %s, disk = %s})",
				attr("except"), attr("inline"), attr("environment_vars"), source.finalize, source.disk)

			for _, arch := range []string{"amd64", "arm64"} {
				for _, tc := range []struct {
					name, discard    string
					enabled, restore bool
				}{
					{name: "default"},
					{name: "restore", restore: true},
					{name: "trim", enabled: true, discard: "unmap"},
					{name: "trim_and_restore", enabled: true, restore: true, discard: "unmap"},
					{name: "trim_with_default_discard", enabled: true},
					{name: "trim_with_ignore", enabled: true, discard: "ignore"},
				} {
					t.Run(arch+"/"+tc.name, func(t *testing.T) {
						t.Parallel()
						vars := map[string]string{"perf_validate": "true", "perf_disk_discard": tc.discard}
						if tc.enabled {
							vars["perf_fstrim"] = "true"
						}
						if tc.restore {
							vars["perf_mask_apt_timers"] = "true"
						}
						raw, err := source.eval(t, arch, vars, expression)
						defaultIgnore := tc.discard == "" && source.name == "installer" && arch == "amd64"
						if tc.enabled && (tc.discard == "ignore" || defaultIgnore) {
							if err == nil {
								t.Fatal("trim should require effective discard=unmap")
							}
							raw, err := source.eval(t, arch, vars, "jsonencode(local.disk_option_errors)")
							want := fmt.Sprintf(`["perf_fstrim=true needs perf_disk_discard=unmap (effective discard on %s is ignore)"]`, arch)
							if err != nil || strings.TrimSpace(raw) != want {
								t.Errorf("disk option errors = %q, %v, want %s", raw, err, want)
							}
							return
						}
						if err != nil {
							t.Fatal(err)
						}
						got := decodeQemuInputs(t, raw)
						var wantExcept []any
						if !tc.enabled {
							wantExcept = []any{"qemu.ubuntu"}
						}
						if !slices.Equal(got["except"].([]any), wantExcept) ||
							!slices.Equal(got["inline"].([]any), []any{trim}) ||
							!slices.Equal(got["env"].([]any), []any{"LANG=C.UTF-8", "LC_ALL=C.UTF-8", "LANGUAGE=", "SUDO_ASKPASS=/tmp/askpass.sh"}) {
							t.Fatalf("unexpected final provisioner (except %v, inline %v, environment %v)", got["except"], got["inline"], got["env"])
						}

						finalize := got["finalize"].([]any)
						wantLegacyTrim := tc.restore && !tc.enabled
						if source.name == "installer" {
							if slices.Contains(finalize, any(trim)) != wantLegacyTrim {
								t.Errorf("unexpected legacy trim in %v", finalize)
							}
						} else if !slices.Contains(finalize, any(fmt.Sprintf("SW_RESTORE_BUILD=%t", wantLegacyTrim))) {
							t.Errorf("unexpected legacy trim setting in %v", finalize)
						}
					})
				}
			}
		})
	}
}

func TestUbuntuQemuOCIGuestIdentity(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("guest identity uses POSIX shell commands")
	}
	t.Parallel()

	script := readRepoFile(t, "build/packer/linux/ubuntu/cloud-init/qemu-cloudimg/oci-guest-report.sh")
	script = strings.NewReplacer("/etc/os-release", "./os-release", "/tmp/sailwright-oci-guest.json", "./guest.json").Replace(script)
	for _, tt := range []struct {
		name, variant, release, arch, machine, packages, strict string
		want                                                    string
	}{
		{name: "server", variant: "server", release: "24.04.5", arch: "amd64", machine: "x86_64", strict: "true",
			packages: "base-files installed\ngdm3 config-files", want: `{"release":"24.04.5","type":"server","arch":"amd64"}`},
		{name: "desktop", variant: "desktop", release: "24.04.6", arch: "arm64", machine: "aarch64", strict: "true",
			packages: "ubuntu-desktop-minimal installed\ngdm3 installed", want: `{"release":"24.04.6","type":"desktop","arch":"arm64"}`},
		{name: "missing point release", variant: "server", release: "24.04", arch: "amd64", machine: "x86_64", strict: "true"},
		{name: "mismatched architecture", variant: "server", release: "24.04.5", arch: "amd64", machine: "aarch64", strict: "true"},
		{name: "incomplete desktop", variant: "desktop", release: "24.04.5", arch: "amd64", machine: "x86_64", strict: "true",
			packages: "ubuntu-desktop-minimal installed"},
		{name: "non-strict build", variant: "server", release: "24.04.5", arch: "amd64", machine: "x86_64", strict: "false"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, content := range map[string]string{
				"os-release": fmt.Sprintf("ID=ubuntu\nVERSION_ID=24.04\nVERSION_CODENAME=noble\nVERSION=%q\n", tt.release+" LTS (Noble Numbat)"),
				"dpkg":       "#!/bin/sh\nprintf '%s\\n' \"$TEST_DPKG_ARCH\"\n",
				"uname":      "#!/bin/sh\nprintf '%s\\n' \"$TEST_KERNEL_ARCH\"\n",
				"dpkg-query": "#!/bin/sh\nprintf '%s\\n' \"$TEST_PACKAGES\"\n",
			} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0700); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command("sh", "-c", script)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(),
				"PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"), "SW_OCI_TYPE="+tt.variant,
				"SW_OCI_ARCH="+tt.arch, "SW_OCI_STRICT="+tt.strict, "TEST_DPKG_ARCH="+tt.arch,
				"TEST_KERNEL_ARCH="+tt.machine, "TEST_PACKAGES="+tt.packages,
			)
			out, runErr := cmd.CombinedOutput()
			got, readErr := os.ReadFile(filepath.Join(dir, "guest.json"))
			if tt.want == "" {
				if runErr == nil || !os.IsNotExist(readErr) {
					t.Fatalf("invalid guest yielded a report: %q, run error %v, read error %v", got, runErr, readErr)
				}
				return
			}
			if runErr != nil || readErr != nil || strings.TrimSpace(string(got)) != tt.want {
				t.Fatalf("report = %q, want %q (shell %v %q, read %v)", got, tt.want, runErr, out, readErr)
			}
		})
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
		dnsRetries = "getent\nsleep 2\ngetent\nsleep 4\ngetent\n"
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
		detail     string
		dnsLog     string
	}{
		{name: "baseline upgrade and static agent awaiting port", dnsLog: "getent\n"},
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
		{name: "Hyper-V tools package left over", config: map[string]string{"SW_VALIDATE_STRICT": "true", "TEST_HV_PACKAGE": "installed"},
			detail: "hyperv_tools fail linux-cloud-tools-common=installed units: none", failed: []string{"hyperv_tools"}, exitCode: 1},
		{name: "Hyper-V daemon units present", config: map[string]string{"TEST_HV_UNITS": "hv-kvp-daemon.service hv-fcopy-daemon.service"},
			detail: "hyperv_tools fail linux-cloud-tools-common=absent units: hv-kvp-daemon.service=loaded hv-fcopy-daemon.service=loaded", failed: []string{"hyperv_tools"}},
		{name: "Hyper-V tools removed with configuration kept", config: map[string]string{"TEST_HV_PACKAGE": "config-files"},
			detail: "hyperv_tools pass no Hyper-V guest tools"},
		{name: "apt timer disabled", config: map[string]string{"TEST_APT_UPGRADE_TIMER": "disabled"},
			detail: "apt_timers fail timers not enabled: apt-daily-upgrade.timer=disabled", failed: []string{"apt_timers"}},
		{name: "apt timer failed", config: map[string]string{"TEST_APT_FAILED": "apt-daily.timer"},
			detail: "apt_timers fail failed units: apt-daily.timer", failed: []string{"apt_timers"}},
		{name: "masked GDM", config: map[string]string{"SW_UBUNTU_TYPE": "desktop", "TEST_DISPLAY_STATE": "masked"}, failed: []string{"gdm3"}},
		{name: "proxy apt configuration",
			config: map[string]string{"SW_VALIDATE_STRICT": "true", "TEST_APT_CONFIG": `Acquire::https::Proxy::mirror "` + ubuntuQemuTestAptProxy + `";`},
			failed: []string{"apt_proxy"}, exitCode: 1},
		{name: "proxy drop-in", proxyFile: "90curtin-aptproxy", failed: []string{"apt_proxy"}},
		{name: "proxy environment", proxyEnv: "  export HTTP_PROXY=" + ubuntuQemuTestAptProxy, failed: []string{"apt_proxy"}},
		{name: "empty proxy value", config: map[string]string{"TEST_APT_CONFIG": `Acquire::http::Proxy "";`}},
		{name: "DNS recovers on third attempt", config: map[string]string{"SW_VALIDATE_STRICT": "true", "TEST_DNS_FAILURES": "2"},
			dnsLog: dnsRetries, detail: "dns pass apt mirror lookup succeeded"},
		{name: "DNS remains unavailable", config: map[string]string{"SW_VALIDATE_STRICT": "true", "TEST_DNS_FAILURES": "3"},
			dnsLog: dnsRetries, detail: "dns fail apt mirror lookup failed after 3 attempts", failed: []string{"dns"}, exitCode: 1},
		{name: "no configured mirror", config: map[string]string{"SW_VALIDATE_STRICT": "true", "TEST_APT_SITE": ""},
			detail: "dns fail no HTTP(S) apt mirror configured", failed: []string{"dns"}, exitCode: 1},
		{name: "firmware refresh only", config: map[string]string{
			"SW_VALIDATE_STRICT": "true", "TEST_SYSTEM_STATE": "degraded", "TEST_FAILED_UNITS": "fwupd-refresh.service",
		}, detail: "systemd pass state=degraded tolerated_failed_units=fwupd-refresh.service"},
		{name: "another failed unit", config: map[string]string{"SW_VALIDATE_STRICT": "true", "TEST_SYSTEM_STATE": "degraded"},
			detail: "systemd fail state=degraded failed_units=fixture.service", failed: []string{"systemd"}, exitCode: 1},
		{name: "multiple failed units", config: map[string]string{
			"SW_VALIDATE_STRICT": "true", "TEST_SYSTEM_STATE": "degraded", "TEST_FAILED_UNITS": "fwupd-refresh.service fixture.service",
		}, detail: "systemd fail state=degraded failed_units=fwupd-refresh.service fixture.service", failed: []string{"systemd"}, exitCode: 1},
		{name: "non-degraded state", config: map[string]string{
			"SW_VALIDATE_STRICT": "true", "TEST_SYSTEM_STATE": "starting", "TEST_FAILED_UNITS": "fwupd-refresh.service",
		}, detail: "systemd fail state=starting failed_units=fwupd-refresh.service", failed: []string{"systemd"}, exitCode: 1},
		{name: "failed unit listing", config: map[string]string{
			"SW_VALIDATE_STRICT": "true", "TEST_SYSTEM_STATE": "degraded", "TEST_FAILED_UNITS": "fwupd-refresh.service", "TEST_LIST_FAILED": "true",
		}, detail: "systemd fail state=degraded failed_units=fwupd-refresh.service", failed: []string{"systemd"}, exitCode: 1},
		{name: "degraded and build overrides left behind, report only", config: map[string]string{"TEST_SYSTEM_STATE": "degraded"}, buildHacks: true,
			failed: []string{"systemd", "apt_timers", "dpkg_io", "man_db", "initramfs"}},
		{name: "strict records every failure", config: map[string]string{
			"SW_VALIDATE_STRICT": "true", "SW_UBUNTU_TYPE": "desktop", "TEST_SYSTEM_STATE": "degraded", "TEST_NETWORK": "", "TEST_DNS_FAILURES": "3",
			"TEST_DISPLAY_MANAGER": "lightdm.service", "TEST_RENDERER": "networkd", "TEST_AGENT_ENABLED": "masked",
			"TEST_HV_UNITS": "hv-vss-daemon.service",
		}, buildHacks: true, failed: []string{"systemd", "network", "dns", "guest_agent", "hyperv_tools", "gdm3", "renderer", "apt_timers", "dpkg_io", "man_db", "initramfs"}, exitCode: 1},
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
			writeQemuTestFile(t, dir, "dns.log", "", 0o600)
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
        elif [ "$3" = linux-cloud-tools-common ]; then
            [ -n "$TEST_HV_PACKAGE" ] && echo "$TEST_HV_PACKAGE"
        else
            echo installed
        fi ;;
    systemctl)
        case "$1 $2" in
            "is-system-running ") echo "$TEST_SYSTEM_STATE"; [ "$TEST_SYSTEM_STATE" = running ] ;;
            "list-units --failed")
                for unit in $TEST_FAILED_UNITS; do
                    printf '%s loaded failed failed\n' "$unit"
                done
                [ "$TEST_LIST_FAILED" != true ] ;;
            "is-active qemu-guest-agent.service") echo "$TEST_AGENT_ACTIVE"; [ "$TEST_AGENT_ACTIVE" = active ] ;;
            "is-enabled qemu-guest-agent.service") echo "$TEST_AGENT_ENABLED" ;;
            "is-enabled apt-daily.timer") echo "$TEST_APT_TIMER" ;;
            "is-enabled apt-daily-upgrade.timer") echo "$TEST_APT_UPGRADE_TIMER" ;;
            "is-failed --quiet") case " $TEST_APT_FAILED " in *" $3 "*) exit 0 ;; esac; exit 1 ;;
            "is-enabled "*) echo static ;;
            "show -p")
                if [ "${5#hv-}" != "$5" ]; then
                    case " $TEST_HV_UNITS " in *" $5 "*) echo loaded ;; *) echo not-found ;; esac
                elif [ "$3" = Id ]; then echo "$TEST_DISPLAY_MANAGER"; else echo "$TEST_DISPLAY_STATE"; fi ;;
            *) exit 99 ;;
        esac ;;
    ip) echo "$TEST_NETWORK" ;;
    apt-get) echo "$TEST_APT_SITE" ;;
    apt-config) printf '%s\n' "$TEST_APT_CONFIG" ;;
    getent)
        echo getent >> dns.log
        [ "$*" = "ahostsv4 10.0.2.2" ] &&
            [ "$(grep -c '^getent$' dns.log)" -gt "$TEST_DNS_FAILURES" ] ;;
    sleep) echo "sleep $*" >> dns.log ;;
    netplan) echo "$TEST_RENDERER" ;;
    debconf-communicate) echo "$TEST_MAN_DB" ;;
    *) exit 99 ;;
esac
`
			for _, command := range []string{"sudo", "uname", "dpkg-query", "systemctl", "ip", "apt-get", "apt-config", "getent", "sleep", "netplan", "debconf-communicate"} {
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
				"TEST_APT_UPGRADE_TIMER":        "enabled",
				"TEST_APT_FAILED":               "",
				"TEST_RUNNING":                  oldKernel,
				"TEST_VIRTUAL":                  nextKernel,
				"TEST_SYSTEM_STATE":             "running",
				"TEST_AGENT_ACTIVE":             "inactive",
				"TEST_AGENT_ENABLED":            "static",
				"TEST_NETWORK":                  "IPv4 fixture",
				"TEST_FAILED_UNITS":             "fixture.service",
				"TEST_APT_SITE":                 "https://10.0.2.2/ubuntu",
				"TEST_DNS_FAILURES":             "0",
				"TEST_DISPLAY_MANAGER":          "gdm.service",
				"TEST_DISPLAY_STATE":            "loaded",
				"TEST_RENDERER":                 "NetworkManager",
				"TEST_MAN_DB":                   "0 true",
				"TEST_HV_PACKAGE":               "",
				"TEST_HV_UNITS":                 "",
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
			cmd.Dir = dir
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

			names := []string{"kernel", "systemd", "network", "dns", "guest_agent", "hyperv_tools"}
			if env["SW_UBUNTU_TYPE"] == "desktop" {
				names = append(names, "gdm3", "renderer")
			}
			names = append(names, "apt_timers", "apt_proxy", "dpkg_io", "man_db", "initramfs")
			format := regexp.MustCompile(`^SW_BENCH_CHECK ([a-z0-9_]+) (pass|fail) (.+)$`)
			var got, failed []string
			var lines []string
			diagnostics := 0
			for _, line := range strings.Split(strings.TrimSpace(string(output)), "\n") {
				// A failed network check appends a bounded state dump.
				if strings.HasPrefix(line, "SW_NETWORK_DIAG ") {
					diagnostics++
					continue
				}
				lines = append(lines, line)
			}
			networkFailed := slices.Contains(tc.failed, "network") || slices.Contains(tc.failed, "dns")
			if (diagnostics > 0) != networkFailed || diagnostics > 60 {
				t.Errorf("%d network diagnostic lines with failed checks %v\n%s", diagnostics, tc.failed, output)
			}
			for _, line := range lines {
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
			if tc.detail != "" && !slices.Contains(lines, "SW_BENCH_CHECK "+tc.detail) {
				t.Errorf("expected detail %q\n%s", tc.detail, output)
			}
			if tc.dnsLog != "" || env["TEST_APT_SITE"] == "" {
				calls, err := os.ReadFile(filepath.Join(dir, "dns.log"))
				if err != nil || string(calls) != tc.dnsLog {
					t.Errorf("DNS calls = %q, %v, want %q", calls, err, tc.dnsLog)
				}
			}
		})
	}
}

// TestUbuntuQemuShellProvisionersUseFixedLocale keeps guest build logs
// reproducible: the seeds configure de_DE.UTF-8 for the image, and sshd would
// hand that locale to every provisioner command.
func TestUbuntuQemuShellProvisionersUseFixedLocale(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		template string
		eval     func(t *testing.T, expression string) map[string]any
	}{
		{"installer", ubuntuQemuTemplatePath, func(t *testing.T, expression string) map[string]any {
			return evalUbuntuQemuJSON(t, "linux-amd64-tcg-server", nil, nil, expression)
		}},
		{"cloudimg", ubuntuCloudImageTemplatePath, func(t *testing.T, expression string) map[string]any {
			raw, err := evalCloudImageTemplate(t, cloudImageTemplateVars("linux", "amd64", "amd64", nil), "jsonencode("+expression+")")
			if err != nil {
				t.Fatal(err)
			}
			return decodeQemuInputs(t, raw)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			template, provisioners := ubuntuQemuProvisioners(t, tc.template)
			shells := 0
			for _, provisioner := range provisioners {
				if len(provisioner.Labels) != 1 || provisioner.Labels[0] != "shell" {
					continue
				}
				shells++
				// Every shell provisioner, including future ones, must set the
				// locale through environment_vars; a missing attribute fails here.
				expression := qemuProvisionerExpression(t, template, provisioner, "environment_vars")
				// Packer console takes one line, so drop comment lines first.
				expression = regexp.MustCompile(`(?m)^\s*#.*$`).ReplaceAllString(expression, "")
				got := tc.eval(t, "{env = "+strings.Join(strings.Fields(expression), " ")+"}")
				values := map[string]string{}
				for _, entry := range got["env"].([]any) {
					key, value, _ := strings.Cut(fmt.Sprint(entry), "=")
					values[key] = value // Packer exports in order, so the last entry wins.
				}
				where := fmt.Sprintf("shell provisioner at %s", provisioner.Range())
				if values["LANG"] != "C.UTF-8" {
					t.Errorf("%s: LANG = %q, want C.UTF-8", where, values["LANG"])
				}
				if value, ok := values["LANGUAGE"]; !ok || value != "" {
					t.Errorf("%s: LANGUAGE = %q (set %v), want it set empty", where, value, ok)
				}
				allowed := []string{"C.UTF-8"}
				if script := provisioner.Body.Attributes["script"]; script != nil &&
					strings.Contains(qemuProvisionerExpression(t, template, provisioner, "script"), "validate.sh") {
					allowed = append(allowed, "C") // validate.sh has always run with LC_ALL=C.
				}
				if !slices.Contains(allowed, values["LC_ALL"]) {
					t.Errorf("%s: LC_ALL = %q, want one of %v", where, values["LC_ALL"], allowed)
				}
			}
			if shells < 5 {
				t.Errorf("expected at least five shell provisioners, found %d", shells)
			}
		})
	}
}
