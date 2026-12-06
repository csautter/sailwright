package build

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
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
		{"seed content bypasses local", mutateUbuntuQemuTemplate(t, template,
			"cd_content = local.qemu_source.cd_content", `cd_content = {}`), "expected cd_content = local.qemu_source.cd_content"},
		{"extra seed file", mutateUbuntuQemuTemplate(t, template, anchor,
			anchor+"  cd_files = [\"extra-data\"]\n"), "not on the allow-list: cd_files"},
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

// copyCaptureHelper copies the fixture tree (capture.py, cases.json, shim and
// fixtures) and the template into a scratch checkout in t.TempDir(), so the
// helper's default root and fixtures are the copies. Tests never run the
// helper from the repository: a protection regression could write there.
func copyCaptureHelper(t *testing.T) string {
	t.Helper()

	root := t.TempDir()
	source := repoPath(t, qemuArgvFixtureDir)
	err := filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		target := filepath.Join(root, filepath.FromSlash(qemuArgvFixtureDir), rel)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o750)
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		// #nosec G304 -- file inside the committed fixture tree.
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, content, 0o600)
	})
	if err != nil {
		t.Fatalf("failed to copy the capture helper: %v", err)
	}
	writeTemplateInto(t, root, readRepoFile(t, ubuntuQemuTemplatePath))
	return root
}

// runCaptureHelper runs the copy of capture.py in root (from copyCaptureHelper)
// with root as working directory and returns its output.
func runCaptureHelper(t *testing.T, root string, args ...string) (string, error) {
	t.Helper()

	// #nosec G204 -- copied helper script from this repository with test-controlled arguments.
	cmd := exec.Command("python3", append([]string{filepath.Join(root, filepath.FromSlash(qemuArgvFixtureDir), "capture.py")}, args...)...)
	cmd.Dir = root
	output, err := cmd.CombinedOutput()
	return string(output), err
}

// treeDigest returns the SHA-256 of every file below dir by relative path.
func treeDigest(t *testing.T, dir string) map[string]string {
	t.Helper()

	digests := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		// #nosec G304 -- file below a test-controlled directory.
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(content)
		digests[filepath.ToSlash(rel)] = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		t.Fatalf("failed to digest %s: %v", dir, err)
	}
	return digests
}

// assertTreeUnchanged reports files below dir that were added, removed or
// changed since before was taken.
func assertTreeUnchanged(t *testing.T, what, dir string, before map[string]string) {
	t.Helper()

	after := treeDigest(t, dir)
	for path, digest := range before {
		if after[path] != digest {
			t.Errorf("%s: %s changed or was removed", what, path)
		}
	}
	for path := range after {
		if _, ok := before[path]; !ok {
			t.Errorf("%s: %s was added", what, path)
		}
	}
}

// guardCheckoutFixtures fails the test if the checkout's fixture tree differs
// when the test ends; the tests only work on copies.
func guardCheckoutFixtures(t *testing.T) {
	t.Helper()

	dir := repoPath(t, qemuArgvFixtureDir)
	before := treeDigest(t, dir)
	t.Cleanup(func() { assertTreeUnchanged(t, "checkout fixtures", dir, before) })
}

// writeTemplateRoot writes a template into a scratch checkout at the path
// cases.json expects, as the review reproduction does with an archive.
func writeTemplateRoot(t *testing.T, template string) string {
	t.Helper()

	root := t.TempDir()
	writeTemplateInto(t, root, template)
	return root
}

func writeTemplateInto(t *testing.T, root, template string) {
	t.Helper()

	path := filepath.Join(root, filepath.FromSlash(ubuntuQemuTemplatePath))
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(template), 0o600); err != nil {
		t.Fatal(err)
	}
	copyUbuntuQemuSeedAssets(t, root)
}

// A communicator other than SSH makes the plugin render {{ .SSHHostPort }} as
// 0; the offline inputs must no longer match the golden files.
func TestUbuntuQemuInputsCheckRejectsCommunicatorChange(t *testing.T) {
	t.Parallel()
	requireCaptureHelper(t)
	guardCheckoutFixtures(t)

	helper := copyCaptureHelper(t)
	template := readRepoFile(t, ubuntuQemuTemplatePath)
	if output, err := runCaptureHelper(t, helper, "inputs", "--root", writeTemplateRoot(t, template), "--case", "linux-amd64-tcg-server", "--check"); err != nil {
		t.Fatalf("expected the unmodified template copy to match: %v\n%s", err, output)
	}
	changed := mutateUbuntuQemuTemplate(t, template, "communicator = \"ssh\"\n", "communicator = \"none\"\n")
	output, err := runCaptureHelper(t, helper, "inputs", "--root", writeTemplateRoot(t, changed), "--case", "linux-amd64-tcg-server", "--check")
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
// committed fixtures; only a legacy regeneration may. Runs against a copy of the
// helper and fixtures and checks the copy for writes.
func TestQemuArgvCaptureLeavesGoldenFixturesReadOnly(t *testing.T) {
	t.Parallel()
	requireCaptureHelper(t)
	guardCheckoutFixtures(t)

	helper := copyCaptureHelper(t)
	fixtures := filepath.Join(helper, filepath.FromSlash(qemuArgvFixtureDir))
	before := treeDigest(t, fixtures)
	output, err := runCaptureHelper(t, helper, "inputs", "--case", "linux-amd64-kvm-server")
	if err != nil || !strings.Contains(output, "OK: linux-amd64-kvm-server") || strings.Contains(output, "wrote") {
		t.Errorf("expected a default capture to compare with the fixtures, got %v\n%s", err, output)
	}
	assertTreeUnchanged(t, "default capture", fixtures, before)

	for name, args := range map[string][]string{
		"current expression":   {"inputs", "--regenerate-golden", "--case", "linux-amd64-kvm-server"},
		"repository root":      {"inputs", "--regenerate-golden", "--expression", "legacy", "--case", "linux-amd64-kvm-server"},
		"plugin from checkout": {"plugin", "--regenerate-golden", "--install", "--case", "linux-amd64-kvm-server"},
		"out is the fixtures":  {"inputs", "--out", filepath.Join(fixtures, "inputs"), "--case", "linux-amd64-kvm-server"},
		"out inside fixtures":  {"inputs", "--out", filepath.Join(fixtures, "scratch"), "--case", "linux-amd64-kvm-server"},
		"var without out":      {"inputs", "--var", "perf_tcg_thread=single", "--case", "linux-amd64-kvm-server"},
	} {
		output, err := runCaptureHelper(t, helper, args...)
		if err == nil || strings.Contains(output, "wrote") {
			t.Errorf("%s: expected capture.py to refuse, got %v\n%s", name, err, output)
		}
		assertTreeUnchanged(t, name, fixtures, before)
	}

	scratch := t.TempDir()
	if output, err := runCaptureHelper(t, helper, "inputs", "--out", scratch, "--case", "linux-amd64-kvm-server"); err != nil {
		t.Fatalf("expected a capture into a scratch directory to succeed: %v\n%s", err, output)
	}
	// #nosec G304 -- file inside t.TempDir().
	written, err := os.ReadFile(filepath.Join(scratch, "linux-amd64-kvm-server.json"))
	want := readRepoFile(t, qemuArgvFixtureDir+"/inputs/linux-amd64-kvm-server.json")
	if err != nil || string(written) != want {
		t.Errorf("expected the scratch capture to equal the fixture, got %v\n%s", err, written)
	}
	assertTreeUnchanged(t, "scratch capture", fixtures, before)
}

// --regenerate-golden accepts only the pre-switch template (by SHA-256, see
// capture.py) and refuses anything else before it writes a fixture byte.
func TestQemuArgvRegenerationRejectsNonBaselineTemplate(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not on PATH; the capture helper needs it")
	}

	guardCheckoutFixtures(t)

	helper := copyCaptureHelper(t)
	fixtures := filepath.Join(helper, filepath.FromSlash(qemuArgvFixtureDir))
	before := treeDigest(t, fixtures)
	for _, layer := range []string{"inputs", "plugin"} {
		matches, err := filepath.Glob(filepath.Join(fixtures, layer, "*.json"))
		if err != nil || len(matches) == 0 {
			t.Fatalf("no copied %s fixtures: %v", layer, err)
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
			output, err := runCaptureHelper(t, helper, args...)
			if err == nil || !strings.Contains(output, "not the pre-switch baseline") || strings.Contains(output, "wrote") {
				t.Errorf("%s, %s layer: expected --regenerate-golden to refuse the template, got %v\n%s", name, layer, err, output)
			}
		}
	}

	assertTreeUnchanged(t, "refused regeneration", fixtures, before)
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
