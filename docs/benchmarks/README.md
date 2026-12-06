# Benchmarks

Sailwright measures its own build and runtime performance with a small,
adapter-based harness in [`scripts/bench`](../../scripts/bench/README.md).
Each **study** asks one question (for example: which switches make the Ubuntu
QEMU image build faster?), has a fixed method and keeps its matrices and
published results under `docs/benchmarks/<study>/`.

## Studies

| Study | Question | Adapter | Status |
|-------|----------|---------|--------|
| [QEMU Linux build](qemu-linux-build/README.md) | How long does each phase of the Ubuntu QEMU Packer build take, and which switches shorten it? | `packer_qemu_ubuntu` | Harness ready; no measurements yet |

## How a study runs

1. A **matrix** (JSON) lists the variants: a name plus a switch map that the
   study's adapter translates into environment variables and arguments.
2. `bench.py run --matrix <file> --reps <n>` runs every variant `n` times in
   a seeded, shuffled order, keeps each raw log, cleans up the built artifact
   and appends one validated line per run to `results.jsonl`.
   `--dry-run` prints the exact commands first without running anything.
3. `bench.py plot --session <dir>` turns `results.jsonl` into `summary.md`
   and SVG graphs. It reads nothing else, so published results can be
   regenerated from the committed `results.jsonl` alone.

Run directories live outside the checkout by default
(`$SAILWRIGHT_BENCH_DIR`, else a per-user cache directory). Raw logs and
`session.json` stay local; only sanitized `results.jsonl`, `summary.md` and
the graphs are published.

## Result schema

Every line of `results.jsonl` follows
[`result.schema.json`](../../scripts/bench/schema/result.schema.json)
(`schema_version` 1): run and session ids, adapter and study, the subject
(OS, architecture, version, edition, builder), a neutral host description
(label such as `linux-amd64-<cpu>`, CPU model, cores, RAM, OS release, tool
versions), `host` or `container` environment, accelerator, variant (name,
switches, hash), repetition, seed, git commit, exit code, raw log name,
metrics (`phase_duration` per phase, `wall_time`, `artifact_size` and adapter
metrics) and validity (every check with its result and detail). Free-text
fields are sanitized before a line is written. See
[Result schema](../../scripts/bench/README.md#result-schema) and
[Sanitization](../../scripts/bench/README.md#sanitization) for the field
rules and schema evolution.

## Reading results

- Only **valid** runs count: a run is valid when its exit code is 0 and every
  check passed (build finished, all phases found, guest validation, expected
  accelerator, artifact present). `summary.md` lists invalid runs with their
  failed checks.
- Results compare variants **within one group**: the same host, environment,
  subject and accelerator. Speedup is baseline median / variant median.
- `n = 1` results are single measurements and are flagged as such. They show
  where the time goes, not whether a small difference is real.

## Adding a study or an adapter

- A new study that reuses an adapter needs only a directory
  `docs/benchmarks/<study>/` with a README (question, method, host matrix,
  validity, commands) and its matrices.
- A new kind of subject needs an adapter. Follow
  [Adding an adapter](../../scripts/bench/README.md#adding-an-adapter); the
  core needs no change.
