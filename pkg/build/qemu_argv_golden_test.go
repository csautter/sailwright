package build

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// Golden QEMU argv tests for the Ubuntu QEMU template. The fixtures in
// testdata/qemu-argv were captured from the template before the perf_*
// switches existed; see testdata/qemu-argv/README.md. Never regenerate them
// from a newer template to make these tests pass.

const (
	qemuArgvFixtureDir = "pkg/build/testdata/qemu-argv"
	// The same expression as capture.py --expression current.
	ubuntuQemuInputsExpression = `jsonencode(merge({qemuargs = local.qemu_args[var.arch], source = local.qemu_source, export_commands = local.qcow2_export_commands}, {for name, value in {argv_templating = local.qemu_argv_templating} : name => value if value != {communicator = "ssh"}}))`
	qemuPluginGoldenVersion    = "v1.1.8"
)

type qemuArgvCase struct {
	Name string            `json:"name"`
	Vars map[string]string `json:"vars"`
}

type qemuArgvCases struct {
	Template string            `json:"template"`
	Common   map[string]string `json:"common"`
	Cases    []qemuArgvCase    `json:"cases"`
}

func loadQemuArgvCases(t *testing.T) qemuArgvCases {
	t.Helper()

	var cases qemuArgvCases
	if err := json.Unmarshal([]byte(readRepoFile(t, qemuArgvFixtureDir+"/cases.json")), &cases); err != nil {
		t.Fatalf("failed to parse cases.json: %v", err)
	}
	if cases.Template != ubuntuQemuTemplatePath || len(cases.Cases) == 0 {
		t.Fatalf("unexpected cases.json: template %q with %d cases", cases.Template, len(cases.Cases))
	}
	return cases
}

func (c qemuArgvCases) find(t *testing.T, name string) qemuArgvCase {
	t.Helper()

	for _, tc := range c.Cases {
		if tc.Name == name {
			return tc
		}
	}
	t.Fatalf("unknown golden case %q", name)
	return qemuArgvCase{}
}

// requirePackerEnv makes a missing packer a failure instead of a skip; the unit
// test CI job sets it where it installs Packer.
const requirePackerEnv = "SAILWRIGHT_REQUIRE_PACKER"

func requirePacker(t *testing.T) string {
	t.Helper()

	packer, err := exec.LookPath("packer")
	if err != nil {
		if os.Getenv(requirePackerEnv) == "1" {
			t.Fatalf("packer is not on PATH and %s=1 requires it: the golden QEMU argv tests evaluate the template with `packer console`", requirePackerEnv)
		}
		t.Skip("packer is not on PATH; the golden QEMU argv tests evaluate the template with `packer console` (set " + requirePackerEnv + "=1 to fail instead)")
	}
	return packer
}

// packerConsoleEnv isolates packer console from the caller: no plugins, no
// config, no checkpoint calls and no ambient PKR_VAR_* or CI settings.
func packerConsoleEnv(t *testing.T, extra map[string]string) []string {
	t.Helper()

	dir := t.TempDir()
	env := []string{
		"PACKER_PLUGIN_PATH=" + filepath.Join(dir, "plugins"),
		"PACKER_CONFIG_DIR=" + filepath.Join(dir, "config"),
		"CHECKPOINT_DISABLE=1",
	}
	for _, key := range []string{"PATH", "HOME", "TMPDIR", "SYSTEMROOT", "USERPROFILE"} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	for key, value := range extra {
		env = append(env, key+"="+value)
	}
	return env
}

// evalUbuntuQemuInputs evaluates the template inputs for a golden case with
// extra variables and environment, returning packer console's output.
func evalUbuntuQemuInputs(t *testing.T, cases qemuArgvCases, tc qemuArgvCase, vars, env map[string]string) (string, error) {
	t.Helper()

	return evalUbuntuQemuExpression(t, cases, tc, vars, env, ubuntuQemuInputsExpression)
}

// evalUbuntuQemuExpression evaluates one HCL expression with packer console.
func evalUbuntuQemuExpression(t *testing.T, cases qemuArgvCases, tc qemuArgvCase, vars, env map[string]string, expression string) (string, error) {
	t.Helper()

	packer := requirePacker(t)
	merged := map[string]string{}
	for _, source := range []map[string]string{cases.Common, tc.Vars, vars} {
		for key, value := range source {
			merged[key] = value
		}
	}
	keys := make([]string, 0, len(merged))
	for key := range merged {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	args := []string{"console"}
	for _, key := range keys {
		args = append(args, "-var", key+"="+merged[key])
	}
	args = append(args, cases.Template)

	// #nosec G204 -- fixed packer subcommand with test-controlled arguments.
	cmd := exec.Command(packer, args...)
	cmd.Dir = repoPath(t, ".")
	cmd.Env = packerConsoleEnv(t, env)
	cmd.Stdin = strings.NewReader(expression + "\n")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("packer console for %s: %w\n%s%s", tc.Name, err, stdout.String(), stderr.String())
	}
	return strings.TrimSpace(stdout.String()) + "\n", nil
}

func mustEvalUbuntuQemuInputs(t *testing.T, cases qemuArgvCases, tc qemuArgvCase, vars, env map[string]string) map[string]any {
	t.Helper()

	raw, err := evalUbuntuQemuInputs(t, cases, tc, vars, env)
	if err != nil {
		t.Fatal(err)
	}
	return decodeQemuInputs(t, raw)
}

func decodeQemuInputs(t *testing.T, raw string) map[string]any {
	t.Helper()

	var decoded map[string]any
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		t.Fatalf("failed to decode QEMU inputs %q: %v", raw, err)
	}
	return decoded
}

func goldenQemuInputs(t *testing.T, name string) map[string]any {
	t.Helper()

	return decodeQemuInputs(t, readRepoFile(t, qemuArgvFixtureDir+"/inputs/"+name+".json"))
}

func TestUbuntuQemuTemplateInputsMatchGolden(t *testing.T) {
	t.Parallel()
	requirePacker(t)

	cases := loadQemuArgvCases(t)
	for _, tc := range cases.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()

			got, err := evalUbuntuQemuInputs(t, cases, tc, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			want := readRepoFile(t, qemuArgvFixtureDir+"/inputs/"+tc.Name+".json")
			if got != want {
				t.Errorf("QEMU inputs with all perf_* switches at their defaults differ from the golden file\nwant: %s\ngot:  %s", want, got)
			}
		})
	}
}

// The golden test evaluates local.qemu_source, local.qemu_args,
// local.qemu_argv_templating and local.qcow2_export_commands; this check makes
// sure the plugin receives exactly those values.
func TestUbuntuQemuSourceBlockUsesEvaluatedLocals(t *testing.T) {
	t.Parallel()

	template := readRepoFile(t, ubuntuQemuTemplatePath)
	for _, problem := range qemuTemplateShapeProblems(template) {
		t.Error(problem)
	}

	// The allow-list of argv attributes is the set the golden inputs record.
	golden := goldenQemuInputs(t, "linux-arm64-kvm-server")["source"].(map[string]any)
	goldenNames := make([]string, 0, len(golden))
	for name := range golden {
		goldenNames = append(goldenNames, name)
	}
	allowed := append([]string(nil), qemuSourceArgvAttributes...)
	sort.Strings(goldenNames)
	sort.Strings(allowed)
	if !reflect.DeepEqual(allowed, goldenNames) {
		t.Errorf("the qemu source argv allow-list %v differs from the golden source attributes %v", allowed, goldenNames)
	}

	postProcessor, ok := textBetween(template, "post-processor \"shell-local\" {\n", "\n  }")
	if !ok || strings.TrimSpace(postProcessor) != "inline = local.qcow2_export_commands" {
		t.Errorf("expected the export post-processor to run local.qcow2_export_commands, got %q", postProcessor)
	}
}

// Allow-list of the attributes of the top-level qemu source block. Adding an
// attribute to the template fails TestUbuntuQemuSourceBlockUsesEvaluatedLocals
// until it is added here and, if it reaches the QEMU argv, to the offline
// contract (local.qemu_source and the golden inputs) deliberately.
var (
	// Attributes the plugin turns into QEMU argv: each takes its value from
	// local.qemu_source.<name>, which the golden inputs record.
	qemuSourceArgvAttributes = []string{
		"qemu_binary", "vm_name", "headless", "output_directory", "qmp_socket_path",
		"iso_url", "iso_checksum", "memory", "cpu_model", "disk_size", "disk_interface",
		"disk_cache", "disk_discard", "disk_detect_zeroes", "format", "display", "net_device",
		"efi_boot", "efi_firmware_code", "efi_firmware_vars", "efi_drop_efivars",
		"cd_label", "cd_files", "vnc_bind_address", "vnc_port_min", "vnc_port_max", "vnc_use_password",
	}
	// Argv attributes taken from other evaluated locals, with their only allowed value.
	qemuSourceEvaluatedAttributes = map[string]string{
		"qemuargs":     "local.qemu_args[var.arch]",
		"communicator": "local.qemu_argv_templating.communicator",
	}
	// Attributes that never reach the QEMU argv; any single-line value.
	qemuSourceOtherAttributes = []string{
		"vnc_password", "ssh_username", "ssh_password", "ssh_timeout",
		"boot_wait", "boot_command", "shutdown_command",
	}
)

const (
	qemuSourceBlockHeader = "source \"qemu\" \"ubuntu\" {"
	qemuBuildSources      = "  sources = [\"source.qemu.ubuntu\"]"
)

var (
	// A source block (or dynamic source block) at any nesting and indentation.
	hclSourceBlock = regexp.MustCompile(`(?m)^[ \t]*(?:source[ \t]*["{]|dynamic[ \t]*"source")`)
	hclBuildBlock  = regexp.MustCompile(`(?m)^[ \t]*build\b[^=\n]*\{`)
	hclSourcesAttr = regexp.MustCompile(`(?m)^[ \t]*sources\b`)
	// One single-line attribute at the top level of a packer fmt'ed block.
	hclTopLevelAttribute = regexp.MustCompile(`^  ([A-Za-z_][A-Za-z0-9_-]*) *= *(\S.*)$`)
)

// qemuTemplateShapeProblems checks the Ubuntu QEMU template against a fixed
// shape instead of interpreting HCL: one top-level source "qemu" "ubuntu"
// block whose attributes are all on the allow-list above, no other source
// block anywhere, and a single build block that binds it with the exact
// expected sources declaration. Anything else is a problem.
func qemuTemplateShapeProblems(template string) []string {
	var problems []string

	sourceBlocks := hclSourceBlock.FindAllString(template, -1)
	if len(sourceBlocks) != 1 || sourceBlocks[0] != "source \"" || !strings.Contains(template, "\n"+qemuSourceBlockHeader+"\n") {
		problems = append(problems, fmt.Sprintf("expected exactly one source block, the top-level %s, found %d: %q", qemuSourceBlockHeader, len(sourceBlocks), sourceBlocks))
	}
	builds := hclBuildBlock.FindAllString(template, -1)
	if len(builds) != 1 || !strings.Contains(template, "\nbuild {\n"+qemuBuildSources+"\n") {
		problems = append(problems, fmt.Sprintf("expected exactly one top-level build block starting with %s, found %q", strings.TrimSpace(qemuBuildSources), builds))
	}
	if count := len(hclSourcesAttr.FindAllString(template, -1)); count != 1 {
		problems = append(problems, fmt.Sprintf("expected exactly one sources declaration, found %d", count))
	}

	body, ok := textBetween(template, "\n"+qemuSourceBlockHeader+"\n", "\n}\n")
	if !ok {
		return append(problems, "failed to locate the top-level qemu source block")
	}
	allowed := map[string]string{}
	for _, name := range qemuSourceArgvAttributes {
		allowed[name] = "local.qemu_source." + name
	}
	for name, value := range qemuSourceEvaluatedAttributes {
		allowed[name] = value
	}
	for _, name := range qemuSourceOtherAttributes {
		allowed[name] = ""
	}
	seen := map[string]bool{}
	var unknown []string
	for _, line := range strings.Split(body, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		match := hclTopLevelAttribute.FindStringSubmatch(line)
		if match == nil {
			problems = append(problems, fmt.Sprintf("unexpected line in the qemu source block (only single-line attributes are allowed): %q", line))
			continue
		}
		name, value := match[1], strings.TrimSpace(match[2])
		want, known := allowed[name]
		switch {
		case !known:
			unknown = append(unknown, name)
		case seen[name]:
			problems = append(problems, fmt.Sprintf("qemu source attribute %s is set twice", name))
		case want != "" && value != want:
			problems = append(problems, fmt.Sprintf("expected %s = %s in the qemu source block, got %q", name, want, value))
		}
		seen[name] = true
	}
	if len(unknown) > 0 {
		problems = append(problems, fmt.Sprintf("qemu source attributes not on the allow-list: %s; add them to the allow-list and the offline argv contract deliberately", strings.Join(unknown, ", ")))
	}
	missing := []string{}
	for name := range allowed {
		if !seen[name] {
			missing = append(missing, name)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		problems = append(problems, fmt.Sprintf("expected the qemu source block to set %s", strings.Join(missing, ", ")))
	}
	return problems
}

// qemuInputsEdit applies the expected change of one switch to golden inputs.
type qemuInputsEdit func(t *testing.T, inputs map[string]any)

func setQemuSource(name string, value any) qemuInputsEdit {
	return func(t *testing.T, inputs map[string]any) {
		t.Helper()
		source := inputs["source"].(map[string]any)
		if _, ok := source[name]; !ok {
			t.Fatalf("golden source has no %s", name)
		}
		source[name] = value
	}
}

func replaceQemuArg(flag, from, to string) qemuInputsEdit {
	return func(t *testing.T, inputs map[string]any) {
		t.Helper()
		found := 0
		for _, raw := range inputs["qemuargs"].([]any) {
			arg := raw.([]any)
			if len(arg) == 2 && arg[0] == flag && arg[1] == from {
				arg[1] = to
				found++
			}
		}
		if found != 1 {
			t.Fatalf("expected exactly one %s %q in the golden qemuargs, found %d", flag, from, found)
		}
	}
}

func appendQemuArgs(args ...[2]string) qemuInputsEdit {
	return func(t *testing.T, inputs map[string]any) {
		t.Helper()
		qemuArgs := inputs["qemuargs"].([]any)
		for _, arg := range args {
			qemuArgs = append(qemuArgs, []any{arg[0], arg[1]})
		}
		inputs["qemuargs"] = qemuArgs
	}
}

func replaceExportCommand(from, to string) qemuInputsEdit {
	return func(t *testing.T, inputs map[string]any) {
		t.Helper()
		commands := inputs["export_commands"].([]any)
		for index, command := range commands {
			if command == from {
				commands[index] = to
				return
			}
		}
		t.Fatalf("golden export commands have no %q", from)
	}
}

type qemuSwitchCase struct {
	name   string
	golden string
	vars   map[string]string
	env    map[string]string
	edits  []qemuInputsEdit
}

// assertQemuSwitches checks that each switch changes the golden inputs by
// exactly the given edits; a case without edits must equal the golden file.
func assertQemuSwitches(t *testing.T, switches []qemuSwitchCase) {
	t.Helper()
	requirePacker(t)

	cases := loadQemuArgvCases(t)
	for _, sc := range switches {
		t.Run(sc.name, func(t *testing.T) {
			t.Parallel()

			want := goldenQemuInputs(t, sc.golden)
			for _, edit := range sc.edits {
				edit(t, want)
			}
			got := mustEvalUbuntuQemuInputs(t, cases, cases.find(t, sc.golden), sc.vars, sc.env)
			if !reflect.DeepEqual(got, want) {
				wantJSON, _ := json.Marshal(want)
				gotJSON, _ := json.Marshal(got)
				t.Errorf("unexpected QEMU inputs for %s with %v\nwant: %s\ngot:  %s", sc.golden, sc.vars, wantJSON, gotJSON)
			}
		})
	}
}

const (
	goldenArm64Drive = "if=none,media=disk,id=disk,format=qcow2,file.filename=/cache/ubuntu/qemu-ubuntu-server-packer-arm64.qcow2,discard=unmap,detect-zeroes=unmap"
	goldenAmd64Smp   = "cpus=4,cores=4,sockets=1,threads=1"
	goldenArm64Code  = "/cache/qemu-uefi/usr/share/AAVMF/AAVMF_CODE.no-secboot.fd"
)

func TestUbuntuQemuPerfAmd64DiskInterface(t *testing.T) {
	t.Parallel()

	assertQemuSwitches(t, []qemuSwitchCase{
		{name: "ide", golden: "linux-amd64-kvm-server", vars: map[string]string{"perf_amd64_disk_interface": "ide"}},
		{name: "virtio", golden: "linux-amd64-kvm-server", vars: map[string]string{"perf_amd64_disk_interface": "virtio"},
			edits: []qemuInputsEdit{setQemuSource("disk_interface", "virtio")}},
		// The amd64 qemuargs replace the plugin's -device list, so the SCSI controller and disk come from the template.
		{name: "virtio-scsi", golden: "linux-amd64-tcg-desktop", vars: map[string]string{"perf_amd64_disk_interface": "virtio-scsi"},
			edits: []qemuInputsEdit{
				setQemuSource("disk_interface", "virtio-scsi"),
				appendQemuArgs([2]string{"-device", "virtio-scsi-pci,id=scsi0"}, [2]string{"-device", "scsi-hd,bus=scsi0.0,drive=drive0"}),
			}},
		{name: "arm64 unaffected", golden: "linux-arm64-kvm-server", vars: map[string]string{"perf_amd64_disk_interface": "virtio-scsi"}},
	})
}

func TestUbuntuQemuPerfDiskCacheDiscardDetectZeroes(t *testing.T) {
	t.Parallel()

	arm64Drive := func(discard, detectZeroes string) string {
		return strings.Replace(goldenArm64Drive, "discard=unmap,detect-zeroes=unmap", "discard="+discard+",detect-zeroes="+detectZeroes, 1)
	}
	assertQemuSwitches(t, []qemuSwitchCase{
		{name: "amd64 cache", golden: "linux-amd64-kvm-server", vars: map[string]string{"perf_disk_cache": "none"},
			edits: []qemuInputsEdit{setQemuSource("disk_cache", "none")}},
		{name: "amd64 discard", golden: "linux-amd64-kvm-server", vars: map[string]string{"perf_disk_discard": "unmap"},
			edits: []qemuInputsEdit{setQemuSource("disk_discard", "unmap")}},
		{name: "amd64 detect-zeroes", golden: "linux-amd64-tcg-server", vars: map[string]string{"perf_disk_detect_zeroes": "on"},
			edits: []qemuInputsEdit{setQemuSource("disk_detect_zeroes", "on")}},
		{name: "amd64 detect-zeroes unmap with discard unmap", golden: "linux-amd64-tcg-server",
			vars:  map[string]string{"perf_disk_discard": "unmap", "perf_disk_detect_zeroes": "unmap"},
			edits: []qemuInputsEdit{setQemuSource("disk_discard", "unmap"), setQemuSource("disk_detect_zeroes", "unmap")}},
		{name: "arm64 cache", golden: "linux-arm64-kvm-server", vars: map[string]string{"perf_disk_cache": "none"},
			edits: []qemuInputsEdit{replaceQemuArg("-drive", goldenArm64Drive, goldenArm64Drive+",cache=none")}},
		// detect-zeroes=unmap unmaps nothing without discard=unmap, so the omitted value follows discard.
		{name: "arm64 discard ignore", golden: "linux-arm64-kvm-server", vars: map[string]string{"perf_disk_discard": "ignore"},
			edits: []qemuInputsEdit{replaceQemuArg("-drive", goldenArm64Drive, arm64Drive("ignore", "on"))}},
		{name: "arm64 discard ignore detect-zeroes off", golden: "linux-arm64-tcg-server",
			vars:  map[string]string{"perf_disk_discard": "ignore", "perf_disk_detect_zeroes": "off"},
			edits: []qemuInputsEdit{replaceQemuArg("-drive", goldenArm64Drive, arm64Drive("ignore", "off"))}},
		{name: "arm64 detect-zeroes", golden: "linux-arm64-tcg-server", vars: map[string]string{"perf_disk_detect_zeroes": "on"},
			edits: []qemuInputsEdit{replaceQemuArg("-drive", goldenArm64Drive, arm64Drive("unmap", "on"))}},
		{name: "arm64 explicit defaults", golden: "darwin-arm64-hvf-server",
			vars: map[string]string{"perf_disk_discard": "unmap", "perf_disk_detect_zeroes": "unmap"}},
		{name: "arm64 detect-zeroes unmap with default discard", golden: "linux-arm64-kvm-server",
			vars: map[string]string{"perf_disk_detect_zeroes": "unmap"}},
	})
}

// assertQemuDiskSwitchesRejected checks that incompatible disk switches fail
// during evaluation with a message that names the required setting.
func assertQemuDiskSwitchesRejected(t *testing.T, rejected []qemuSwitchCase, wantMessages map[string]string) {
	t.Helper()
	requirePacker(t)

	cases := loadQemuArgvCases(t)
	for _, sc := range rejected {
		t.Run(sc.name, func(t *testing.T) {
			t.Parallel()

			tc := cases.find(t, sc.golden)
			if got, err := evalUbuntuQemuInputs(t, cases, tc, sc.vars, sc.env); err == nil {
				t.Fatalf("expected %s with %v to fail, got %s", sc.golden, sc.vars, got)
			}
			raw, err := evalUbuntuQemuExpression(t, cases, tc, sc.vars, sc.env, "jsonencode(local.disk_option_errors)")
			if err != nil {
				t.Fatal(err)
			}
			var messages []string
			if err := json.Unmarshal([]byte(raw), &messages); err != nil {
				t.Fatalf("failed to decode disk option errors %q: %v", raw, err)
			}
			if want := wantMessages[sc.name]; len(messages) != 1 || messages[0] != want {
				t.Errorf("expected disk option errors [%q], got %q", want, messages)
			}
		})
	}
}

func TestUbuntuQemuPerfDiskDetectZeroesUnmapNeedsDiscardUnmap(t *testing.T) {
	t.Parallel()

	assertQemuDiskSwitchesRejected(t, []qemuSwitchCase{
		{name: "amd64 default discard", golden: "linux-amd64-tcg-server", vars: map[string]string{"perf_disk_detect_zeroes": "unmap"}},
		{name: "amd64 discard ignore", golden: "darwin-amd64-tcg-server",
			vars: map[string]string{"perf_disk_discard": "ignore", "perf_disk_detect_zeroes": "unmap"}},
		{name: "arm64 discard ignore", golden: "linux-arm64-kvm-server",
			vars: map[string]string{"perf_disk_discard": "ignore", "perf_disk_detect_zeroes": "unmap"}},
	}, map[string]string{
		"amd64 default discard": "perf_disk_detect_zeroes=unmap needs perf_disk_discard=unmap (effective discard on amd64 is ignore)",
		"amd64 discard ignore":  "perf_disk_detect_zeroes=unmap needs perf_disk_discard=unmap (effective discard on amd64 is ignore)",
		"arm64 discard ignore":  "perf_disk_detect_zeroes=unmap needs perf_disk_discard=unmap (effective discard on arm64 is ignore)",
	})
}

func TestUbuntuQemuPerfDiskAio(t *testing.T) {
	t.Parallel()

	assertQemuSwitches(t, []qemuSwitchCase{
		{name: "arm64 io_uring", golden: "linux-arm64-kvm-server", vars: map[string]string{"perf_disk_aio": "io_uring"},
			edits: []qemuInputsEdit{replaceQemuArg("-drive", goldenArm64Drive, goldenArm64Drive+",aio=io_uring")}},
		{name: "arm64 native after cache none", golden: "linux-arm64-kvm-server", vars: map[string]string{"perf_disk_aio": "native", "perf_disk_cache": "none"},
			edits: []qemuInputsEdit{replaceQemuArg("-drive", goldenArm64Drive, goldenArm64Drive+",cache=none,aio=native")}},
		{name: "arm64 native after cache directsync", golden: "linux-arm64-tcg-server", vars: map[string]string{"perf_disk_aio": "native", "perf_disk_cache": "directsync"},
			edits: []qemuInputsEdit{replaceQemuArg("-drive", goldenArm64Drive, goldenArm64Drive+",cache=directsync,aio=native")}},
		{name: "arm64 threads on macOS", golden: "darwin-arm64-hvf-server", vars: map[string]string{"perf_disk_aio": "threads"},
			edits: []qemuInputsEdit{replaceQemuArg("-drive", goldenArm64Drive, goldenArm64Drive+",aio=threads")}},
		// The QEMU plugin offers no aio setting for the disks it attaches.
		{name: "amd64 unaffected", golden: "linux-amd64-kvm-server", vars: map[string]string{"perf_disk_aio": "threads"}},
		{name: "amd64 native unaffected on macOS", golden: "darwin-amd64-tcg-server", vars: map[string]string{"perf_disk_aio": "native"}},
	})
}

func TestUbuntuQemuPerfDiskAioRejectsIncompatibleModes(t *testing.T) {
	t.Parallel()

	needsDirect := "perf_disk_aio=native needs perf_disk_cache=none or perf_disk_cache=directsync"
	assertQemuDiskSwitchesRejected(t, []qemuSwitchCase{
		{name: "native default cache", golden: "linux-arm64-kvm-server", vars: map[string]string{"perf_disk_aio": "native"}},
		{name: "native writeback", golden: "linux-arm64-tcg-server", vars: map[string]string{"perf_disk_aio": "native", "perf_disk_cache": "writeback"}},
		{name: "native unsafe", golden: "linux-arm64-kvm-desktop", vars: map[string]string{"perf_disk_aio": "native", "perf_disk_cache": "unsafe"}},
		{name: "native on macOS", golden: "darwin-arm64-hvf-server", vars: map[string]string{"perf_disk_aio": "native", "perf_disk_cache": "none"}},
		{name: "io_uring on macOS", golden: "darwin-arm64-hvf-desktop", vars: map[string]string{"perf_disk_aio": "io_uring"}},
	}, map[string]string{
		"native default cache": needsDirect,
		"native writeback":     needsDirect,
		"native unsafe":        needsDirect,
		"native on macOS":      "perf_disk_aio=native is Linux-only; use threads or leave it empty on darwin",
		"io_uring on macOS":    "perf_disk_aio=io_uring is Linux-only; use threads or leave it empty on darwin",
	})
}

func TestUbuntuQemuPerfAmd64NetDevice(t *testing.T) {
	t.Parallel()

	assertQemuSwitches(t, []qemuSwitchCase{
		{name: "amd64", golden: "linux-amd64-kvm-server", vars: map[string]string{"perf_amd64_net_device": "virtio-net"},
			edits: []qemuInputsEdit{setQemuSource("net_device", "virtio-net")}},
		{name: "arm64 unaffected", golden: "linux-arm64-kvm-server", vars: map[string]string{"perf_amd64_net_device": "virtio-net"}},
	})
}

func TestUbuntuQemuPerfTcgCpuModels(t *testing.T) {
	t.Parallel()

	assertQemuSwitches(t, []qemuSwitchCase{
		{name: "amd64 tcg", golden: "linux-amd64-tcg-server", vars: map[string]string{"perf_amd64_tcg_cpu_model": "max"},
			edits: []qemuInputsEdit{setQemuSource("cpu_model", "max")}},
		{name: "amd64 kvm keeps host", golden: "linux-amd64-kvm-server", vars: map[string]string{"perf_amd64_tcg_cpu_model": "max"}},
		{name: "arm64 tcg", golden: "linux-arm64-tcg-server", vars: map[string]string{"perf_arm64_tcg_cpu_model": "cortex-a72"},
			edits: []qemuInputsEdit{
				setQemuSource("cpu_model", "cortex-a72"),
				replaceQemuArg("-cpu", "max,sve=off,sme=off,pauth-impdef=on", "cortex-a72"),
			}},
		{name: "arm64 kvm keeps host", golden: "linux-arm64-kvm-server", vars: map[string]string{"perf_arm64_tcg_cpu_model": "cortex-a72"}},
		{name: "arm64 hvf keeps host", golden: "darwin-arm64-hvf-server", vars: map[string]string{"perf_arm64_tcg_cpu_model": "cortex-a72"}},
	})
}

func TestUbuntuQemuPerfTcgThreadAndTbSize(t *testing.T) {
	t.Parallel()

	single := map[string]string{"perf_tcg_thread": "single"}
	tbSize := map[string]string{"perf_tcg_tb_size": "2048"}
	assertQemuSwitches(t, []qemuSwitchCase{
		{name: "amd64 thread", golden: "linux-amd64-tcg-server", vars: single,
			edits: []qemuInputsEdit{replaceQemuArg("-accel", "tcg,thread=multi,tb-size=1024", "tcg,thread=single,tb-size=1024")}},
		{name: "amd64 tb-size", golden: "darwin-amd64-tcg-server", vars: tbSize,
			edits: []qemuInputsEdit{replaceQemuArg("-accel", "tcg,thread=multi,tb-size=1024", "tcg,thread=multi,tb-size=2048")}},
		{name: "arm64 thread", golden: "linux-arm64-tcg-desktop", vars: single,
			edits: []qemuInputsEdit{replaceQemuArg("-accel", "tcg,thread=multi,tb-size=1024", "tcg,thread=single,tb-size=1024")}},
		{name: "arm64 tb-size", golden: "linux-arm64-tcg-server", vars: tbSize,
			edits: []qemuInputsEdit{replaceQemuArg("-accel", "tcg,thread=multi,tb-size=1024", "tcg,thread=multi,tb-size=2048")}},
		{name: "amd64 kvm unaffected", golden: "linux-amd64-kvm-server", vars: map[string]string{"perf_tcg_thread": "single", "perf_tcg_tb_size": "2048"}},
		{name: "arm64 hvf unaffected", golden: "darwin-arm64-hvf-server", vars: map[string]string{"perf_tcg_thread": "single", "perf_tcg_tb_size": "2048"}},
	})
}

// macOS CI runs arm64 under TCG with a 512 MiB translation cache; a zero
// perf_tcg_tb_size keeps that, a positive one replaces it.
func TestUbuntuQemuPerfTcgTbSizeKeepsMacOSCIDefault(t *testing.T) {
	t.Parallel()
	requirePacker(t)

	cases := loadQemuArgvCases(t)
	tc := cases.find(t, "darwin-arm64-hvf-server")
	accel := func(inputs map[string]any) any {
		return inputs["qemuargs"].([]any)[0].([]any)[1]
	}
	for _, check := range []struct {
		tbSize string
		want   string
	}{
		{tbSize: "0", want: "tcg,thread=multi,tb-size=512"},
		{tbSize: "256", want: "tcg,thread=multi,tb-size=256"},
	} {
		got := mustEvalUbuntuQemuInputs(t, cases, tc, map[string]string{"is_ci": "true", "perf_tcg_tb_size": check.tbSize}, nil)
		if accel(got) != check.want {
			t.Errorf("perf_tcg_tb_size=%s on macOS CI: expected -accel %q, got %q", check.tbSize, check.want, accel(got))
		}
	}
}

func TestUbuntuQemuPerfTcgCpus(t *testing.T) {
	t.Parallel()

	tcgCpus := map[string]string{"perf_tcg_cpus": "8"}
	smp8 := "cpus=8,cores=8,sockets=1,threads=1"
	assertQemuSwitches(t, []qemuSwitchCase{
		{name: "amd64 tcg", golden: "linux-amd64-tcg-server", vars: tcgCpus, edits: []qemuInputsEdit{replaceQemuArg("-smp", goldenAmd64Smp, smp8)}},
		{name: "arm64 tcg", golden: "linux-arm64-tcg-server", vars: tcgCpus, edits: []qemuInputsEdit{replaceQemuArg("-smp", goldenAmd64Smp, smp8)}},
		{name: "amd64 kvm unaffected", golden: "linux-amd64-kvm-server", vars: tcgCpus},
		{name: "arm64 hvf unaffected", golden: "darwin-arm64-hvf-desktop", vars: tcgCpus},
	})
}

func TestUbuntuQemuPerfArm64MachineOptions(t *testing.T) {
	t.Parallel()

	options := map[string]string{"perf_arm64_machine_options": ",gic-version=3"}
	assertQemuSwitches(t, []qemuSwitchCase{
		{name: "linux default machine", golden: "linux-arm64-kvm-server", vars: options,
			edits: []qemuInputsEdit{replaceQemuArg("-machine", "virt,highmem=on", "virt,highmem=on,gic-version=3")}},
		{name: "macOS default machine", golden: "darwin-arm64-hvf-server", vars: options,
			edits: []qemuInputsEdit{replaceQemuArg("-machine", "virt-10.0,highmem=on", "virt-10.0,highmem=on,gic-version=3")}},
		// sailwright build sets the machine through PKR_VAR_arm64_machine; the options extend it.
		{name: "PKR_VAR_arm64_machine override", golden: "linux-arm64-tcg-server", vars: options,
			env:   map[string]string{"PKR_VAR_arm64_machine": "virt-9.2"},
			edits: []qemuInputsEdit{replaceQemuArg("-machine", "virt,highmem=on", "virt-9.2,gic-version=3")}},
		{name: "amd64 unaffected", golden: "linux-amd64-kvm-server", vars: options},
	})
}

func TestUbuntuQemuPerfArm64EfiFirmware(t *testing.T) {
	t.Parallel()

	codeDrive := "file=%s,if=pflash,unit=0,format=raw,readonly=on"
	assertQemuSwitches(t, []qemuSwitchCase{
		{name: "code", golden: "linux-arm64-kvm-server", vars: map[string]string{"perf_arm64_efi_code": "/firmware/code.fd"},
			edits: []qemuInputsEdit{
				setQemuSource("efi_firmware_code", "/firmware/code.fd"),
				replaceQemuArg("-drive", fmt.Sprintf(codeDrive, goldenArm64Code), fmt.Sprintf(codeDrive, "/firmware/code.fd")),
			}},
		// QEMU splits -drive options at commas; the plugin gets the path unchanged.
		{name: "code with comma", golden: "darwin-arm64-hvf-server", vars: map[string]string{"perf_arm64_efi_code": "/firmware/code,version.fd"},
			edits: []qemuInputsEdit{
				setQemuSource("efi_firmware_code", "/firmware/code,version.fd"),
				replaceQemuArg("-drive", fmt.Sprintf(codeDrive, goldenArm64Code), fmt.Sprintf(codeDrive, "/firmware/code,,version.fd")),
			}},
		{name: "vars with comma", golden: "linux-arm64-kvm-server", vars: map[string]string{"perf_arm64_efi_vars": "/firmware/vars,a.fd"},
			edits: []qemuInputsEdit{setQemuSource("efi_firmware_vars", "/firmware/vars,a.fd")}},
		{name: "vars", golden: "linux-arm64-tcg-desktop", vars: map[string]string{"perf_arm64_efi_vars": "/firmware/vars.fd"},
			edits: []qemuInputsEdit{setQemuSource("efi_firmware_vars", "/firmware/vars.fd")}},
		{name: "amd64 unaffected", golden: "linux-amd64-kvm-server", vars: map[string]string{"perf_arm64_efi_code": "/firmware/code.fd", "perf_arm64_efi_vars": "/firmware/vars.fd"}},
	})
}

func TestUbuntuQemuPerfExportMethod(t *testing.T) {
	t.Parallel()

	cp := `cp "/out"/linux-ubuntu-server-packer-* "/cache/ubuntu/qemu-ubuntu-server-packer-amd64.qcow2"`
	assertQemuSwitches(t, []qemuSwitchCase{
		{name: "cp", golden: "linux-amd64-kvm-server", vars: map[string]string{"perf_export_method": "cp"}},
		{name: "mv", golden: "linux-amd64-kvm-server", vars: map[string]string{"perf_export_method": "mv"},
			edits: []qemuInputsEdit{replaceExportCommand(cp, "mv"+strings.TrimPrefix(cp, "cp"))}},
		{name: "reflink", golden: "linux-amd64-kvm-server", vars: map[string]string{"perf_export_method": "reflink"},
			edits: []qemuInputsEdit{replaceExportCommand(cp, "cp --reflink=auto"+strings.TrimPrefix(cp, "cp"))}},
		{name: "arm64 unaffected", golden: "linux-arm64-kvm-server", vars: map[string]string{"perf_export_method": "mv"}},
	})
}

// Packer reads PKR_VAR_* from the environment; the wrappers rely on that.
func TestUbuntuQemuPerfSwitchesReadFromPkrVarEnvironment(t *testing.T) {
	t.Parallel()

	assertQemuSwitches(t, []qemuSwitchCase{
		{name: "PKR_VAR_perf_tcg_thread", golden: "linux-arm64-tcg-server", env: map[string]string{"PKR_VAR_perf_tcg_thread": "single"},
			edits: []qemuInputsEdit{replaceQemuArg("-accel", "tcg,thread=multi,tb-size=1024", "tcg,thread=single,tb-size=1024")}},
	})
}

// packer console does not run variable validation blocks and packer validate
// needs the QEMU plugin, so evaluate each perf_* validation condition directly.
func TestUbuntuQemuPerfSwitchesValidateValues(t *testing.T) {
	t.Parallel()
	requirePacker(t)

	template := readRepoFile(t, ubuntuQemuTemplatePath)
	cases := loadQemuArgvCases(t)
	tc := cases.find(t, "linux-amd64-tcg-server")
	checks := map[string]struct{ valid, invalid []string }{
		"perf_amd64_disk_interface":  {valid: []string{"ide", "virtio-scsi", "virtio"}, invalid: []string{"sata", ""}},
		"perf_disk_cache":            {valid: []string{"", "writeback", "writethrough", "none", "unsafe", "directsync"}, invalid: []string{"fast"}},
		"perf_disk_discard":          {valid: []string{"", "unmap", "ignore"}, invalid: []string{"on"}},
		"perf_disk_detect_zeroes":    {valid: []string{"", "off", "on", "unmap"}, invalid: []string{"yes"}},
		"perf_disk_aio":              {valid: []string{"", "threads", "native", "io_uring"}, invalid: []string{"posix"}},
		"perf_amd64_net_device":      {valid: []string{"e1000", "virtio-net", "virtio-net-pci"}, invalid: []string{"rtl8139"}},
		"perf_amd64_tcg_cpu_model":   {valid: []string{"Skylake-Client", "max"}, invalid: []string{""}},
		"perf_arm64_tcg_cpu_model":   {valid: []string{"max,sve=off,sme=off,pauth-impdef=on", "cortex-a72"}, invalid: []string{""}},
		"perf_tcg_thread":            {valid: []string{"multi", "single"}, invalid: []string{"dual"}},
		"perf_tcg_tb_size":           {valid: []string{"0", "512", "2048"}, invalid: []string{"-1", "1.5"}},
		"perf_tcg_cpus":              {valid: []string{"0", "1", "8"}, invalid: []string{"-2", "1.5"}},
		"perf_arm64_machine_options": {valid: []string{"", ",gic-version=3", ",gic-version=3,its=off"}, invalid: []string{"gic-version=3", ",", ",a,,b"}},
		"perf_export_method":         {valid: []string{"cp", "mv", "reflink"}, invalid: []string{"rsync"}},
	}
	declared := regexp.MustCompile(`(?m)^variable "(perf_[a-z0-9_]+)"`).FindAllStringSubmatch(template, -1)
	for _, match := range declared {
		name := match[1]
		if _, ok := checks[name]; !ok && name != "perf_arm64_efi_code" && name != "perf_arm64_efi_vars" {
			t.Errorf("perf switch %s has no validation check in this test", name)
		}
	}
	for name, check := range checks {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			block, ok := textBetween(template, "variable \""+name+"\" {\n", "\n}\n")
			if !ok {
				t.Fatalf("variable %s is not declared", name)
			}
			condition := regexp.MustCompile(`(?m)^\s*condition\s*=\s*(.+)$`).FindStringSubmatch(block)
			if condition == nil {
				t.Fatalf("variable %s has no validation condition", name)
			}
			for want, values := range map[string][]string{"true": check.valid, "false": check.invalid} {
				for _, value := range values {
					got, err := evalUbuntuQemuExpression(t, cases, tc, map[string]string{name: value}, nil, condition[1])
					if err != nil {
						t.Fatal(err)
					}
					if strings.TrimSpace(got) != want {
						t.Errorf("validation of %s=%q: expected %s, got %q", name, value, want, got)
					}
				}
			}
		})
	}
}

// The wrappers pass fixed -var flags; perf_* switches reach Packer only through
// PKR_VAR_perf_* in the environment, so the wrappers must neither set nor clear them.
func TestUbuntuQemuWrapperScriptsPassPerfSwitchesThrough(t *testing.T) {
	t.Parallel()

	forbidden := regexp.MustCompile(`(?m)-var[ =]+["']?perf_|PKR_VAR_perf_|env\s+-i\b|env\s+-u\b|\bunset\s+[^\n]*PKR_VAR|\bexport\s+-n\b`)
	for scriptPath, runsPacker := range map[string]bool{
		ubuntuQemuScriptPath:      true,
		ubuntuMacOSQemuScriptPath: true,
		// The Linux entry point execs linux-ubuntu-qemu.sh with the inherited environment.
		"build/packer/linux/ubuntu/linux-ubuntu-on-linux.sh": false,
	} {
		t.Run(filepath.Base(scriptPath), func(t *testing.T) {
			t.Parallel()

			got := readRepoFile(t, scriptPath)
			if match := forbidden.FindString(got); match != "" {
				t.Errorf("script %q must leave PKR_VAR_perf_* to Packer, found %q", scriptPath, match)
			}
			if runsPacker && !regexp.MustCompile(`(?m)^\s*packer build \\$`).MatchString(got) {
				t.Errorf("expected script %q to run packer build directly so it inherits the environment", scriptPath)
			}
		})
	}
}

// findQemuPluginDir returns a plugin directory holding only the QEMU plugin
// version the golden argv was captured with, or "" when it is not installed.
func findQemuPluginDir(t *testing.T) string {
	t.Helper()

	var roots []string
	if dir := os.Getenv("SAILWRIGHT_QEMU_ARGV_PLUGIN_DIR"); dir != "" {
		roots = append(roots, dir)
	}
	if dir := os.Getenv("PACKER_PLUGIN_PATH"); dir != "" {
		roots = append(roots, dir)
	}
	if home, err := os.UserHomeDir(); err == nil {
		roots = append(roots, filepath.Join(home, ".config", "packer", "plugins"), filepath.Join(home, ".packer.d", "plugins"))
	}
	for _, root := range roots {
		pluginDir := filepath.Join(root, "github.com", "hashicorp", "qemu")
		matches, _ := filepath.Glob(filepath.Join(pluginDir, "packer-plugin-qemu_"+qemuPluginGoldenVersion+"_*"))
		if len(matches) == 0 {
			continue
		}
		// Copy only the pinned version: Packer would pick a newer one from the same directory.
		isolated := filepath.Join(t.TempDir(), "plugins")
		target := filepath.Join(isolated, "github.com", "hashicorp", "qemu")
		if err := os.MkdirAll(target, 0o750); err != nil {
			t.Fatal(err)
		}
		for _, match := range matches {
			copyQemuPluginFile(t, match, filepath.Join(target, filepath.Base(match)))
		}
		return isolated
	}
	return ""
}

func copyQemuPluginFile(t *testing.T, from, to string) {
	t.Helper()

	info, err := os.Stat(from)
	if err != nil {
		t.Fatal(err)
	}
	// #nosec G304 -- plugin file found under a Packer plugin directory.
	source, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	// #nosec G304 -- target inside t.TempDir().
	target, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(target, source); err != nil {
		_ = target.Close()
		t.Fatal(err)
	}
	if err := target.Close(); err != nil {
		t.Fatal(err)
	}
}

// Layer 2: rerun the full plugin capture with a fake qemu-system-* and compare
// with the golden plugin argv. Opt-in, because it needs the QEMU plugin:
// SAILWRIGHT_QEMU_ARGV_PLUGIN=1 downloads the pinned plugin into a temporary
// directory; otherwise the test runs only when that version is already installed.
func TestQemuPluginArgvMatchesGolden(t *testing.T) {
	requirePacker(t)
	for _, tool := range []string{"python3", "qemu-img"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not on PATH; the plugin argv capture needs it", tool)
		}
	}
	args := []string{repoPath(t, qemuArgvFixtureDir+"/capture.py"), "plugin", "--check"}
	if pluginDir := findQemuPluginDir(t); pluginDir != "" {
		args = append(args, "--plugin-dir", pluginDir)
	} else if os.Getenv("SAILWRIGHT_QEMU_ARGV_PLUGIN") == "1" {
		args = append(args, "--install")
	} else {
		t.Skip("QEMU plugin " + qemuPluginGoldenVersion + " is not installed; set SAILWRIGHT_QEMU_ARGV_PLUGIN=1 to download it into a temporary directory")
	}

	// #nosec G204 -- fixed helper script from this repository.
	cmd := exec.Command("python3", args...)
	cmd.Dir = repoPath(t, ".")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("plugin argv differs from the golden files: %v\n%s", err, output)
	}
	t.Logf("%s", output)
}
