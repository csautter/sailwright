"""Cross-session overview (``bench.py overview``).

Reads the ``results.jsonl`` of every session folder in the published
results folder (``docs/benchmarks/qemu-linux-build/results``) and writes the
published page ``overview.md`` next to it plus, per platform, two SVG charts
in ``overview/`` (median time and median allocated artifact size). The
locations are fixed: the command has no path options, and the page's links
are fixed names, never derived from local paths. Only folders named like a
published session (``20261206T151726Z-cp2-amd64-kvm``) are read; any other
folder is skipped with a warning that does not print its name. The Markdown needs only
the standard library; the charts need matplotlib, imported lazily through
``plot._pyplot``.

Every row is one variant of one session: a variant name used in two
sessions is two measurements and never merged. Rows reuse ``plot``'s
aggregation (valid runs only, headline metric ``total`` else ``wall_time``,
baseline detection) per session. A platform is the subject architecture and
the accelerator; inside a platform, every host, environment, OS and edition
gets its own table, so editions and hosts are never merged.

Fields a session did not record (install source, upgrade mode, APT proxy,
disk metrics, a run's time) are shown as "–", never filled with a default.

Output is deterministic: stable ordering, fixed number formats, no dates,
and ``plot``'s fixed SVG settings.
"""

from __future__ import annotations

import re
import sys
from collections.abc import Callable, Iterable, Mapping, Sequence
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

from . import plot
from .adapter import APT_PROXY_MODES, CLOUDIMG_UPGRADE_MODES, INSTALL_SOURCES
from .core import (
    ARTIFACT_METRIC,
    REPO_ROOT,
    RESULTS_FILE,
    BenchError,
    ResultsDecodeError,
    _is_upgrade_mode_detail,
    load_results,
)

PUBLISHED_STUDY = "docs/benchmarks/qemu-linux-build"
STUDY_DIR = REPO_ROOT / PUBLISHED_STUDY
RESULTS_NAME = "results"
PAGE_NAME = "overview.md"
CHART_DIR_NAME = "overview"
# Repository-relative published names: the only locations error messages may name.
PUBLISHED_RESULTS = f"{PUBLISHED_STUDY}/{RESULTS_NAME}"
PUBLISHED_PAGE = f"{PUBLISHED_STUDY}/{PAGE_NAME}"
PUBLISHED_CHARTS = f"{PUBLISHED_STUDY}/{CHART_DIR_NAME}"
SESSION_DIR_RE = re.compile(r"(\d{4})(\d{2})(\d{2})T\d{6}Z-([a-z0-9][a-z0-9-]*)")
UPGRADE_DETAIL_RE = re.compile(r"mode=([a-z]+)")
UNDETECTED_ACCELERATOR = "unknown"
ACCELERATOR_LABELS = {"kvm": "KVM", "tcg": "TCG", "hvf": "HVF", "whpx": "WHPX"}
DASH = "–"


# ----------------------------------------------------------------- model


@dataclass(frozen=True, order=True)
class Session:
    """A session folder named like a published session; any other name raises ValueError."""

    folder: str

    def __post_init__(self) -> None:
        if not is_session_folder(self.folder):
            raise ValueError("not a session folder name")

    @property
    def label(self) -> str:
        """``2026-12-06 cp2-amd64-kvm`` from ``20261206T151726Z-cp2-amd64-kvm``."""
        m = SESSION_DIR_RE.fullmatch(self.folder)
        return f"{m[1]}-{m[2]}-{m[3]} {m[4]}"


def is_session_folder(name: str) -> bool:
    return SESSION_DIR_RE.fullmatch(name) is not None


@dataclass(frozen=True, order=True)
class Platform:
    arch: str
    accelerator: str

    @property
    def label(self) -> str:
        return f"{self.arch} / {ACCELERATOR_LABELS.get(self.accelerator, self.accelerator)}"

    @property
    def slug(self) -> str:
        return plot._slug(f"{self.arch}-{self.accelerator}")


@dataclass(frozen=True, order=True)
class Subject:
    """One table inside a platform: never merged with another host, environment, OS or edition."""

    host: str
    environment: str
    os: str
    edition: str

    def fields(self) -> tuple[str, ...]:
        return (self.os, self.edition or DASH, self.host, self.environment)


@dataclass
class Row:
    session: Session
    platform: Platform
    subject: Subject
    cell: plot.Cell
    install_source: str
    upgrade: str
    apt_proxy: str
    baseline: bool
    notes: list[str] = field(default_factory=list)
    best: bool = False

    @property
    def variant(self) -> str:
        return self.cell.variant

    @property
    def stats(self) -> plot.Stats | None:
        return plot.Stats(self.cell.headline) if self.cell.headline else None

    @property
    def artifact(self) -> float | None:
        return self.cell.median_size(ARTIFACT_METRIC)

    @property
    def n_valid(self) -> int:
        """Valid runs, with or without a headline time."""
        return self.cell.runs - len(self.cell.invalid)

    @property
    def n_invalid(self) -> int:
        return len(self.cell.invalid)

    def sort_key(self) -> tuple[str, bool, str]:
        return (self.session.folder, not self.baseline, self.variant)


@dataclass
class Overview:
    sessions: list[tuple[Session, int, int]]  # (session, runs, invalid runs)
    rows: list[Row]

    def platforms(self) -> list[Platform]:
        return sorted({r.platform for r in self.rows})

    def subjects(self, platform: Platform) -> list[Subject]:
        return sorted({r.subject for r in self.rows if r.platform == platform})

    def table(self, platform: Platform, subject: Subject) -> list[Row]:
        return sorted((r for r in self.rows if r.platform == platform and r.subject == subject), key=Row.sort_key)

    def valid_rows(self, platform: Platform) -> list[Row]:
        """Rows with at least one valid run, in table order: the rows of the artifact chart."""
        return [r for s in self.subjects(platform) for r in self.table(platform, s) if r.n_valid]

    def timed_rows(self, platform: Platform) -> list[Row]:
        """Rows with a headline time, in table order: the rows of the time chart."""
        return [r for r in self.valid_rows(platform) if r.stats is not None]


# ----------------------------------------------------------------- parsing


def discover_sessions(results_dir: Path) -> list[tuple[Session, list[dict[str, Any]]]]:
    """Every session folder holding ``results.jsonl``, sorted by folder name, with its validated lines.

    Folders not named like a session are skipped with a warning on stderr that never names them:
    a local folder name may hold a login or an address. An invalid result file raises BenchError
    naming only the session folder (it matches the session pattern) and the line, never a value.
    """
    sessions = []
    skipped = 0
    for path in sorted(Path(results_dir).iterdir()):
        if not path.is_dir():
            continue
        if not is_session_folder(path.name):
            skipped += 1
        elif (path / RESULTS_FILE).is_file():
            try:
                records = load_results(path / RESULTS_FILE)
            except ResultsDecodeError as exc:
                raise BenchError(f"{PUBLISHED_RESULTS}/{path.name}/{RESULTS_FILE} line {exc.lineno} is not JSON") from exc
            except BenchError as exc:
                raise BenchError(
                    f"{PUBLISHED_RESULTS}/{path.name}/{RESULTS_FILE} does not match the result schema"
                ) from exc
            sessions.append((Session(path.name), records))
    if skipped:
        noun = "folder that does" if skipped == 1 else "folders that do"
        print(f"bench: warning: skipped {skipped} {noun} not match the session naming pattern", file=sys.stderr)
    return sessions


def install_source_of(record: Mapping[str, Any]) -> str | None:
    """The recorded install source, or None for sessions that did not record it."""
    source = record.get("install_source")
    return source if source in INSTALL_SOURCES else None


def apt_proxy_of(record: Mapping[str, Any]) -> str | None:
    mode = record.get("apt_proxy")
    return mode if mode in APT_PROXY_MODES else None


def upgrade_mode_of(record: Mapping[str, Any]) -> str | None:
    """The effective mode from a passing ``cloudimg.upgrade`` check, else the requested switch, else None."""
    for check in record["validity"]["checks"]:
        if check.get("passed") and _is_upgrade_mode_detail(check):
            m = UPGRADE_DETAIL_RE.match(check["detail"])
            if m:
                return m[1]
    mode = record["variant"]["switches"].get("perf_cloudimg_upgrade")
    return mode if mode in CLOUDIMG_UPGRADE_MODES else None


def _joined(records: Iterable[Mapping[str, Any]], get: Callable[[Mapping[str, Any]], str | None]) -> str:
    """The distinct values of a field over a cell's runs; "–" stands for runs that did not record it."""
    return " / ".join(sorted({get(r) or DASH for r in records})) or DASH


def _resolve_accelerator(record: dict[str, Any]) -> dict[str, Any]:
    """An invalid run without a detected accelerator, as the accelerator it explicitly requested.

    The overview places such a run in the row of the requested accelerator, so a variant
    with a valid and an undetected repetition stays one row. ``plot`` keeps its grouping.
    """
    if record["accelerator"] != UNDETECTED_ACCELERATOR or record["validity"]["valid"]:
        return record
    requested = str(record["variant"]["switches"].get("accelerator") or "")
    if requested in ("", "auto", UNDETECTED_ACCELERATOR):
        return record
    return {**record, "accelerator": requested}


def build_overview(sessions: Sequence[tuple[Session, Sequence[dict[str, Any]]]]) -> Overview:
    rows: list[Row] = []
    summary: list[tuple[Session, int, int]] = []
    for session, records in sorted(sessions, key=lambda s: s[0]):
        resolved = [_resolve_accelerator(r) for r in records]
        undetected = {id(r) for r, o in zip(resolved, records) if r is not o}
        report = plot.build_report(resolved)
        by_cell: dict[tuple[plot.Group, str], list[dict[str, Any]]] = {}
        for record in resolved:
            by_cell.setdefault((plot.group_of(record), record["variant"]["name"]), []).append(record)
        invalid = 0
        for (group, variant), cell in sorted(report.cells.items()):
            cell_records = by_cell[group, variant]
            invalid += len(cell.invalid)
            platform = Platform(group.arch, group.accelerator)
            notes = ["accelerator not detected"] if any(id(r) in undetected for r in cell_records) else []
            # Metadata of a measured row describes its valid runs, like its statistics; an
            # invalid-only row keeps what its attempts recorded or requested.
            meta = [r for r in cell_records if r["validity"]["valid"]] or cell_records
            if cell.headline_metric == {"wall_time"}:
                notes.append("wall time")
            elif len(cell.headline_metric) > 1:
                notes.append("mixed total/wall time")
            rows.append(
                Row(
                    session=session,
                    platform=platform,
                    subject=Subject(group.host, group.environment, group.os, group.edition),
                    cell=cell,
                    install_source=_joined(meta, install_source_of),
                    upgrade=_joined(meta, upgrade_mode_of),
                    apt_proxy=_joined(meta, apt_proxy_of),
                    baseline=report.baselines.get(group) == variant,
                    notes=notes,
                )
            )
        summary.append((session, report.total_runs, invalid))
    overview = Overview(summary, rows)
    for platform in overview.platforms():
        for subject in overview.subjects(platform):
            measured = [r for r in overview.table(platform, subject) if r.stats is not None]
            if len(measured) >= 2:
                min(measured, key=lambda r: (r.stats.median, r.session.folder, r.variant)).best = True
    return overview


def load_overview(study_dir: Path | None = None) -> Overview:
    """The overview of the results folder of ``study_dir`` (default: the published study; tests pass a copy)."""
    return build_overview(discover_sessions(Path(study_dir or STUDY_DIR) / RESULTS_NAME))


# ----------------------------------------------------------------- overview.md


def chart_names(platform: Platform) -> tuple[str, str]:
    """The time and artifact chart files of a platform, inside ``overview/``."""
    return f"time-{platform.slug}.svg", f"artifact-size-{platform.slug}.svg"


def _n(row: Row) -> str:
    return f"{row.n_valid} ({row.n_invalid} invalid)" if row.n_invalid else str(row.n_valid)


def _gib(value: float | None) -> str:
    return plot._s(value / 2**30 if value is not None else None, 2)


def _marks(row: Row) -> str:
    marks = [m for m, on in (("**baseline**", row.baseline), ("**best**", row.best)) if on]
    if row.n_valid == 1:
        marks.append("single measurement")
    return "; ".join([*marks, *row.notes])


def render_overview(overview: Overview, study_dir: Path | None = None, *, existing_charts_only: bool = False) -> str:
    """The Markdown page ``overview.md`` of ``study_dir`` (default: the published study).

    Links are fixed relative names (``results/``, ``results/<session>/summary.md``, ``overview/<chart>``);
    ``study_dir`` only decides which summaries and, with ``existing_charts_only`` (``--markdown-only``),
    which charts exist.
    """
    study_dir = Path(study_dir or STUDY_DIR)
    lines = [
        "# QEMU Linux build: all sessions",
        "",
        "Generated by `bench.py overview` from the `results.jsonl` of every session in "
        f"[`{RESULTS_NAME}`]({RESULTS_NAME}/); "
        "do not edit by hand. "
        "Regenerate it from the repository root with "
        "`.venv-bench/bin/python -m scripts.bench.bench overview` "
        "(`python3 -m scripts.bench.bench overview --markdown-only` updates this page without the charts).",
        "",
        "- Statistics use valid runs only. n counts the valid runs; invalid runs are counted "
        "in parentheses and never enter a median.",
        "- Time: median, minimum and maximum of the `total` phase in seconds (`wall_time` when a run has no "
        "`total`, noted per row). Artifact: median allocated size (`artifact_size`) of the finished image in GiB.",
        "- Each row is one variant of one session. Variants with the same name in different sessions "
        "are separate measurements and are never merged.",
        "- **baseline**: the session's baseline variant (`baseline` or `baseline-*`), as in its summary. "
        "**best**: the lowest median time in a table with at least two measured rows; ties go to the earlier "
        "session, then the variant name.",
        "- Platforms (architecture and accelerator) are separated; within a platform each OS, edition, host and "
        "environment has its own table.",
        "- –: the session did not record the value, or the row has no valid run. Values are never "
        "filled in with defaults; the study README explains the upgrade mode of older cloud image rows.",
        "",
        "## Sessions",
        "",
        "| Session | Runs | Valid | Invalid |",
        "|---|---:|---:|---:|",
    ]
    for session, runs, invalid in overview.sessions:
        exists = (study_dir / RESULTS_NAME / session.folder / plot.SUMMARY_FILE).is_file()
        link = f"{RESULTS_NAME}/{session.folder}/{plot.SUMMARY_FILE}"
        name = f"[{session.label}]({link})" if exists else session.label
        lines.append(f"| {name} | {runs} | {runs - invalid} | {invalid} |")
    lines.append("")
    if not overview.rows:
        lines.append("No results.")
        return "\n".join(lines) + "\n"
    for platform in overview.platforms():
        lines += [f"## {platform.label}", ""]
        time_svg, size_svg = chart_names(platform)
        for svg, alt in ((time_svg, "Median time per variant"), (size_svg, "Median allocated artifact size per variant")):
            if not existing_charts_only or (study_dir / CHART_DIR_NAME / svg).is_file():
                lines += [f"![{alt}, {platform.label}]({CHART_DIR_NAME}/{svg})", ""]
        for subject in overview.subjects(platform):
            lines += [f"### {' · '.join(subject.fields())}", ""]
            lines.append(
                "| Session | Variant | Install source | Upgrade mode | APT proxy | n | Median (s) | Min (s) | Max (s) "
                "| Artifact (GiB) | Note |"
            )
            lines.append("|---|---|---|---|---|---:|---:|---:|---:|---:|---|")
            for row in overview.table(platform, subject):
                st = row.stats
                lines.append(
                    f"| {row.session.label} | `{row.variant}` | {row.install_source} | {row.upgrade} | {row.apt_proxy} "
                    f"| {_n(row)} | {plot._s(st.median if st else None)} | {plot._s(st.min if st else None)} "
                    f"| {plot._s(st.max if st else None)} | {_gib(row.artifact)} | {_marks(row)} |"
                )
            lines.append("")
    return "\n".join(lines).rstrip("\n") + "\n"


def write_markdown(overview: Overview, study_dir: Path | None = None, *, existing_charts_only: bool = False) -> Path:
    out = Path(study_dir or STUDY_DIR) / PAGE_NAME
    text = render_overview(overview, study_dir, existing_charts_only=existing_charts_only)
    out.write_text(text, encoding="utf-8")
    return out


# ----------------------------------------------------------------- charts


def _chart_label(row: Row, varying: Sequence[int]) -> str:
    label = f"{row.session.label} · {row.variant}"
    fields = row.subject.fields()
    return f"{label} ({' · '.join(fields[i] for i in varying)})" if varying else label


def _colors(rows: Sequence[Row]) -> list[str]:
    return [plot.PALETTE[2] if r.best else plot.PALETTE[1] if r.baseline else plot.PALETTE[0] for r in rows]


def _legend(ax, rows: Sequence[Row]) -> None:
    from matplotlib.patches import Patch

    kinds = [("best time", plot.PALETTE[2], any(r.best for r in rows))]
    kinds.append(("baseline", plot.PALETTE[1], any(r.baseline and not r.best for r in rows)))
    kinds.append(("other", plot.PALETTE[0], any(not r.baseline and not r.best for r in rows)))
    handles = [Patch(color=color, label=label) for label, color, present in kinds if present]
    ax.legend(handles=handles, loc="upper left", bbox_to_anchor=(1, 1), frameon=False)


def _bar_chart(plt, rows: Sequence[Row], labels: Sequence[str], values: Sequence[float | None], fmt: str, path: Path,
               title: str, xlabel: str, whiskers: Sequence[tuple[float, float] | None] | None = None) -> Path:
    fig, ax = plt.subplots(figsize=(8, 0.35 * len(rows) + 1.4))
    y = range(len(rows))
    ax.barh(y, [v or 0.0 for v in values], color=_colors(rows), height=0.6)
    for i, value in enumerate(values):
        if whiskers and whiskers[i] is not None:
            low, high = whiskers[i]
            ax.errorbar([value], [i], xerr=[[value - low], [high - value]], fmt="none", ecolor="#333333", capsize=3)
        ax.text(max(value or 0.0, whiskers[i][1] if whiskers and whiskers[i] else 0.0), i,
                f" {fmt.format(value)}" if value is not None else f" {DASH}", va="center")
    ax.set_yticks(list(y), list(labels))
    ax.invert_yaxis()
    ax.margins(x=0.12)
    ax.set_xlabel(xlabel)
    ax.set_title(title)
    _legend(ax, rows)
    return plot._save(plt, fig, path)


def write_charts(overview: Overview, study_dir: Path | None = None) -> list[Path]:
    """Two SVGs per platform in ``overview/`` of ``study_dir``; never deletes a file.

    Raises ImportError without matplotlib.
    """
    svg_dir = Path(study_dir or STUDY_DIR) / CHART_DIR_NAME
    plt = plot._pyplot()
    svg_dir.mkdir(parents=True, exist_ok=True)
    written: list[Path] = []
    for platform in overview.platforms():
        time_svg, size_svg = (svg_dir / name for name in chart_names(platform))
        subjects = overview.subjects(platform)
        varying = [i for i in range(4) if len({s.fields()[i] for s in subjects}) > 1]
        timed = overview.timed_rows(platform)
        if timed:
            stats = [r.stats for r in timed]
            written.append(
                _bar_chart(
                    plt, timed, [_chart_label(r, varying) for r in timed], [s.median for s in stats], "{:.0f}",
                    time_svg, f"Median time per session and variant, {platform.label}",
                    "median seconds (whiskers: min–max, n ≥ 2)",
                    whiskers=[(s.min, s.max) if s.n >= 2 else None for s in stats],
                )
            )
        valid = overview.valid_rows(platform)
        if not timed:
            message = "no timed runs" if valid else "no valid runs"
            written.append(plot._empty(plt, time_svg, f"Median time, {platform.label}", message))
        if not valid:
            written.append(plot._empty(plt, size_svg, f"Allocated artifact size, {platform.label}", "no valid runs"))
            continue
        sizes = [r.artifact / 2**30 if r.artifact is not None else None for r in valid]
        written.append(
            _bar_chart(
                plt, valid, [_chart_label(r, varying) for r in valid], sizes, "{:.2f}", size_svg,
                f"Median allocated artifact size, {platform.label}",
                f"median allocated size (GiB; {DASH}: not recorded)",
            )
        )
    return written
