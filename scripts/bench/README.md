# Benchmark harness core

A small, stdlib-only (Python 3.11+) harness for repeatable benchmark studies.
The core knows nothing about a build tool, hypervisor or guest OS: every
study plugs in as an **adapter**. Tests use simulated adapters only.

## Commands

Run from the repository root:

```bash
python3 -m scripts.bench.bench run --matrix matrix.json --reps 5 [--adapter NAME] [--seed S] [--no-cleanup]
python3 -m scripts.bench.bench reparse --session SESSION [--adapter NAME]
python3 -m scripts.bench.bench plot --session SESSION
make test-bench   # unit tests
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

A failing run never aborts the matrix: an adapter exception, a non-zero exit
code or a failed check produces a result line with `validity.valid: false`.
After the validity checks and the artifact size measurement, the run
directory is cleaned up: only the raw log and the files the adapter lists in
`keep_files()` remain (`--no-cleanup` keeps everything for debugging).

### `reparse`

Rebuilds every line of a session from its stored raw log with the current
parser (`--adapter` parses with another adapter, e.g. a newer parser).
Metrics and checks with `source: "log"` are replaced; those with source
`core` (harness measurements, exit code, adapter errors) and `run` (checks
and artifact size taken before cleanup) are kept as recorded, and `validity`
is recomputed. The previous file is kept as `results.jsonl.bak-<UTC stamp>`;
lines that cannot be rebuilt (raw log missing, not JSON, schema mismatch) are
copied unchanged and reported, so no line is lost.

### `plot`

Extension point only: it reads `results.jsonl` (nothing else), validates it,
and prints a per-variant count of valid runs. Charts come later.

## Adapters

An adapter subclasses `scripts.bench.adapter.Adapter`, sets `name` (and
`study`, default `vm-build`) and is decorated with `@register_adapter`:

| Method | Purpose |
|--------|---------|
| `translate(switches)` | Variant switch map to `Invocation(env, args)`; raise on invalid switches |
| `run(ctx)` | Execute one run; write the raw log to `ctx.log_path`; return the exit code |
| `parse(log_text)` | `ParsedLog`: named `Phase`s with durations, `Check`s and extra `Metric`s; must depend only on the log text |
| `post_run_checks(ctx)` | Checks that need the run directory (before cleanup) |
| `artifact_size(ctx)` | Artifact size in bytes, or `None` |
| `subject(switches)` | `Subject(os, arch, os_version, edition, builder or backend)` |
| `accelerator(switches)` | `kvm`, `hvf`, `tcg`, `whpx`, ... |
| `tool_versions()` | Host tool versions, called once per session |
| `keep_files(ctx)` | Run-dir paths to keep besides the raw log (default: none) |

Phases and log formats belong to the adapter; the core only sees a list of
named phases with timings and stores each as a `phase_duration` metric.

Selecting an adapter needs no core change: `--adapter NAME` looks up the
registry and, if absent, imports `scripts/bench/adapters/NAME.py`; an
importable `package.module:ClassName` path works too. The test-only fakes in
`tests/fake_adapters.py` register from the test package.

## Result schema

`schema/result.schema.json` (`schema_version` 1) describes one line. Fields:
`schema_version`, `run_id`, `session_id`, `timestamp`, optional
`reparsed_at`, `adapter`, `study`, `subject`, `host` (neutral `label` such as
`linux-amd64-<cpu>`, CPU model, cores, RAM, OS, release, adapter-supplied
`tool_versions`), `environment` (`host` or `container`; override detection
with `SAILWRIGHT_BENCH_ENVIRONMENT`), `accelerator`, `variant` (name,
switches, `sha256:` hash over canonical JSON of the switches as given in the
matrix), `repetition`, `n_reps`, `single_sample` (true when `n_reps` is 1, so
downstream tools skip spread statistics), `order_index`, `seed`,
`git_commit`, `exit_code`, `raw_log` (file name only), `metrics`
(`{name, value, unit, phase?, source}`) and `validity` (`valid`,
`failed_checks`, `checks`).

The schema uses only `type`, `properties`, `required`,
`additionalProperties`, `items`, `enum`, `pattern`, `minimum` and `const`,
checked by the stdlib validator in `schema.py`. Every line is validated
before it is written.

## Sanitization

Every string of a result line, dict keys included, passes through
`sanitize.Sanitizer` before it is written: home directories become `<home>`,
absolute POSIX, Windows, UNC and `~/` paths `<path>`, IPv4/IPv6 addresses
`<ip>`, MAC addresses `<mac>`, this machine's host names and `*.local`/
`*.lan`/`*.internal`-style names `<host>`, and user names `<user>` (names
shorter than three characters are left alone). A four-part dotted version
such as `1.2.3.4` is indistinguishable from an IPv4 address and is redacted.
Raw logs and `session.json` stay local and are not sanitized.
