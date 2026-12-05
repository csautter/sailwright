"""Command line entry point of the benchmark harness.

Usage (from the repository root):

    python3 -m scripts.bench.bench run --matrix matrix.json --reps 5 [--adapter NAME] [--seed S]
    python3 -m scripts.bench.bench reparse --session SESSION [--adapter NAME]
    python3 -m scripts.bench.bench plot --session SESSION

``python3 scripts/bench/bench.py ...`` works as well.

Exit codes: 0 when every run is valid (and for successful ``reparse`` and
``plot``); 1 when ``run`` completed the whole matrix but at least one run is
invalid (the summary lists the failed run ids); 2 for usage and harness
errors, including unexpected ones (file system errors, an adapter that fails
to import or construct), reported as ``bench: error: ...`` without a
traceback. Set ``SAILWRIGHT_BENCH_DEBUG=1`` to also print the traceback of an
unexpected error.
"""

from __future__ import annotations

import argparse
import os
import sys
import traceback
from collections import Counter
from pathlib import Path

if __package__ in (None, ""):
    sys.path.insert(0, str(Path(__file__).resolve().parents[2]))
    __package__ = "scripts.bench"  # noqa: A001 - allow running the file directly

from .adapter import AdapterError, resolve_adapter  # noqa: E402
from .core import (  # noqa: E402
    RESULTS_FILE,
    BenchError,
    Runner,
    default_bench_dir,
    load_matrix,
    load_results,
    reparse_session,
    resolve_session,
)


def _parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(prog="bench", description="Generic, adapter-based benchmark harness.")
    parser.add_argument(
        "--bench-dir",
        type=Path,
        help="output root (default: $SAILWRIGHT_BENCH_DIR or a per-user cache directory)",
    )
    sub = parser.add_subparsers(dest="command", required=True)

    run = sub.add_parser("run", help="run a variant matrix")
    run.add_argument("--matrix", type=Path, required=True, help="JSON matrix file")
    run.add_argument("--reps", type=int, required=True, help="repetitions per variant")
    run.add_argument("--adapter", help="adapter name or module:Class (overrides the matrix)")
    run.add_argument("--seed", type=int, help="seed for the randomized run order (default: random, recorded)")
    run.add_argument("--no-cleanup", action="store_true", help="keep the whole run directory (debugging)")

    reparse = sub.add_parser("reparse", help="rebuild result lines from the stored raw logs")
    reparse.add_argument("--session", required=True, help="session directory or session id")
    reparse.add_argument("--adapter", help="parse with this adapter instead of the recorded one")

    plot = sub.add_parser("plot", help="summarize results.jsonl (plotting is not implemented yet)")
    plot.add_argument("--session", required=True, help="session directory or session id")
    return parser


def cmd_run(args: argparse.Namespace, bench_dir: Path) -> int:
    matrix = load_matrix(args.matrix)
    adapter_spec = args.adapter or matrix.adapter
    if not adapter_spec:
        raise BenchError("no adapter: pass --adapter or set 'adapter' in the matrix")
    runner = Runner(resolve_adapter(adapter_spec), bench_dir, cleanup=not args.no_cleanup, log=print)
    summary = runner.run(matrix, args.reps, seed=args.seed)
    print(f"session {summary.session_id}: {summary.total} runs, {summary.invalid} invalid, seed {summary.seed}")
    if summary.failed_runs:
        print("invalid runs: " + ", ".join(summary.failed_runs))
    print(f"results: {summary.results_path}")
    return 1 if summary.invalid else 0


def cmd_reparse(args: argparse.Namespace, bench_dir: Path) -> int:
    session_dir = resolve_session(args.session, bench_dir)
    summary = reparse_session(session_dir, adapter_override=args.adapter)
    for note in summary.notes:
        print(note)
    print(f"rebuilt {summary.rebuilt} lines, kept {summary.kept} unchanged")
    print(f"previous results kept as {summary.backup_path.name}")
    return 0


def cmd_plot(args: argparse.Namespace, bench_dir: Path) -> int:
    """Extension point: plotting reads only results.jsonl. For now print a per-variant summary."""
    session_dir = resolve_session(args.session, bench_dir)
    records = load_results(session_dir / RESULTS_FILE)
    total = Counter(r["variant"]["name"] for r in records)
    valid = Counter(r["variant"]["name"] for r in records if r["validity"]["valid"])
    for name in sorted(total):
        print(f"{name}: {valid[name]}/{total[name]} valid runs")
    print("plot: charts are not implemented yet; this command only reads results.jsonl")
    return 0


def main(argv: list[str] | None = None) -> int:
    args = _parser().parse_args(argv)
    bench_dir = args.bench_dir or default_bench_dir()
    handler = {"run": cmd_run, "reparse": cmd_reparse, "plot": cmd_plot}[args.command]
    try:
        return handler(args, bench_dir)
    except (BenchError, AdapterError, ValueError) as exc:
        print(f"bench: error: {exc}", file=sys.stderr)
        return 2
    except Exception as exc:  # noqa: BLE001 - OSError, broken adapter import or constructor: harness error, never 1
        if os.environ.get("SAILWRIGHT_BENCH_DEBUG"):
            traceback.print_exc()
        print(f"bench: error: {type(exc).__name__}: {exc}", file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main())
