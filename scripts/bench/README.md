# Benchmark harness core

A small, stdlib-only (Python 3.11+) harness for repeatable benchmark studies.
The core knows nothing about a build tool, hypervisor or guest OS: every
study plugs in as an **adapter**. Core tests use simulated adapters; adapter
tests use fixture logs. Studies and their results are described in
[docs/benchmarks](../../docs/benchmarks/README.md).

## Commands

Run from the repository root:

```bash
python3 -m scripts.bench.bench run --matrix matrix.json --reps 5 [--adapter NAME] [--seed S] [--no-cleanup] [--dry-run]
python3 -m scripts.bench.bench reparse --session SESSION [--adapter NAME]
.venv-bench/bin/python -m scripts.bench.bench plot --session SESSION [--out DIR] [--baseline NAME] [--waterfall-order A,B]
python3 -m scripts.bench.bench plot --session SESSION --summary-only
.venv-bench/bin/python -m scripts.bench.bench overview [--markdown-only]
make test-bench   # unit tests (graph tests skip without matplotlib)
```

`--bench-dir DIR` (before the subcommand) overrides the output root. Without
it the root is `$SAILWRIGHT_BENCH_DIR`, else `$XDG_CACHE_HOME/sailwright/bench`,
else `~/.cache/sailwright/bench` (`%LOCALAPPDATA%\sailwright\bench` on
Windows). To keep runs in the checkout, use `SAILWRIGHT_BENCH_DIR=.bench`
(ignored by git).

### `run`

The matrix is JSON: either a list of variants or an object:

```json
{
  "adapter": "my_adapter",
  "study": "vm-build",
  "variants": [
    {"name": "baseline", "switches": {}},
    {"name": "fast-io", "switches": {"disk_cache": "unsafe", "cpus": 4}}
  ]
}
```

`--adapter` overrides the matrix adapter; `study` defaults to the adapter's.
Variant names and switch names must match `^[A-Za-z0-9][A-Za-z0-9._-]{0,95}$`;
non-finite numbers (`NaN`, `Infinity`) are rejected.
Each repetition round runs every variant once in shuffled order, and no
variant runs twice in a row across rounds. The order is seeded: `--seed`
reproduces it, otherwise a random seed is generated. The seed is stored in
`session.json` and in every result line.

Every `run` creates a session directory:

```text
<bench dir>/<session id>/
  session.json            seed, reps, variants and planned order (local only)
  results.jsonl           one sanitized, schema-validated line per run
  runs/<run id>/<run id>.log   raw log, kept after cleanup
```

The `packer_qemu_ubuntu` adapter runs the wrapper directly and passes the
install source explicitly, including `--install-source installer`. For each
variant, it sets every applicable `PKR_VAR_perf_*` value from the matrix or
from the historical template defaults recorded in the adapter. The install
source, architecture and accelerator determine which switches apply.
`--dry-run` shows the explicit assignments and unsets unused variables.

A Go test keeps the matrix's `defaults-*` variants in step with the build
resolver. The `legacy-server` variant uses the adapter's historical installer
pins. The matrix compares the CLI's install source and perf settings at the
wrapper defaults of 4 CPUs and 4096 MiB. `sailwright build` passes 8192 MiB.
[`matrix-cp4-defaults.json`](../../docs/benchmarks/qemu-linux-build/matrix-cp4-defaults.json) and
[ADR 0011](../../docs/adr/0011-linux-qemu-ubuntu-build-defaults.md).

The desktop install source matrices
[`matrix-cp4-desktop-cloudimg.json`](../../docs/benchmarks/qemu-linux-build/matrix-cp4-desktop-cloudimg.json)
(amd64/KVM) and
[`matrix-cp4-desktop-cloudimg-arm64.json`](../../docs/benchmarks/qemu-linux-build/matrix-cp4-desktop-cloudimg-arm64.json)
(arm64/TCG) compare `cloudimg-desktop` with `installer-desktop`, each with
the switches `sailwright build` sets for that explicit `--install-source`; a
Go test keeps them in step with the resolver. A cloud image desktop run
requires the `apt_desktop` phase and the desktop guest checks.

For `packer_qemu_ubuntu` variants with `install_source=cloudimg`, set
`perf_cloudimg_upgrade` in the matrix's `switches`. All three modes refresh
package indexes and install the base packages (a desktop with
`perf_batch_apt` installs them in `apt_desktop`). They differ in the upgrade
step timed within `apt_base`.

| Mode | Upgrade step |
|------|--------------|
| `batch` (default) | Runs one non-interactive `apt-get full-upgrade` with pending security and non-security updates. |
| `unattended` | Applies updates allowed by the guest's configured unattended-upgrades origins. |
| `off` | Skips the upgrade step. Security fixes outside the base package install stay unapplied until the first upgrade after deployment. |

Batch includes phased `-updates` packages that a deployed machine would still
defer under `unattended-upgrade` or a plain `apt full-upgrade`. Updates from
`-security` roll out without phasing, so batch reaches at least the same
security patch level as unattended.

Batch waits for any running `apt-daily` or `apt-daily-upgrade` job. Use
`perf_mask_apt_timers=true` across comparable runs for more reproducible
`apt_base` timings. This works with every upgrade mode: when an upgraded `apt`
package tries to restart the masked timers, finalization clears their failed
state after removing the masks.

Result rows keep explicit choices in `variant.switches.perf_cloudimg_upgrade`.
The adapter always passes the effective mode to the build, `batch` when the
switch is unset. It records that mode in the `cloudimg.upgrade` check (detail
`mode=<mode>`), from its log header and the build's
`SW_BENCH_CLOUDIMG_UPGRADE <mode>` line. The check fails only when the two
disagree.

The default was `unattended` until 2026-12-07. Sessions published before then
ran cloud image rows without the switch on `unattended`, for example the
checkpoint 3 amd64/KVM `c1` and `c1-a` rows. Their logs have no
`cloudimg.upgrade` header and their rows no such check; read them as
`unattended`.
See the [cloud image upgrade settings](../../build/packer/linux/ubuntu/README.md#cloud-image-package-upgrades).

A failing run never aborts the matrix: an adapter exception, a non-zero exit
code or a failed check produces a result line with `validity.valid: false`.
After the validity checks and disk measurements, the run
directory is cleaned up: only the raw log and the files the adapter lists in
`keep_files()` remain (`--no-cleanup` keeps everything for debugging). A
`keep_files()` entry that points outside the run directory (or to another
drive) or that is a symlink is not kept and is recorded as a failed
`adapter_error.cleanup` check; the rest is still cleaned up.

The run finishes the whole matrix, prints a summary with the invalid run ids
and exits with:

| Exit code | Meaning |
|-----------|---------|
| 0 | every run is valid |
| 1 | the matrix completed, but at least one run is invalid |
| 2 | usage or harness error (bad matrix, unknown adapter, unwritable bench directory, adapter that fails to import or construct, ...); printed as `bench: error: ...` without a traceback; set `SAILWRIGHT_BENCH_DEBUG=1` to also print the traceback of an unexpected error |

`--dry-run` prints, for every planned run in order, the command and
environment the adapter would use (its `describe()`), with run directories
under the placeholder session `dry-run`. It runs nothing and creates no
files.

The core sets no time limit on a run: **adapters own their timeouts** and
must stop a hanging tool themselves. Interrupting `run` (Ctrl-C) stops the
matrix and leaves the current run directory uncleaned; the lines already
written stay valid.

### Disk usage metrics

`run_dir_peak_bytes` records the largest sampled allocation in the run
directory. The harness walks the directory immediately before and after the
adapter runs, and a background thread samples every 10 seconds during the
run. Callers constructing `Runner` can set `disk_sample_interval_s`. The
first and last samples and the wait for the sampler are outside `wall_time`.
The sampler uses the latest completed peak if it cannot finish within one
second of the build exiting. Adapter preparation and cleanup are outside
the sampling window, although files left by preparation are counted.

The walk sums `st_blocks * 512`, counts hard-linked files once, skips
unreadable or disappearing entries and does not descend into symlinks.
On platforms without `st_blocks`, sizes fall back to `st_size`. Transient
peaks between samples can be missed, and shared copy-on-write blocks can
appear in more than one file's allocation.

In a Linux devcontainer, a synthetic tree with three sparse 2 GiB files
and 25 cached package files took 0.13 ms per walk (95th percentile 0.15 ms).
With 500 package files across 20 subdirectories, it took 1.97 ms per walk
(95th percentile 2.67 ms). Each value is based on 50 batches of 10 walks of
the warmed tree. The walk reads file metadata, so its cost depends on entry
count and filesystem latency.

Adapters can also record the allocated artifact size (`artifact_size`), its
apparent size (`artifact_apparent_size`), and the sizes of input caches used
by the run. The [QEMU Ubuntu study](../../docs/benchmarks/qemu-linux-build/README.md#disk-usage)
documents the cache measurements for that adapter.

### `reparse`

Rebuilds every line of a session from its stored raw log with the current
parser (`--adapter` parses with another adapter, e.g. a newer parser).
Metrics and checks with `source: "log"` are replaced, including the
`adapter_error.parse` check of a parser that crashed during the run, so a
fixed parser heals such a run without rebuilding it. Those with source
`core` (harness measurements, exit code, other adapter errors) and `run`
(checks and disk sizes taken before cleanup) are kept as recorded, and
`validity` is recomputed. A raw log that is a symlink is not read. The previous file is kept as `results.jsonl.bak-<UTC stamp>`;
lines that cannot be rebuilt (raw log missing, not JSON, schema mismatch) are
copied unchanged and reported, so no line is lost.

### `plot`

Reads only `results.jsonl` (validated) and writes into `--out` (default: the
session directory):

| File | Content |
|------|---------|
| `summary.md` | per group: median, min, max, n, speedup and median disk sizes per variant, phase medians, invalid runs; n = 1 flagged as a single measurement |
| `phases-<host>.svg` | per host: stacked median phase durations per variant, `other` for time outside the named phases, min–max whiskers of the total when n ≥ 2 |
| `ablation.svg` | speedup of every non-baseline variant against its group's baseline, sorted |
| `waterfall-<group>.svg` | per group: median time of each variant as steps from the first, in `--waterfall-order` (default: baseline first, then by name) |
| `heatmap.svg` | median time per host (and environment) and variant |
| `artifact-size.svg` | median allocated and apparent artifact size, peak run-directory usage and input cache sizes per variant, where recorded |

Disk medians use the valid runs that recorded each metric. A dash in the
summary denotes a missing measurement. Sessions with only allocated
artifact sizes retain their original table and chart layout.

Statistics use valid runs only. A *group* is host label, environment,
subject (os, arch, edition) and accelerator. The baseline of a group is the
variant named by `--baseline`, by default `baseline` or `baseline-*`. The
headline time is the `total` phase, or `wall_time` for runs without one;
speedup is baseline median / variant median.

The phase chart computes `other` for each valid run by subtracting the
sum of its named phases from its headline time and flooring the result at
zero. The chart stacks the median of each phase and the median of these
residuals. Because each segment has its own median, the stack can differ
from the median measured total. Whiskers span the measured minimum and
maximum headline times.

`summary.md` needs only the standard library (`--summary-only`). The graphs
need matplotlib, which the core and the adapters never import. Install it
only into a virtual environment in the checkout (ignored by git), never
globally:

```bash
python3 -m venv .venv-bench
.venv-bench/bin/pip install matplotlib==3.11.2
```

Without matplotlib, `plot` still writes `summary.md`, then exits with 2 and
this hint. Output is deterministic for a given matplotlib version: fixed
fonts with text kept as text (`svg.fonttype: none`), a fixed `svg.hashsalt`,
no date or creator metadata, vector shapes only and stable ordering, so a
regenerated SVG changes only when the data does. The SVGs are
self-contained (no scripts, external references or embedded rasters) and
render on GitHub.

### `overview`

Reads `results.jsonl` of every session folder in
`docs/benchmarks/qemu-linux-build/results` and writes the published page
`overview.md` next to it, plus two SVGs per platform (median time, median
allocated artifact size) in `overview/`. Both locations are fixed; the
command has no path options. Only folders named like a published session
(`<YYYYMMDD>T<HHMMSS>Z-<slug>`, slug of lowercase letters, digits and
hyphens) are read, and the session label comes from that name; any other
folder is skipped with a warning that gives the count, never the name. It
reuses `plot`'s aggregation per session: valid runs only, the same headline
time and baseline. n counts every valid run; a valid run without a headline
time shows "–" as its time, appears in the artifact chart and is left out of
the time chart. Each row is one variant of one
session, so same-named variants of different sessions stay apart. Platforms
(architecture and accelerator) are separate sections; each OS, edition,
host and environment gets its own table, which marks the baseline and the
fastest median. Fields a session did not record show "–"; install source,
upgrade mode and APT proxy of a measured row come from its valid runs. A
failed run that detected no accelerator joins the row of the accelerator it
requested, with a note. Output is deterministic like `plot`'s. Without
matplotlib the full command stops before writing anything and writes the page
only after its charts; `--markdown-only` needs no matplotlib and embeds only
the charts that already exist. The command never deletes files:
after a platform disappears from the results, remove its old SVGs by hand.

## Adapters

An adapter subclasses `scripts.bench.adapter.Adapter`, sets `name` (and
`study`; the base class defaults it to `vm-build`, so set it for any other
kind of study) and is decorated with `@register_adapter`:

| Method | Purpose |
|--------|---------|
| `translate(switches)` | Variant switch map to `Invocation(env, args)`; raise on invalid switches |
| `prepare_run(ctx)` | Optional context manager for setup and teardown outside the measured wall time |
| `run(ctx)` | Execute one run; write the raw log to `ctx.log_path`; return the exit code |
| `parse(log_text)` | `ParsedLog`: named `Phase`s with durations, `Check`s and extra `Metric`s; must depend only on the log text |
| `post_run_checks(ctx)` | Checks that need the run directory (before cleanup) |
| `artifact_size(ctx)` | Allocated artifact size in bytes, or `None` |
| `artifact_apparent_size(ctx)` | Apparent artifact size in bytes, or `None` |
| `input_cache_sizes(ctx)` | Allocated input cache bytes by fixed metric name, empty by default |
| `subject(switches)` | `Subject(os, arch, os_version, edition, builder or backend)`; `os`, `arch`, `builder` and `backend` are tokens (`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`) |
| `accelerator(switches)` | `kvm`, `hvf`, `tcg`, `whpx`, ... |
| `tool_versions()` | Host tool versions, called once per session; tool names are identifiers (`^[A-Za-z0-9][A-Za-z0-9._+-]{0,95}$`), invalid entries are dropped and reported |
| `keep_files(ctx)` | Run-dir paths to keep besides the raw log (default: none) |
| `describe(ctx)` | What `run(ctx)` would execute, for `run --dry-run` (default: invocation env and args); must not run or create anything |

Phases and log formats belong to the adapter; the core only sees a list of
named phases with timings and stores each as a `phase_duration` metric.
Metric, phase and check names must match `^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`
and units must have no whitespace. A malformed phase, metric or check costs
only that record: it is dropped and reported as a failed `adapter_error.parse`
(or `adapter_error.post_run_checks`) check, and the rest of the run is kept.

Selecting an adapter needs no core change: `--adapter NAME` looks up the
registry and, if absent, imports `scripts/bench/adapters/NAME.py`; an
importable `package.module:ClassName` path works too. The test-only fakes in
`tests/fake_adapters.py` register from the test package.

### Available adapters

| Adapter | Study | Documentation |
|---------|-------|---------------|
| `packer_qemu_ubuntu` | `qemu-linux-build` | [QEMU Linux build study](../../docs/benchmarks/qemu-linux-build/README.md); switch mapping and phase boundaries, including the `install_source` switch and the cloud image `cloud_boot` phase, also in the module docstring of `adapters/packer_qemu_ubuntu.py` |

### Adding an adapter

1. Add `adapters/<name>.py` with an `Adapter` subclass, `name = "<name>"`,
   a `study`, and `@register_adapter`. Keep `parse` a pure function of the
   log text, and stop hanging tools in `run` yourself.
2. Reject unknown or malformed switches in `translate`, and implement
   `describe` if `run` adds anything (paths, fixed flags) to the invocation,
   so `run --dry-run` shows the exact command.
3. Add fixture logs under `tests/fixtures/<name>/` and tests for every phase
   boundary, check and switch kind. Fixtures must not hold real host or user
   names, home paths or addresses outside the documentation ranges. Name
   them `*.txt`: `*.log` is ignored by git.
4. Document the study in `docs/benchmarks/<study>/README.md` and list the
   adapter above.

## Result schema

`schema/result.schema.json` (`schema_version` 1) describes one line. Fields:
`schema_version`, `run_id`, `session_id`, `timestamp`, optional
`reparsed_at`, `adapter`, `study`, `subject`, `host` (neutral `label` such as
`linux-amd64-<cpu>`, CPU model, cores, RAM, OS, release, adapter-supplied
`tool_versions`), `environment` (`host` or `container`; override detection
with `SAILWRIGHT_BENCH_ENVIRONMENT`), `accelerator`, optional
`apt_proxy` (`off`, `cold` or `warm`), optional `install_source`
(`installer` or `cloudimg`; a line without it is an installer build), `variant` (name,
switches, `sha256:` hash over canonical JSON of the switches as given in the
matrix), `repetition`, `n_reps`, `single_sample` (true when `n_reps` is 1, so
downstream tools skip spread statistics), `order_index`, `seed`,
`git_commit`, `exit_code`, `raw_log` (file name only), `metrics`
(`{name, value, unit, phase?, source}`) and `validity` (`valid`,
`failed_checks`, `checks`).

The schema uses only `type`, `properties`, `required`,
`additionalProperties`, `propertyNames`, `items`, `enum`, `pattern`,
`minimum` and `const`, checked by the stdlib validator in `schema.py`. Every
line is validated before it is written.

### Schema evolution

Objects are closed (`additionalProperties: false`), so every change edits the
schema file. Within `schema_version` 1 only additive, optional changes are
allowed: a new optional field, a new enum value consumers can ignore, or a
looser pattern. Readers must ignore what they do not know. Anything else
bumps `schema_version` and needs a migration note: renaming, removing or
retyping a field, making a field required, or tightening a pattern or enum.
New metrics, phases and checks need no schema change; they are data.

## Sanitization

A result line has two kinds of strings:

- **Identifiers** are never rewritten; strict schema patterns validate them
  instead: `run_id`, `session_id`, `raw_log`, `adapter`, `study`,
  `accelerator`, `variant.name`, switch names, tool names, subject `os`,
  `arch`, `builder` and `backend`, and metric, phase, check and unit names.
  A variant named like the local user (say `ubuntu`) stays `ubuntu`. Do not
  put host or user names, paths or IP addresses into identifiers: they are
  not screened (a variant named `10.0.0.5` stays `10.0.0.5`).
  Disk measurements store only fixed metric identifiers and numeric sizes.
- **Free text** passes through `sanitize.Sanitizer` before the line is
  written: check details, subject `os_version` and `edition`, the host CPU
  model, OS and release, tool version strings and switch values. The
  `apt_proxy`, `install_source` and `perf_cloudimg_upgrade` enum values are
  fixed identifiers, and so is a `cloudimg.upgrade` check detail in its fixed
  `mode=<mode>` form when every mode word in it is a supported mode. Subject
  `os_version` and `edition` are descriptors the adapter sets, so they get
  path, address and `*.local`-style name redaction but no local host or user
  name replacement: with a user `ubuntu`, `Ubuntu 24.04` stays as it is.
  Adapters must not put local host or user names there.

The sanitizer turns home directories into `<home>` (as whole path components
only), absolute POSIX, Windows, UNC, `~/` and `file://` paths into `<path>`
(also after `-I`-style flags, `name:` and `name=`, and across spaces when the
next word continues the path), IPv4/IPv6 addresses into `<ip>`, MAC
addresses into `<mac>`, this machine's host names and `*.local`/`*.lan`/
`*.internal`-style names into `<host>`, and user names into `<user>`. Names
shorter than three characters are left alone; they stay protected only
inside a home directory path. Name replacement is word based and case
insensitive, so in other free text it also hits common words equal to a
local name: with a user `root`, "root filesystem" in a check detail becomes
"<user> filesystem". Sanitizing is idempotent: names never match inside a
placeholder, so users or hosts named `user`, `host` or `home` leave
`<user>`, `<host>` and `<home>` intact and `reparse` does not stack
brackets.

Four-part versions: a dotted quad such as `1.2.3.4` is kept only when its
context marks it as a version: a `v`/`V` prefix (`v1.2.3.4`), a preceding
`version` or `ver` word with optional `=`/`:` (`version 1.2.3.4`,
`ver=1.2.3.4`), or a pre-release/build suffix: `-rc1`, `-alpha`, `-beta2`,
`-pre`, `-dev`, `-snapshot`, `-build3`, `-<digits>`, `+anything` or
`~anything` (`1.2.3.4-rc1`, `1.2.3.4+build5`). Other suffixes do not count:
`10.0.0.5-eth0` becomes `<ip>-eth0`, and a numeric suffix or port marks an
address, not a version: `10.0.0.5-22` becomes `<ip>-22`, `192.168.1.1:22`
becomes `<ip>:22`. Versions with three parts or fewer are never addresses,
so `1.11.2-1`, `8.2.2+ds-0ubuntu1` and `v1.1.8` survive. Any other dotted quad whose parts are
all at most 255 is redacted as an address, for privacy: `swtpm 0.10.1.4`
becomes `swtpm <ip>`. The limit cuts both ways: an address written as
`version 10.0.0.5` or with a release-like suffix (`10.0.0.5-rc1`,
`10.0.0.5+x`) is kept, and a bare or Debian-revision four-part version
(`1.2.3.4`, `1.2.3.4-1`) is lost, so adapters
should report versions with a `v` prefix or the tool's own `version`
wording.

Raw logs and `session.json` stay local and are not sanitized.
