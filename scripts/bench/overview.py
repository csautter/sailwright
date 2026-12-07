"""Cross-session overview (``bench.py overview``).

Reads the ``results.jsonl`` of every session folder under a results
directory and writes one Markdown page plus, per platform, two SVG charts
(median time and median allocated artifact size). The Markdown needs only
the standard library; the charts need matplotlib, imported lazily through
``plot._pyplot``.

Every row is one variant of one session: a variant name used in two
sessions is two measurements and never merged. Rows reuse ``plot``'s
aggregation (valid runs only, headline metric ``total`` else ``wall_time``,
baseline detection) per session. A platform is the subject architecture and
the accelerator; inside a platform, every host, environment, OS and edition
gets its own table, so editions and hosts are never merged.

Fields a session did not record (install source, upgrade mode, APT proxy,
disk metrics) are shown as "–", never filled with a default.

Output is deterministic: stable ordering, fixed number formats, no dates,
and ``plot``'s fixed SVG settings.
"""

from __future__ import annotations

import os
import re
from collections.abc import Callable, Iterable, Mapping, Sequence
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

from . import plot
from .adapter import APT_PROXY_MODES, CLOUDIMG_UPGRADE_MODES, INSTALL_SOURCES
from .core import ARTIFACT_METRIC, REPO_ROOT, RESULTS_FILE, _is_upgrade_mode_detail, load_results

STUDY_DIR = REPO_ROOT / "docs" / "benchmarks" / "qemu-linux-build"
DEFAULT_RESULTS_DIR = STUDY_DIR / "results"
DEFAULT_OUT = STUDY_DIR / "overview.md"
SESSION_DIR_RE = re.compile(r"^(\d{4})(\d{2})(\d{2})T\d{6}Z-(.+)$")
UPGRADE_DETAIL_RE = re.compile(r"mode=([a-z]+)")
UNDETECTED_ACCELERATOR = "unknown"
ACCELERATOR_LABELS = {"kvm": "KVM", "tcg": "TCG", "hvf": "HVF", "whpx": "WHPX"}
DASH = "–"


# ----------------------------------------------------------------- model


@dataclass(frozen=True, order=True)
class Session:
    folder: str

    @property
    def label(self) -> str:
        """``2026-12-06 cp2-amd64-kvm`` from ``20261206T151726Z-cp2-amd64-kvm``; other names as they are."""
        m = SESSION_DIR_RE.match(self.folder)
        return f"{m[1]}-{m[2]}-{m[3]} {m[4]}" if m else self.folder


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
        return len(self.cell.headline)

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

    def chart_rows(self, platform: Platform) -> list[Row]:
        return [r for s in self.subjects(platform) for r in self.table(platform, s) if r.stats is not None]


# ----------------------------------------------------------------- parsing


def discover_sessions(results_dir: Path) -> list[tuple[Session, list[dict[str, Any]]]]:
    """Every session folder holding ``results.jsonl``, sorted by folder name, with its validated lines."""
    sessions = []
    for path in sorted(Path(results_dir).iterdir()):
        if path.is_dir() and (path / RESULTS_FILE).is_file():
            sessions.append((Session(path.name), load_results(path / RESULTS_FILE)))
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


def load_overview(results_dir: Path) -> Overview:
    return build_overview(discover_sessions(results_dir))


# ----------------------------------------------------------------- overview.md


def _rel(path: Path, start: Path) -> str | None:
    """``path`` relative to ``start`` when it lies inside it, else None: a link never leaves the page's folder."""
    rel = Path(os.path.relpath(Path(path).resolve(), Path(start).resolve()))
    return None if rel.parts[:1] == ("..",) else rel.as_posix()


def chart_dir(out: Path) -> Path:
    """The chart folder of page ``out``: its name without ``.md`` (``overview.md`` -> ``overview/``).

    Raises ValueError for a page name that does not end in ``.md``, whose chart folder could be the page itself.
    """
    out = Path(out)
    if out.suffix != ".md" or not out.stem:
        raise ValueError(f"--out must name a Markdown file ending in .md, got {out.name!r}")
    return out.parent / out.stem


def chart_paths(out: Path, platform: Platform) -> tuple[Path, Path]:
    svg_dir = chart_dir(out)
    return svg_dir / f"time-{platform.slug}.svg", svg_dir / f"artifact-size-{platform.slug}.svg"


def _n(row: Row) -> str:
    return f"{row.n_valid} ({row.n_invalid} invalid)" if row.n_invalid else str(row.n_valid)


def _gib(value: float | None) -> str:
    return plot._s(value / 2**30 if value is not None else None, 2)


def _marks(row: Row) -> str:
    marks = [m for m, on in (("**baseline**", row.baseline), ("**best**", row.best)) if on]
    if row.stats is not None and row.stats.n == 1:
        marks.append("single measurement")
    return "; ".join([*marks, *row.notes])


def render_overview(overview: Overview, out: Path, results_dir: Path, *, existing_charts_only: bool = False) -> str:
    """The Markdown page; links are relative to ``out``'s folder.

    With ``existing_charts_only`` (``--markdown-only``), a chart is embedded only when its file exists.
    A results folder outside the page's folder is never named: its path may hold a login or an address.
    """
    chart_dir(out)
    base = out.parent
    results_rel = _rel(results_dir, base)
    source = f"[`{results_rel}`]({results_rel}/)" if results_rel else "the results folder"
    lines = [
        "# QEMU Linux build: all sessions",
        "",
        f"Generated by `bench.py overview` from the `results.jsonl` of every session in {source}; "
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
        summary = Path(results_dir) / session.folder / plot.SUMMARY_FILE
        link = _rel(summary, base) if summary.is_file() else None
        name = f"[{session.label}]({link})" if link else session.label
        lines.append(f"| {name} | {runs} | {runs - invalid} | {invalid} |")
    lines.append("")
    if not overview.rows:
        lines.append("No results.")
        return "\n".join(lines) + "\n"
    for platform in overview.platforms():
        lines += [f"## {platform.label}", ""]
        time_svg, size_svg = chart_paths(out, platform)
        for svg, alt in ((time_svg, "Median time per variant"), (size_svg, "Median allocated artifact size per variant")):
            if not existing_charts_only or svg.is_file():
                lines += [f"![{alt}, {platform.label}]({_rel(svg, base)})", ""]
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


def write_markdown(overview: Overview, out: Path, results_dir: Path, *, existing_charts_only: bool = False) -> Path:
    out = Path(out)
    out.parent.mkdir(parents=True, exist_ok=True)
    text = render_overview(overview, out, results_dir, existing_charts_only=existing_charts_only)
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


def write_charts(overview: Overview, out: Path) -> list[Path]:
    """Two SVGs per platform; never deletes a file. Raises ImportError without matplotlib."""
    svg_dir = chart_dir(out)
    plt = plot._pyplot()
    svg_dir.mkdir(parents=True, exist_ok=True)
    written: list[Path] = []
    for platform in overview.platforms():
        time_svg, size_svg = chart_paths(out, platform)
        rows = overview.chart_rows(platform)
        if not rows:
            written.append(plot._empty(plt, time_svg, f"Median time, {platform.label}", "no valid runs"))
            written.append(plot._empty(plt, size_svg, f"Allocated artifact size, {platform.label}", "no valid runs"))
            continue
        subjects = overview.subjects(platform)
        varying = [i for i in range(4) if len({s.fields()[i] for s in subjects}) > 1]
        labels = [_chart_label(r, varying) for r in rows]
        stats = [r.stats for r in rows]
        written.append(
            _bar_chart(
                plt, rows, labels, [s.median for s in stats], "{:.0f}", time_svg,
                f"Median time per session and variant, {platform.label}",
                "median seconds (whiskers: min–max, n ≥ 2)",
                whiskers=[(s.min, s.max) if s.n >= 2 else None for s in stats],
            )
        )
        sizes = [r.artifact / 2**30 if r.artifact is not None else None for r in rows]
        written.append(
            _bar_chart(
                plt, rows, labels, sizes, "{:.2f}", size_svg,
                f"Median allocated artifact size, {platform.label}",
                f"median allocated size (GiB; {DASH}: not recorded)",
            )
        )
    return written
