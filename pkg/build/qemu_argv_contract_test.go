package build

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Tests that the golden argv contract itself catches regressions: the source
// block guard, the capture helper's port check and its read-only default.

func mutateUbuntuQemuTemplate(t *testing.T, template, from, to string) string {
	t.Helper()

	if strings.Count(template, from) != 1 {
		t.Fatalf("expected exactly one %q in the template", from)
	}
	return strings.Replace(template, from, to, 1)
}

func TestUbuntuQemuSourceBlockGuardRejectsArgvBypasses(t *testing.T) {
	t.Parallel()

	template := readRepoFile(t, ubuntuQemuTemplatePath)
	if problems := qemuTemplateShapeProblems(template); len(problems) != 0 {
		t.Fatalf("unexpected problems in the unmodified template: %v", problems)
	}
	anchor := "  vnc_password     = \"packer\"\n"
	sources := "  sources = [\"source.qemu.ubuntu\"]\n"
	qemuargs := "  qemuargs         = local.qemu_args[var.arch]\n"
	for _, tc := range []struct {
		name, mutated, want string
	}{
		// Round 1.
		{"communicator literal", mutateUbuntuQemuTemplate(t, template,
			"communicator = local.qemu_argv_templating.communicator", `communicator = "none"`), "attribute communicator must keep its evaluated local"},
		{"deeper indented attribute", mutateUbuntuQemuTemplate(t, template, anchor, anchor+"      machine_type = \"pc\"\n"), "not on the allow-list: machine_type"},
		{"tab indented attribute", mutateUbuntuQemuTemplate(t, template, anchor, anchor+"\tskip_nat_mapping = true\n"), "not on the allow-list: skip_nat_mapping"},
		{"unindented attribute", mutateUbuntuQemuTemplate(t, template, anchor, anchor+"net_bridge = \"br0\"\n"), "not on the allow-list: net_bridge"},
		{"multi-line attribute", mutateUbuntuQemuTemplate(t, template, anchor,
			anchor+"    ssh_host_port_min = (\n      2222\n    )\n"), "not on the allow-list: ssh_host_port_min"},
		{"nested block", mutateUbuntuQemuTemplate(t, template, anchor, anchor+"  extra {\n    x = 1\n  }\n"), "unexpected nested block extra"},
		{"source attribute literal", mutateUbuntuQemuTemplate(t, template,
			"net_device         = local.qemu_source.net_device", `net_device = "virtio-net"`), "expected net_device = local.qemu_source.net_device"},
		{"source attribute from another local", mutateUbuntuQemuTemplate(t, template,
			"net_device         = local.qemu_source.net_device", `net_device = local.qemu_source.display`), "expected net_device = local.qemu_source.net_device"},
		{"source attribute in parentheses", mutateUbuntuQemuTemplate(t, template,
			"net_device         = local.qemu_source.net_device", `net_device = (local.qemu_source.net_device)`), "expected net_device = local.qemu_source.net_device"},
		{"qemuargs for another architecture", mutateUbuntuQemuTemplate(t, template, qemuargs,
			"  qemuargs = local.qemu_args[\"amd64\"]\n"), "attribute qemuargs must keep its evaluated local"},
		// Round 2: a build-level source block adds fields to the bound source.
		{"build-level source block", mutateUbuntuQemuTemplate(t, template, sources,
			"  source \"source.qemu.ubuntu\" {\n    vga = \"qxl\"\n  }\n"), "exactly one source block"},
		{"build-level source block next to sources", mutateUbuntuQemuTemplate(t, template, sources,
			sources+"source \"source.qemu.ubuntu\" {\n        vga = \"qxl\"\n}\n"), "exactly one source block"},
		{"single-line build-level source block", mutateUbuntuQemuTemplate(t, template, sources,
			sources+"\t\tsource \"source.qemu.ubuntu\" { vga = \"qxl\" }\n"), "exactly one source block"},
		{"dynamic build-level source block", mutateUbuntuQemuTemplate(t, template, sources,
			sources+"  dynamic \"source\" {\n    for_each = [1]\n    content {\n      vga = \"qxl\"\n    }\n  }\n"), "exactly one source block"},
		{"source block nested in a provisioner", mutateUbuntuQemuTemplate(t, template, "    pause_before = \"5s\"\n",
			"    pause_before = \"5s\"\n    source \"source.qemu.ubuntu\" {\n      vga = \"qxl\"\n    }\n"), "exactly one source block"},
		{"second source", mutateUbuntuQemuTemplate(t, template, "\nbuild {\n",
			"\nsource \"qemu\" \"other\" {\n  vga = \"qxl\"\n}\n\nbuild {\n"), "exactly one source block"},
		{"extra sources entry", mutateUbuntuQemuTemplate(t, template, sources,
			"  sources = [\"source.qemu.ubuntu\", \"source.qemu.other\"]\n"), "sources = [\"source.qemu.ubuntu\"] exactly"},
		{"sources from an expression", mutateUbuntuQemuTemplate(t, template, sources,
			"  sources = [\"source.qemu.${\"ubuntu\"}\"]\n"), "sources = [\"source.qemu.ubuntu\"] exactly"},
		{"second sources declaration", mutateUbuntuQemuTemplate(t, template, "    pause_before = \"5s\"\n",
			"    pause_before = \"5s\"\n    sources      = [\"source.qemu.ubuntu\"]\n"), "exactly one sources declaration, found 2"},
		{"second build block", template + "\nbuild {\n  name = \"other\"\n}\n", "exactly one top-level build block, found 2"},
		{"build block name", mutateUbuntuQemuTemplate(t, template, sources, sources+"  name = \"other\"\n"), "build block attribute name"},
		{"build-level hcp registry block", mutateUbuntuQemuTemplate(t, template, sources, sources+"  hcp_packer_registry {\n  }\n"), "build block child hcp_packer_registry"},
		{"export post-processor", mutateUbuntuQemuTemplate(t, template, "    inline = local.qcow2_export_commands\n",
			"    inline = [\"true\"]\n"), "export post-processor"},
		{"unknown top-level block", template + "\ndata \"null\" \"x\" {\n}\n", "top-level block data"},
		// Unknown attributes fail by name, whatever their value.
		{"unknown attribute", mutateUbuntuQemuTemplate(t, template, anchor, anchor+"  vga = \"qxl\"\n"), "not on the allow-list: vga"},
		{"unknown attribute from qemu_source", mutateUbuntuQemuTemplate(t, template, anchor,
			anchor+"  machine_type = local.qemu_source.machine_type\n"), "not on the allow-list: machine_type"},
		{"missing attribute", mutateUbuntuQemuTemplate(t, template, "  headless           = local.qemu_source.headless\n", ""), "to set headless"},
		{"attribute set twice", mutateUbuntuQemuTemplate(t, template, anchor, anchor+"  vnc_password = \"other\"\n"), "failed to parse"},
		{"unparsable template", template + "\nbuild {\n", "failed to parse"},
		// Round 3: comments hide blocks and attributes from a text scan.
		{"comment in build-level source label", mutateUbuntuQemuTemplate(t, template, sources,
			sources+"\n  source /* additional display build */ \"source.qemu.ubuntu\" {\n    name = \"qxl\"\n    vga  = \"qxl\"\n  }\n"), "exactly one source block"},
		{"closing brace in a block comment", mutateUbuntuQemuTemplate(t,
			mutateUbuntuQemuTemplate(t, template, "  shutdown_command = ", qemuargs+"  shutdown_command = "),
			"now'\"\n"+qemuargs+"}\n", "now'\" /* Display settings\n}\n*/\n  vga = \"qxl\"\n}\n"), "not on the allow-list: vga"},
		{"attribute after a line comment brace", mutateUbuntuQemuTemplate(t, template, anchor, anchor+"  # }\n  vga = \"qxl\"\n"), "not on the allow-list: vga"},
	} {
		problems := strings.Join(qemuTemplateShapeProblems(tc.mutated), "\n")
		if !strings.Contains(problems, tc.want) {
			t.Errorf("%s: expected the guard to reject the template with %q, got %q", tc.name, tc.want, problems)
		}
	}
}

func requireCaptureHelper(t *testing.T) {
	t.Helper()

	requirePacker(t)
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not on PATH; the capture helper needs it")
	}
}

// runCaptureHelper runs capture.py from the repository and returns its output.
func runCaptureHelper(t *testing.T, args ...string) (string, error) {
	t.Helper()

	// #nosec G204 -- fixed helper script from this repository with test-controlled arguments.
	cmd := exec.Command("python3", append([]string{repoPath(t, qemuArgvFixtureDir+"/capture.py")}, args...)...)
	cmd.Dir = repoPath(t, ".")
	output, err := cmd.CombinedOutput()
	return string(output), err
}

// writeTemplateRoot writes a template into a scratch checkout at the path
// cases.json expects, as the review reproduction does with an archive.
func writeTemplateRoot(t *testing.T, template string) string {
	t.Helper()

	root := t.TempDir()
	path := filepath.Join(root, filepath.FromSlash(ubuntuQemuTemplatePath))
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(template), 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

// A communicator other than SSH makes the plugin render {{ .SSHHostPort }} as
// 0; the offline inputs must no longer match the golden files.
func TestUbuntuQemuInputsCheckRejectsCommunicatorChange(t *testing.T) {
	t.Parallel()
	requireCaptureHelper(t)

	template := readRepoFile(t, ubuntuQemuTemplatePath)
	if output, err := runCaptureHelper(t, "inputs", "--root", writeTemplateRoot(t, template), "--case", "linux-amd64-tcg-server", "--check"); err != nil {
		t.Fatalf("expected the unmodified template copy to match: %v\n%s", err, output)
	}
	changed := mutateUbuntuQemuTemplate(t, template, "communicator = \"ssh\"\n", "communicator = \"none\"\n")
	output, err := runCaptureHelper(t, "inputs", "--root", writeTemplateRoot(t, changed), "--case", "linux-amd64-tcg-server", "--check")
	if err == nil || !strings.Contains(output, `"argv_templating":{"communicator":"none"}`) {
		t.Errorf("expected the inputs check to fail on communicator none, got %v\n%s", err, output)
	}
}

// The plugin argv normalization must reject the port 0 a disabled
// communicator renders, and any other port outside 1..65535.
func TestQemuArgvNormalizationRejectsInvalidForwardedPort(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not on PATH; the capture helper needs it")
	}

	script := `
import sys
sys.dont_write_bytecode = True
sys.path.insert(0, sys.argv[1])
import capture
for port, valid in (('2222', True), ('65535', True), ('0', False), ('65536', False)):
    args = ['-netdev', 'user,id=user.0,hostfwd=tcp:127.0.0.1:' + port + '-:22']
    try:
        normalized = capture.normalize_argv(args, '/scratch')
    except AssertionError as error:
        if valid:
            sys.exit(f'port {port}: unexpected {error}')
        continue
    if not valid:
        sys.exit(f'port {port}: normalized to {normalized!r}')
    if '<SSH_PORT>' not in normalized:
        sys.exit(f'port {port}: not normalized: {normalized!r}')
`
	// #nosec G204 -- fixed inline script with the fixture directory as argument.
	cmd := exec.Command("python3", "-I", "-c", script, repoPath(t, qemuArgvFixtureDir))
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("forwarded port validation: %v\n%s", err, output)
	}
}

// Captures of the current template compare by default and never write the
// committed fixtures; only a legacy regeneration may.
func TestQemuArgvCaptureLeavesGoldenFixturesReadOnly(t *testing.T) {
	t.Parallel()
	requireCaptureHelper(t)

	fixture := qemuArgvFixtureDir + "/inputs/linux-amd64-kvm-server.json"
	before := readRepoFile(t, fixture)
	output, err := runCaptureHelper(t, "inputs", "--case", "linux-amd64-kvm-server")
	if err != nil || !strings.Contains(output, "OK: linux-amd64-kvm-server") || strings.Contains(output, "wrote") {
		t.Errorf("expected a default capture to compare with the fixtures, got %v\n%s", err, output)
	}
	if readRepoFile(t, fixture) != before {
		t.Fatalf("a default capture changed %s", fixture)
	}

	insideFixtures := repoPath(t, qemuArgvFixtureDir) + "/scratch"
	// A regression would write here; never leave it in the checkout.
	t.Cleanup(func() { _ = os.RemoveAll(insideFixtures) })
	for name, args := range map[string][]string{
		"current expression":   {"inputs", "--regenerate-golden", "--case", "linux-amd64-kvm-server"},
		"repository root":      {"inputs", "--regenerate-golden", "--expression", "legacy", "--case", "linux-amd64-kvm-server"},
		"plugin from checkout": {"plugin", "--regenerate-golden", "--install", "--case", "linux-amd64-kvm-server"},
		"out is the fixtures":  {"inputs", "--out", repoPath(t, qemuArgvFixtureDir+"/inputs"), "--case", "linux-amd64-kvm-server"},
		"out inside fixtures":  {"inputs", "--out", insideFixtures, "--case", "linux-amd64-kvm-server"},
		"var without out":      {"inputs", "--var", "perf_tcg_thread=single", "--case", "linux-amd64-kvm-server"},
	} {
		output, err := runCaptureHelper(t, args...)
		if err == nil || strings.Contains(output, "wrote") {
			t.Errorf("%s: expected capture.py to refuse, got %v\n%s", name, err, output)
		}
	}
	if readRepoFile(t, fixture) != before {
		t.Fatalf("a refused capture changed %s", fixture)
	}

	scratch := t.TempDir()
	if output, err := runCaptureHelper(t, "inputs", "--out", scratch, "--case", "linux-amd64-kvm-server"); err != nil {
		t.Fatalf("expected a capture into a scratch directory to succeed: %v\n%s", err, output)
	}
	// #nosec G304 -- file inside t.TempDir().
	written, err := os.ReadFile(filepath.Join(scratch, "linux-amd64-kvm-server.json"))
	if err != nil || string(written) != before {
		t.Errorf("expected the scratch capture to equal the fixture, got %v\n%s", err, written)
	}
}

// --regenerate-golden accepts only the pre-switch template (by SHA-256, see
// capture.py) and refuses anything else before it writes a fixture byte.
func TestQemuArgvRegenerationRejectsNonBaselineTemplate(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not on PATH; the capture helper needs it")
	}

	fixtures := map[string]string{}
	for _, layer := range []string{"inputs", "plugin"} {
		matches, err := filepath.Glob(repoPath(t, qemuArgvFixtureDir+"/"+layer+"/*.json"))
		if err != nil || len(matches) == 0 {
			t.Fatalf("no %s fixtures: %v", layer, err)
		}
		for _, path := range matches {
			// #nosec G304 -- committed fixture file.
			content, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			fixtures[path] = string(content)
		}
	}

	// The current template, and one with a single argv change as in the review reproduction.
	template := readRepoFile(t, ubuntuQemuTemplatePath)
	roots := map[string]string{
		"current template":  writeTemplateRoot(t, template),
		"modified template": writeTemplateRoot(t, mutateUbuntuQemuTemplate(t, template, "hpet=off", "hpet=on")),
		"missing template":  t.TempDir(),
	}
	for name, root := range roots {
		for layer, args := range map[string][]string{
			"inputs": {"inputs", "--root", root, "--expression", "legacy", "--regenerate-golden"},
			"plugin": {"plugin", "--root", root, "--plugin-dir", t.TempDir(), "--regenerate-golden"},
		} {
			output, err := runCaptureHelper(t, args...)
			if err == nil || !strings.Contains(output, "not the pre-switch baseline") || strings.Contains(output, "wrote") {
				t.Errorf("%s, %s layer: expected --regenerate-golden to refuse the template, got %v\n%s", name, layer, err, output)
			}
		}
	}

	for path, before := range fixtures {
		// #nosec G304 -- committed fixture file.
		after, err := os.ReadFile(path)
		if err != nil || string(after) != before {
			t.Errorf("a refused regeneration changed %s: %v", path, err)
		}
	}
}

// The digest capture.py accepts must be the template at c3c72fc. Needs the
// commit in the local history (skipped in shallow clones).
func TestQemuArgvBaselineDigestMatchesBaselineCommit(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not on PATH; the capture helper needs it")
	}
	// #nosec G204 -- fixed git command.
	cmd := exec.Command("git", "show", "c3c72fc:"+ubuntuQemuTemplatePath)
	cmd.Dir = repoPath(t, ".")
	baseline, err := cmd.Output()
	if err != nil {
		t.Skipf("commit c3c72fc is not available: %v", err)
	}
	root := writeTemplateRoot(t, string(baseline))
	script := `
import sys
from pathlib import Path
sys.dont_write_bytecode = True
sys.path.insert(0, sys.argv[1])
import capture
digest = capture.template_digest(Path(sys.argv[2]))
if digest != capture.BASELINE_TEMPLATE_SHA256:
    sys.exit(f'baseline template digest {digest} != {capture.BASELINE_TEMPLATE_SHA256}')
`
	// #nosec G204 -- fixed inline script with test-controlled arguments.
	check := exec.Command("python3", "-I", "-c", script, repoPath(t, qemuArgvFixtureDir), root)
	if output, err := check.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	if !strings.Contains(readRepoFile(t, qemuArgvFixtureDir+"/README.md"), "b5a20b4473c111c76ffc1a25dc41ad83e4db68b3761472d0ad98906bfa2e4b90") {
		t.Error("the README must record the baseline template SHA-256")
	}
}
