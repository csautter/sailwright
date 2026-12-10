"""Command line entry point of the benchmark harness.

Usage (from the repository root):

    python3 -m scripts.bench.bench run --matrix matrix.json --reps 5 [--adapter NAME] [--seed S] [--dry-run]
    python3 -m scripts.bench.bench reparse --session SESSION [--adapter NAME]
    python3 -m scripts.bench.bench plot --session SESSION [--out DIR] [--summary-only]
    python3 -m scripts.bench.bench overview [--markdown-only]

``python3 scripts/bench/bench.py ...`` works as well.

Exit codes: 0 when every run is valid (and for successful ``reparse`` and
``plot`` and ``overview``); 1 when ``run`` completed the whole matrix but at least one run is
invalid (the summary lists the failed run ids); 2 for usage and harness
errors, including unexpected ones (file system errors, an adapter that fails
to import or construct), reported as ``bench: error: ...`` without a
traceback. Set ``SAILWRIGHT_BENCH_DEBUG=1`` to also print the traceback of an
unexpected error. ``overview`` errors never print local paths or argument
values: they name only the published repository-relative locations and a
short reason (unexpected errors print only their type).
"""

from __future__ import annotations

import argparse
import os
import secrets
import sys
import traceback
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
    dry_run,
    load_matrix,
    load_results,
    reparse_session,
    resolve_session,
)


OVERVIEW_ERROR = "bench: error: overview: "


class _Parser(argparse.ArgumentParser):
    """argparse, except that a parser marked ``neutral`` reports errors without echoing argument values."""

    neutral = False

    def error(self, message: str):
        if self.neutral:
            self.print_usage(sys.stderr)
            self.exit(2, OVERVIEW_ERROR + "invalid arguments\n")
        super().error(message)


def _parser() -> argparse.ArgumentParser:
    parser = _Parser(prog="bench", description="Generic, adapter-based benchmark harness.")
    parser.add_argument(
        "--bench-dir",
        type=Path,
        help="output root (default: $SAILWRIGHT_BENCH_DIR or a per-user cache directory)",
    )
    sub = parser.add_subparsers(dest="command", required=True, parser_class=_Parser)

    run = sub.add_parser("run", help="run a variant matrix")
    run.add_argument("--matrix", type=Path, required=True, help="JSON matrix file")
    run.add_argument("--reps", type=int, required=True, help="repetitions per variant")
    run.add_argument("--adapter", help="adapter name or module:Class (overrides the matrix)")
    run.add_argument("--seed", type=int, help="seed for the randomized run order (default: random, recorded)")
    run.add_argument("--no-cleanup", action="store_true", help="keep the whole run directory (debugging)")
    run.add_argument(
        "--dry-run", action="store_true", help="print the command and environment of every planned run; run nothing"
    )

    reparse = sub.add_parser("reparse", help="rebuild result lines from the stored raw logs")
    reparse.add_argument("--session", required=True, help="session directory or session id")
    reparse.add_argument("--adapter", help="parse with this adapter instead of the recorded one")

    plot = sub.add_parser("plot", help="write summary.md and SVG graphs from results.jsonl")
    plot.add_argument("--session", required=True, help="session directory (or id) holding results.jsonl")
    plot.add_argument("--out", type=Path, help="output directory (default: the session directory)")
    plot.add_argument("--baseline", help="baseline variant name (default: 'baseline' or 'baseline-*')")
    plot.add_argument("--waterfall-order", help="comma-separated variant order of the waterfall graphs")
    plot.add_argument("--summary-only", action="store_true", help="write summary.md only (no matplotlib needed)")

    overview = sub.add_parser(
        "overview", help="write the published QEMU Linux build overview page and charts from every published session"
    )
    overview.add_argument("--markdown-only", action="store_true", help="write the Markdown only (no matplotlib needed)")
    overview.neutral = True
    return parser


def cmd_run(args: argparse.Namespace, bench_dir: Path) -> int:
    matrix = load_matrix(args.matrix)
    adapter_spec = args.adapter or matrix.adapter
    if not adapter_spec:
        raise BenchError("no adapter: pass --adapter or set 'adapter' in the matrix")
    if args.dry_run:
        seed = args.seed if args.seed is not None else secrets.randbelow(2**32)
        for line in dry_run(resolve_adapter(adapter_spec), matrix, args.reps, bench_dir, seed):
            print(line)
        print(f"dry run: nothing was run or created; seed {seed}, session id placeholder 'dry-run'")
        return 0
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
    """summary.md (stdlib only) and SVG graphs (matplotlib) from results.jsonl only."""
    from . import plot

    session_dir = resolve_session(args.session, bench_dir)
    out_dir = args.out or session_dir
    report = plot.build_report(load_results(session_dir / RESULTS_FILE), baseline=args.baseline)
    print(f"wrote {plot.write_summary(report, out_dir)}")
    if args.summary_only:
        return 0
    if not plot.matplotlib_available():
        raise BenchError(plot.MATPLOTLIB_HINT)
    order = [v for v in (args.waterfall_order or "").split(",") if v] or None
    for path in plot.write_graphs(report, out_dir, waterfall_order=order):
        print(f"wrote {path}")
    return 0


def _reason(exc: OSError) -> str:
    """A path-free reason for an OSError: its strerror (never ``str(exc)``, which holds the filename)."""
    return exc.strerror or type(exc).__name__


def cmd_overview(args: argparse.Namespace, bench_dir: Path | None) -> int:
    """The published overview.md (stdlib only) and overview/*.svg (matplotlib) from every published session.

    Input and output locations are fixed: the published results folder and the page next to it.
    """
    from . import overview, plot

    # Full mode checks matplotlib before writing anything and publishes the page after its
    # charts, so a failed run never leaves a page linking to charts that were not written.
    if not args.markdown_only and not plot.matplotlib_available():
        raise BenchError(plot.MATPLOTLIB_HINT)
    # OSErrors are reported by published relative name and strerror only: their filename is local.
    study_dir = overview.STUDY_DIR
    try:
        report = overview.load_overview(study_dir)
    except OSError as exc:
        raise BenchError(f"cannot read {overview.PUBLISHED_RESULTS}: {_reason(exc)}") from exc
    if not args.markdown_only:
        try:
            charts = overview.write_charts(report, study_dir)
        except OSError as exc:
            raise BenchError(f"cannot write an overview chart in {overview.PUBLISHED_CHARTS}: {_reason(exc)}") from exc
        for path in charts:
            print(f"wrote {path.relative_to(study_dir).as_posix()}")
    try:
        page = overview.write_markdown(report, study_dir, existing_charts_only=args.markdown_only)
    except OSError as exc:
        raise BenchError(f"cannot write {overview.PUBLISHED_PAGE}: {_reason(exc)}") from exc
    print(f"wrote {page.relative_to(study_dir).as_posix()}")
    return 0


def main(argv: list[str] | None = None) -> int:
    parser = _parser()
    args, unknown = parser.parse_known_args(argv)
    if unknown:
        if args.command == "overview":
            parser.print_usage(sys.stderr)
            parser.exit(2, OVERVIEW_ERROR + "unrecognized arguments\n")
        parser.error("unrecognized arguments: " + " ".join(unknown))
    # The overview reads and writes only the published study, so it never resolves the bench directory: an
    # unresolvable $SAILWRIGHT_BENCH_DIR (for example "~no-such-account/x") must not fail it with a traceback.
    bench_dir = None if args.command == "overview" else args.bench_dir or default_bench_dir()
    handler = {"run": cmd_run, "reparse": cmd_reparse, "plot": cmd_plot, "overview": cmd_overview}[args.command]
    try:
        return handler(args, bench_dir)
    except (BenchError, AdapterError, ValueError) as exc:
        if args.command == "overview" and type(exc) is not BenchError:
            # Only the overview's own BenchError messages are path-free by construction.
            return _overview_failure(exc)
        print(f"bench: error: {exc}", file=sys.stderr)
        return 2
    except Exception as exc:  # noqa: BLE001 - OSError, broken adapter import or constructor: harness error, never 1
        if args.command == "overview":
            return _overview_failure(exc)
        if os.environ.get("SAILWRIGHT_BENCH_DEBUG"):
            traceback.print_exc()
        print(f"bench: error: {type(exc).__name__}: {exc}", file=sys.stderr)
        return 2


def _overview_failure(exc: Exception) -> int:
    """An unexpected overview error, by type only: its message may hold a local path."""
    if os.environ.get("SAILWRIGHT_BENCH_DEBUG"):
        traceback.print_exc()
    print(f"{OVERVIEW_ERROR}unexpected {type(exc).__name__}", file=sys.stderr)
    return 2


if __name__ == "__main__":
    sys.exit(main())
