# Golden QEMU argv for the Ubuntu QEMU template

Fixtures for `build/packer/linux/ubuntu/linux-ubuntu-qemu.pkr.hcl`, captured
from the template at commit `c3c72fc`, before any VM performance switch
existed. With every `perf_*` variable at its default the template must still
produce exactly these bytes. Never regenerate them from a newer template to
make a test pass.

`cases.json` holds the matrix (amd64/arm64 x KVM or HVF/TCG x server/desktop,
for `host_os=linux` and `host_os=darwin`) and the fixed placeholder inputs.
TCG cases use a foreign `host_arch`.

| Directory | Layer | Content |
|-----------|-------|---------|
| `inputs/` | 1, offline | `packer console` output: `qemuargs`, every `source "qemu"` attribute the plugin turns into argv (plugin defaults where the template sets none), and the QCOW2 export commands. |
| `plugin/` | 2, plugin | Complete argv the QEMU plugin v1.1.8 passes to `qemu-system-*`, recorded by `qemu-shim.py`, with scratch paths removed, the SSH port and Packer temp names replaced by placeholders and options sorted (repeated options keep their order). |

## Regenerating from `c3c72fc`

```bash
tmp=$(mktemp -d)
git archive c3c72fc build/packer/linux/ubuntu | tar -x -C "$tmp"
python3 pkg/build/testdata/qemu-argv/capture.py inputs --root "$tmp" --expression legacy --regenerate-golden
python3 pkg/build/testdata/qemu-argv/capture.py plugin --root "$tmp" --install --regenerate-golden
rm -rf "$tmp"
```

`--install` downloads the pinned QEMU plugin into a temporary directory;
`--plugin-dir DIR` uses an existing plugin directory instead. Layer 2 never
starts QEMU: a fake `qemu-system-*` records its argv and blocks until the
helper stops Packer. Real `qemu-img` creates a sparse scratch disk inside a
temporary directory that is removed afterwards.

Only `--regenerate-golden` writes the committed fixtures, and it refuses the
current expression, this checkout as `--root`, `--out`, `--check` and `--var`.
Before writing either layer it checks that the template in `--root` is the
pre-switch baseline: its SHA-256 must be
`b5a20b4473c111c76ffc1a25dc41ad83e4db68b3761472d0ad98906bfa2e4b90`
(`BASELINE_TEMPLATE_SHA256` in `capture.py`, the template at `c3c72fc`).
Any other template exits non-zero without touching a fixture.
Without it and without `--out`, every run compares with the committed
fixtures and writes nothing.

## Checking the current template

The template routes its plugin attributes through `local.qemu_source` and its
export commands through `local.qcow2_export_commands`; `--expression current`
(the default) evaluates those, `--expression legacy` the copies of the
expressions used at `c3c72fc`. Source attributes the plugin uses to template
the argv, such as the communicator behind `{{ .SSHHostPort }}`, live in
`local.qemu_argv_templating`; the current expression adds them to its output
only when they differ from the captured baseline, so any change breaks the
comparison. Layer 2 also rejects a forwarded SSH port outside 1-65535 (the
plugin renders 0 without an SSH communicator) before replacing it with
`<SSH_PORT>`.

Layer 1 records the seed's logical `cd_files` entries in the baseline format.
The source binding guard checks the current `cd_content` attribute. The
user-data tests compare both architectures with the original seed bytes.
With `xorriso` available, the plugin test extracts the actual amd64 CD and
verifies both files while comparing the full drive argv with the baseline.

```bash
# Layer 1, also run by go test (skips when packer is not on PATH, fails
# instead with SAILWRIGHT_REQUIRE_PACKER=1 as in the unit test CI job)
go test ./pkg/build -count=1 -run 'TestUbuntuQemuTemplateInputsMatchGolden|TestUbuntuQemuPerf'
python3 pkg/build/testdata/qemu-argv/capture.py inputs

# Layer 2, opt-in: downloads the pinned plugin into a temporary directory
SAILWRIGHT_QEMU_ARGV_PLUGIN=1 go test ./pkg/build -count=1 -run TestQemuPluginArgvMatchesGolden
```

Without `SAILWRIGHT_QEMU_ARGV_PLUGIN=1` the Layer 2 test runs only when QEMU
plugin v1.1.8 is already installed (`SAILWRIGHT_QEMU_ARGV_PLUGIN_DIR`,
`PACKER_PLUGIN_PATH` or the default Packer plugin directories) and never
downloads anything. To inspect a switch, write to a scratch directory:
`capture.py plugin --install --out "$(mktemp -d)" --var perf_tcg_thread=single`.

## Linux build defaults

`linux-defaults/` records what the Linux QEMU Ubuntu build defaults of
`sailwright build` render: server from the cloud image and desktop from the
installer, each for amd64 and arm64. Each file holds the resolved install
source, the `PKR_VAR_perf_*` environment the resolver sets and the
`packer console` rendering of the template with that environment (the
cloud image rendering leaves out the random `meta_data` instance ID). These
fixtures follow the defaults: `TestLinuxQemuUbuntuDefaultsMatchGolden`
compares them, and after an intended change to the defaults they are
regenerated with

```bash
SAILWRIGHT_UPDATE_DEFAULTS_GOLDEN=1 go test ./pkg/build -run '^TestLinuxQemuUbuntuDefaultsMatchGolden$' -count=1
```

For the cloud image desktop fixtures, capture and comparison verify that SSH
forwarding and VNC bind to IPv4 loopback, then record `${IPV4_LOOPBACK}` at those
two positions.

The fixtures above stay unchanged; see
[ADR 0011](../../../../docs/adr/0011-linux-qemu-ubuntu-build-defaults.md).
