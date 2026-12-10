# Study: QEMU Linux build

**Question:** how long does each phase of the Ubuntu QEMU Packer build take
on Linux hosts, and which performance switches shorten it without changing
the image?

- Adapter: `packer_qemu_ubuntu`
  ([`scripts/bench/adapters/packer_qemu_ubuntu.py`](../../../scripts/bench/adapters/packer_qemu_ubuntu.py))
- Build: [`linux-ubuntu-qemu.sh`](../../../build/packer/linux/ubuntu/linux-ubuntu-qemu.sh)
  with [`linux-ubuntu-qemu.pkr.hcl`](../../../build/packer/linux/ubuntu/linux-ubuntu-qemu.pkr.hcl)
- Switches: the template's `perf_*` variables, described in
  [QEMU performance switches](../../../build/packer/linux/ubuntu/README.md#qemu-performance-switches)

## Method

Each run is one complete `packer build` through the Linux wrapper, started
from a clean output directory, with the ISO and Packer plugins already in
the cache (downloads are not measured). The harness:

- runs the wrapper with `--headless`, `--build-output-dir` and
  `--artifact-output-path` inside the run directory under
  `$SAILWRIGHT_BENCH_DIR`, so every run builds a fresh image that the
  harness deletes after measuring it;
- always sets `PKR_VAR_perf_validate=true` (guest validation checks) and
  `DEV_ALCHEMY_PACKER_MACHINE_READABLE=1`, the wrapper's opt-in for
  `packer build -machine-readable`, whose lines carry a Unix timestamp;
- removes inherited `PKR_VAR_perf_*` and
  `DEV_ALCHEMY_QEMU_FORCE_SOFTWARE_EMULATION` variables, so the shell
  environment cannot change a variant;
- captures the wrapper's stdout and stderr (including its `set -x` trace) as
  the raw log and parses phases and checks from it;
- stops the wrapper's process group after 8 hours
  (`SAILWRIGHT_BENCH_PACKER_TIMEOUT_S` overrides it) and records exit code 124,
  and also when the benchmark is interrupted (Ctrl-C), keeping the raw log;
- removes inherited `PKR_VAR_perf_*` and
  `DEV_ALCHEMY_QEMU_FORCE_SOFTWARE_EMULATION` variables, so the shell cannot
  change a variant. The dry run prints the same removals (`env -u`) and
  assignments, so a copied command runs the same variant;
- makes the run directory absolute in the caller's working directory, so a
  relative `SAILWRIGHT_BENCH_DIR` or `--bench-dir` works from any directory.
  For amd64, the absolute path must omit dollar signs, backticks, double
  quotes and backslashes because the Packer export script interprets them.
  The adapter checks this during preview and before launching the wrapper.

Variants run in a seeded, shuffled order so drift (thermal state, page
cache, background load) does not line up with one variant.

### Switches

| Matrix switch | Passed as |
|---------------|-----------|
| `arch` (`amd64`, `arm64`; required) | `--arch` |
| `ubuntu_type` (`server`, `desktop`; default `server`) | `--ubuntu-type` |
| `install_source` (`installer`, `cloudimg`; default `installer`) | `--install-source installer` or `--install-source cloudimg`, passed explicitly for every run. `cloudimg` supports server and desktop and rejects the installer-only switches `perf_amd64_disk_interface`, `perf_export_method`, `perf_minimal_source`, `perf_autoinstall_virtual_kernel`, `perf_keep_installer_kernel` and `perf_skip_optional_software`. Every result row records the source |
| `accelerator` (`kvm`, `tcg`, `auto`; default `auto`) | `tcg`: `DEV_ALCHEMY_QEMU_FORCE_SOFTWARE_EMULATION=1`. `kvm` and `tcg` are also the expected accelerator: a run on another one is invalid |
| `cpus`, `memory` (whole numbers) | `--cpus`, `--memory` |
| `apt_proxy` (`off`, `cold`, `warm`; default `off`) | Starts a benchmark-owned apt-cacher-ng for `cold` and `warm` and sets `PKR_VAR_perf_apt_proxy=http://10.0.2.2:3142` |
| `perf_<name>` (the template's variables; booleans as JSON `true`/`false`) | `PKR_VAR_perf_<name>` |
| `perf_cloudimg_upgrade` (`batch`, `unattended`, `off`; cloud image only, default `batch`) | `PKR_VAR_perf_cloudimg_upgrade`, always set for cloud image runs |

The adapter manages `perf_validate` and `perf_apt_proxy`. It validates the
matrix's switches before launching each variant.

### D1 guest trim variant

Set these entries in the variant's `switches` alongside the target arch and
install source:

```json
{
  "perf_fstrim": true,
  "perf_disk_discard": "unmap",
  "perf_disk_detect_zeroes": "unmap"
}
```

D1 runs `fstrim -av` in the guest after validation and before shutdown. The
trim is included in `total` and appears under `other` on the phase chart.

### Measuring apt caching

Install apt-cacher-ng on the host or in the container where QEMU runs. Stop any
packaged or system apt-cacher-ng service before running a proxy benchmark.
The harness starts its own instance on loopback port 3142.

Set `"apt_proxy": "cold"` or `"apt_proxy": "warm"` in the variant's
`switches`. Each repetition starts with its own empty cache in the benchmark
run directory. In warm mode, the harness fills that cache with one unmeasured
build of the same variant, removes the warm-up image, then measures a fresh
build. The warm-up has its own local log. If it exits unsuccessfully, that
repetition reports an invalid result and skips the measured build. The
harness stops the daemon after each repetition. A cold or warm run is valid
only if apt-cacher-ng's transfer log records requests during the measured
build; requests made by the warm-up do not count.

The warm-up build also warms the host page cache and any host-side dependency
or ISO caches, which can contribute to the measured difference between warm
and cold runs.

`--dry-run` shows the mode and any warm-up build. Each result row includes
the mode in `apt_proxy`.

### Host matrix

| Host | Guest | Accelerator | Variants |
|------|-------|-------------|----------|
| Linux amd64 with `/dev/kvm` (host or devcontainer) | amd64 server, amd64 desktop | KVM | baseline, later ablations |
| Linux amd64 | arm64 server | TCG (cross-architecture emulation) | baseline, later TCG ablations |

Further hosts (Linux arm64 with KVM, other CPUs) are added as new rows; their
results are compared only within their own group.

## Phases

The parser reads the machine-readable timestamps (whole seconds). Packer
escapes commas as `%!(PACKER_COMMA)` and newlines as `\n`; the boundaries
below use the decoded text. Each boundary is the first matching line unless
noted; a phase without both boundaries is not reported.

| Phase | Starts at | Ends at |
|-------|-----------|---------|
| `boot` | `Starting VM, booting from CD-ROM` | `Typing the boot commands over VNC...` |
| `install` | `Typing the boot commands over VNC...` | `Connected to SSH!` |
| `cloud_boot` | `Starting VM, booting disk image` | `Connected to SSH!` |
| `cloudinit` | first `SW_BENCH_PHASE cloudinit start` | last `SW_BENCH_PHASE cloudinit end` |
| `apt_base` | first `SW_BENCH_PHASE apt_base start` | last `SW_BENCH_PHASE apt_base end` |
| `apt_desktop` | first `SW_BENCH_PHASE apt_desktop start` | last `SW_BENCH_PHASE apt_desktop end` |
| `finalize` | first `SW_BENCH_PHASE finalize start` | last `SW_BENCH_PHASE finalize end` |
| `shutdown` | `Gracefully halting virtual machine...` | `Running post-processor:  (type shell-local)` |
| `export` | `Running post-processor:  (type shell-local)` | `Build 'qemu.ubuntu' finished after ...` |
| `total` | first machine-readable line | `Build 'qemu.ubuntu' finished after ...` |

- A retried provisioner's phase spans from the first start to the last end.
  The parser requires an end after the final start in log order. The
  `phase_attempts` metric counts each start.
- Servers emit an `apt_desktop` pair around the skip message (about 0 s);
  `apt_desktop` is optional for servers and required for desktops. The
  edition comes from the raw log (the wrapper's `-var ubuntu_type=` in its
  `packer build` trace, else the adapter's `SW_BENCH_ADAPTER expect
  ubuntu_type=` header), so `bench.py reparse` needs only the raw logs.
- Cloud image runs (`install_source=cloudimg`) have no `boot`, `install` or
  `export` phase. `cloud_boot` covers boot to SSH, and `shutdown` ends at
  `Build 'qemu.ubuntu' finished after ...` because the cloud template has no
  post-processor. Those three phases are optional for cloud runs and
  `cloud_boot` is optional for installer runs. The source comes from the
  template named in the wrapper's `packer build` trace, else the adapter's
  `SW_BENCH_ADAPTER expect install_source=` header, else `installer`.
  Compare `cloud_boot` with `boot` plus `install` only as a separate metric;
  the provisioning phases keep their installer definitions.
- Phases that start and end in the same second (the server skip, the arm64
  no-op export) are valid; a `total` that is not positive is not.
- `shutdown` includes the builder's disk conversion; `export` is the copy (or
  move/reflink) of the qcow2 image, and on arm64 only the post-processor's
  no-op.
- Time between phases (provisioner `pause_before`, the validation
  provisioner) counts only in `total`. The phase graph shows the median of
  each run's time outside the named phases as `other`.
  [Reading the phase chart](../../../scripts/bench/README.md#plot)
- `total` excludes the wrapper's preparation before `packer build`
  (`packer init`, arm64 firmware, ISO checksum and seed ISO); the core's
  `wall_time` metric covers the whole wrapper.

The phase boundaries come from the template's markers and the messages of
Packer 1.16.3 and the QEMU plugin v1.1.8, documented in
[Benchmark output](../../../build/packer/linux/ubuntu/README.md#benchmark-output).
The parser is tested against fixture logs built from that format, not
against recorded builds: the first measurement run verifies it against a
real log (and fixes the parser and fixtures if a boundary differs, then
heals the stored results with `bench.py reparse`).

## Validity

A run is valid only when every check passes:

| Check | Fails when |
|-------|------------|
| `exit_code` | the wrapper exits non-zero (124: timeout) |
| `packer.build` | Packer prints `Build '...' errored after`, reports a non-zero `error-count`, or never prints `finished after`. Other `ui,error` lines are guest stderr (for example apt warnings) and only counted (`ui_error_lines`) |
| `phases.complete` | a required phase is missing (`apt_desktop` for desktops), or `total` is not positive |
| `guest.<name>` | the validation provisioner prints `SW_BENCH_CHECK <name> fail <detail>` (kernel, systemd, network, dns, guest_agent, hyperv_tools, gdm3, renderer, apt_timers, dpkg_io, man_db, initramfs) |
| `cloudimg.upgrade` | cloud image runs only: the adapter's expected upgrade mode and the build's `SW_BENCH_CLOUDIMG_UPGRADE` line disagree. The passing check records the effective mode in its detail |
| `guest.apt_proxy` | the validation provisioner reports leftover proxy configuration or omits the check from a log whose adapter header expects it |
| `guest.validate` | the log holds no `SW_BENCH_CHECK` line at all |
| `accelerator` | the variant asks for `kvm` or `tcg` and the wrapper chose the other one (for example a KVM fallback) or the log shows no decision (for example a failure before `packer build`), read from its `set -x` trace of `packer build` |
| `artifact.exists` | no qcow2 image at the artifact path after the build |
| `apt_proxy.used` | `cold` or `warm` only: apt-cacher-ng's transfer log (`apt-cacher.log`) has no request timestamped at or after the start of the measured build, so the guest bypassed the proxy |
| `log.machine_readable` | the log holds no machine-readable line |

The result line also records the accelerator the wrapper chose (`unknown`
when the log shows no decision; the requested one stays in the variant's
switches) and the versions of QEMU, `qemu-img`, Packer and the Packer
QEMU plugin. The plugin version is the one Packer selects for the template
(`packer plugins required`, first listed binary); it is missing when the
plugin cache holds no matching plugin yet, so run `packer init` once first
(see below).

## Disk usage

| Metric | Measurement in bytes |
|--------|----------------------|
| `artifact_size` | Allocated bytes (`st_blocks * 512`) of the finished qcow2 |
| `artifact_apparent_size` | File length (`st_size`) of the finished qcow2, including sparse holes |
| `run_dir_peak_bytes` | Peak sampled allocation of the run directory during the measured build |
| `input_cache_iso_bytes` | Allocated bytes of the installer ISO selected by the wrapper |
| `input_cache_cloudimg_bytes` | Allocated bytes of the pinned cloud image selected by the wrapper |
| `input_cache_apt_bytes` | Allocated bytes of the apt-cacher-ng cache directory after the daemon stops, for `cold` and `warm` runs |

The adapter gets the media path from the measured build's local wrapper
trace and records its size if the file is available at the end of the run.
Cache metrics describe the footprint of the inputs used by the build,
including files that were already cached. The APT cache lives inside the
run directory, so its contents also contribute to the sampled peak. The
warm-up build is outside the sampling window, and its populated cache
contributes to the first sample. The external installer and cloud image
caches are measured separately. Only numeric sizes and fixed metric names
are published.

`summary.md` and `artifact-size.svg` show medians from valid runs with each
metric. Earlier sessions retain their allocated artifact size reports.
[Sampling interval, overhead and limits](../../../scripts/bench/README.md#disk-usage-metrics)

## Running in the devcontainer

Prerequisites, checked once before a measurement:

- `/dev/kvm` is available and writable in the container for the KVM rows;
- Packer, QEMU and `xorriso` are installed (see
  [Host dependencies](../../installation.md#host-dependencies));
- the Ubuntu ISOs are in the cache. The wrapper downloads the arm64 ISO, but
  expects the amd64 ISO at
  `$DEV_ALCHEMY_CACHE_DIR/linux/ubuntu-<version>-live-server-amd64.iso`;
  a regular `sailwright build ubuntu --type server --arch amd64` puts it
  there;
- nothing else builds in this checkout: the arm64 seed ISO is regenerated in
  the checkout for every build, and concurrent builds of the same target are
  unsupported;
- the Packer plugin cache holds the QEMU plugin, so the session records its
  version:
  `packer init build/packer/linux/ubuntu/linux-ubuntu-qemu.pkr.hcl`.

The devcontainer sets `SAILWRIGHT_BENCH_DIR` to the dedicated benchmark
volume. It keeps benchmark disk I/O off the container's overlay filesystem.
Check the commands first with the configured output root.
[Shared caches and benchmark data](../../../.devcontainer/README.md#shared-caches-and-benchmark-data)

```bash
python3 -m scripts.bench.bench run \
  --matrix docs/benchmarks/qemu-linux-build/matrix-baseline.json --reps 1 --dry-run
```

### Baseline run

[`matrix-baseline.json`](matrix-baseline.json) builds amd64 server and
desktop with KVM and arm64 server with TCG, every `perf_*` switch at its
default, once each (n = 1):

```bash
python3 -m scripts.bench.bench run \
  --matrix docs/benchmarks/qemu-linux-build/matrix-baseline.json --reps 1
```

Exit code 0 means every run is valid, 1 that at least one is invalid (the
output lists them), 2 a usage or harness error.

### Checkout-local runs

For checkout-local runs, pass `--bench-dir .bench` before `run` or set
`SAILWRIGHT_BENCH_DIR=.bench`. The checkout's `.bench` directory is ignored
by git. Use the devcontainer volume for results collected with the baseline
method above.

### Publishing and regenerating the graphs

Copy only the sanitized `results.jsonl` of a session into
`results/<session id>/` here, then create the plotting environment once
(matplotlib only in this virtual environment, never globally) and render:

```bash
python3 -m venv .venv-bench
.venv-bench/bin/pip install matplotlib==3.11.2
# Replace the example with the directory of the session you copied.
session_dir="docs/benchmarks/qemu-linux-build/results/20261205T000000Z-baseline"
.venv-bench/bin/python -m scripts.bench.bench plot --session "$session_dir"
```

This writes `summary.md` and the SVG graphs next to `results.jsonl`.
Regenerating with the same matplotlib version gives byte-identical files.
`--summary-only` writes `summary.md` without matplotlib.

## n = 1 policy

The baseline runs each variant once. A single build takes from tens of
minutes (KVM) to hours (TCG), and its purpose is to show where the time goes,
not to rank small differences. `summary.md` flags n = 1 results as single
measurements and graphs omit spread whiskers. Ablations that claim a speedup
repeat the baseline and the variant (n ≥ 3, same session, shuffled order)
and report median, min and max.

## Results

[All sessions at a glance](overview.md): per platform, median time and
allocated artifact size of every variant of every session, valid runs only.
Regenerate it after publishing a session (same plotting environment as
above; `--markdown-only` skips the charts and needs no matplotlib):

```bash
.venv-bench/bin/python -m scripts.bench.bench overview
```

| Session | Coverage | Runs per variant | Reports |
|---------|----------|-----------------:|---------|
| Checkpoint 1 baseline | amd64/KVM server and desktop, arm64/TCG server | 1 | [Summary](results/20261205T195533Z-baseline/summary.md) |
| Checkpoint 2 amd64/KVM | amd64/KVM server, eight variants | 3 | [Summary](results/20261206T151726Z-cp2-amd64-kvm/summary.md), [Results note](results/20261206T151726Z-cp2-amd64-kvm/notes.md) |
| Checkpoint 2 amd64/KVM re-measurement | amd64/KVM server, five variants with disk metrics | 3 | [Summary](results/20261206T204407Z-cp2-amd64-kvm-rerun/summary.md), [Results note](results/20261206T204407Z-cp2-amd64-kvm-rerun/notes.md) |
| Checkpoint 2 arm64/TCG night session | arm64/TCG server, one valid variant with disk metrics | 1 | [Summary](results/20261206T232457Z-cp2-arm64-tcg/summary.md), [Results note](results/20261206T232457Z-cp2-arm64-tcg/notes.md) |
| Checkpoint 3 amd64/KVM cloud image | amd64/KVM server, installer baseline and six cloud image variants with disk metrics | 3 | [Summary](results/20261207T093349Z-cp3-amd64-kvm-cloudimg/summary.md), [Results note](results/20261207T093349Z-cp3-amd64-kvm-cloudimg/notes.md) |
| Checkpoint 3 arm64/TCG re-runs | arm64/TCG server, baseline, A2+D1, C1+A2+D1 and C1 with the upgrade mode and apt accelerators of the fastest amd64/KVM variant that applies updates, with disk metrics | 1 | [Summary](results/20261207T121248Z-cp3-arm64-tcg/summary.md), [Results note](results/20261207T121248Z-cp3-arm64-tcg/notes.md) |
| Checkpoint 4 amd64/KVM apt proxy | amd64/KVM server without the Hyper-V guest tools, installer baseline and `c1-a-batch-apt` without, cold and warm apt proxy, with disk metrics | 3 | [Summary](results/20261208T062909Z-cp4-amd64-kvm-proxy/summary.md), [Results note](results/20261208T062909Z-cp4-amd64-kvm-proxy/notes.md) |
| Checkpoint 4 arm64/TCG apt proxy | arm64/TCG server without the Hyper-V guest tools, `c1-a2-batch-apt` without and with warm apt proxy, with disk metrics | 1 | [Summary](results/20261208T072548Z-cp4-arm64-tcg-proxy/summary.md), [Results note](results/20261208T072548Z-cp4-arm64-tcg-proxy/notes.md) |
| Checkpoint 4 amd64/KVM build defaults | amd64/KVM, the new Linux defaults for server and desktop and the historical server defaults (`--legacy-defaults`), with disk metrics | 3 | [Summary](results/20261208T122522Z-cp4-amd64-kvm-defaults/summary.md), [Results note](results/20261208T122522Z-cp4-amd64-kvm-defaults/notes.md) |
| Ubuntu Desktop install sources on amd64/KVM | Installer and cloud image with Linux performance settings, apt proxy off | 3 | [Summary](results/20261208T170115Z-cp4-amd64-kvm-desktop-cloudimg/summary.md), [Results note](results/20261208T170115Z-cp4-amd64-kvm-desktop-cloudimg/notes.md) |
| Ubuntu Desktop install sources on arm64/TCG | Installer and cloud image with Linux performance settings, apt proxy off | 1 | [Summary](results/20261208T180134Z-cp4-arm64-tcg-desktop-cloudimg/summary.md), [Results note](results/20261208T180134Z-cp4-arm64-tcg-desktop-cloudimg/notes.md) |
| Ubuntu Desktop with needrestart suspended on amd64/KVM | Installer and cloud image with Linux performance settings, apt proxy off | 3 | [Summary](results/20261210T084859Z-cp5-amd64-kvm-desktop-cloudimg/summary.md), [Results note](results/20261210T084859Z-cp5-amd64-kvm-desktop-cloudimg/notes.md) |

The cloud image upgrade default changed from `unattended` to `batch` on
2026-12-07. Cloud image rows in sessions published before then that set no
`perf_cloudimg_upgrade` switch, such as the checkpoint 3 amd64/KVM `c1` and
`c1-a` rows, ran `unattended`. See the
[upgrade mode notes](../../../scripts/bench/README.md#run).
