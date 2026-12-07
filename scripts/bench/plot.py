"""Summary and graphs from ``results.jsonl`` (``bench.py plot``).

Reads only the validated result lines. ``summary.md`` needs nothing beyond
the standard library; the graphs need matplotlib, which is imported lazily
inside ``write_graphs`` so the core and the adapters import without it.

Statistics use valid runs only. A run belongs to a *group*: host label,
environment, subject (os, arch, edition) and accelerator. Within a group the
baseline is the variant named by ``--baseline`` or, by default, the variant
named ``baseline`` or starting with ``baseline-``. The headline metric is the
``total`` phase when a run has it, else the core's ``wall_time``; speedup is
baseline median / variant median of that metric.

Output is deterministic: stable ordering, no dates, fixed fonts and a fixed
SVG hash salt, so regenerated files only change when the data changes.
"""

from __future__ import annotations

import re
import statistics
from collections.abc import Iterable, Sequence
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

from .core import ARTIFACT_APPARENT_METRIC, ARTIFACT_METRIC, PHASE_METRIC, RUN_DIR_PEAK_METRIC, WALL_METRIC
from .disk import INPUT_CACHE_APT_METRIC, INPUT_CACHE_CLOUDIMG_METRIC, INPUT_CACHE_ISO_METRIC

SUMMARY_FILE = "summary.md"
TOTAL_PHASE = "total"
OTHER_PHASE = "other"
DISK_METRIC_LABELS = {
    ARTIFACT_METRIC: "Allocated artifact",
    ARTIFACT_APPARENT_METRIC: "Apparent artifact",
    RUN_DIR_PEAK_METRIC: "Peak run dir",
    INPUT_CACHE_ISO_METRIC: "ISO cache",
    INPUT_CACHE_CLOUDIMG_METRIC: "Cloud image cache",
    INPUT_CACHE_APT_METRIC: "APT cache",
}
MATPLOTLIB_HINT = (
    "graphs need matplotlib in a virtual environment: "
    "python3 -m venv .venv-bench && .venv-bench/bin/pip install matplotlib==3.11.2, "
    "then run the plot command with .venv-bench/bin/python"
)


# ----------------------------------------------------------------- aggregation


@dataclass(frozen=True, order=True)
class Group:
    host: str
    environment: str
    os: str
    arch: str
    edition: str
    accelerator: str

    @property
    def label(self) -> str:
        parts = [self.os, self.edition, self.arch, self.accelerator] if self.edition else [self.os, self.arch, self.accelerator]
        return "-".join(parts)

    @property
    def slug(self) -> str:
        return _slug(f"{self.host}-{self.environment}-{self.label}")


@dataclass
class Stats:
    values: list[float]

    @property
    def n(self) -> int:
        return len(self.values)

    @property
    def median(self) -> float:
        return statistics.median(self.values)

    @property
    def min(self) -> float:
        return min(self.values)

    @property
    def max(self) -> float:
        return max(self.values)


@dataclass
class Cell:
    """All runs of one variant in one group."""

    group: Group
    variant: str
    runs: int = 0
    invalid: list[tuple[str, list[str]]] = field(default_factory=list)
    headline: list[float] = field(default_factory=list)
    headline_metric: set[str] = field(default_factory=set)
    phases: dict[str, list[float]] = field(default_factory=dict)
    other: list[float] = field(default_factory=list)
    disk_sizes: dict[str, list[float]] = field(default_factory=dict)

    def median_size(self, name: str) -> float | None:
        values = self.disk_sizes.get(name)
        return statistics.median(values) if values else None


@dataclass
class Report:
    cells: dict[tuple[Group, str], Cell]
    phase_order: list[str]
    baselines: dict[Group, str]
    total_runs: int
    single_sample: bool

    def groups(self) -> list[Group]:
        return sorted({g for g, _ in self.cells})

    def variants(self, group: Group | None = None) -> list[str]:
        names = {v for g, v in self.cells if group is None or g == group}
        return sorted(names, key=lambda v: (v != self.baselines.get(group), v)) if group else sorted(names)

    def cell(self, group: Group, variant: str) -> Cell | None:
        return self.cells.get((group, variant))

    def headline(self, group: Group, variant: str) -> Stats | None:
        cell = self.cell(group, variant)
        return Stats(cell.headline) if cell and cell.headline else None

    def speedup(self, group: Group, variant: str) -> float | None:
        base_name = self.baselines.get(group)
        if base_name is None:
            return None
        base = self.headline(group, base_name)
        this = self.headline(group, variant)
        if base is None or this is None or this.median <= 0:
            return None
        return base.median / this.median


def _slug(text: str) -> str:
    return re.sub(r"[^A-Za-z0-9._-]+", "_", text).strip("_") or "x"


def is_default_baseline(name: str) -> bool:
    return name == "baseline" or name.startswith("baseline-")


def group_of(record: dict[str, Any]) -> Group:
    """The group of a result line: host label, environment, subject and accelerator."""
    s = record["subject"]
    return Group(
        host=record["host"]["label"],
        environment=record["environment"],
        os=s["os"],
        arch=s["arch"],
        edition=s.get("edition") or "",
        accelerator=record["accelerator"],
    )


def _merge_order(order: list[str], seen: Sequence[str]) -> None:
    """Add phases in the order a run reports them, each after its predecessor in that run."""
    previous = None
    for name in seen:
        if name not in order:
            order.insert(order.index(previous) + 1 if previous is not None else 0, name)
        previous = name


def build_report(records: Iterable[dict[str, Any]], baseline: str | None = None) -> Report:
    cells: dict[tuple[Group, str], Cell] = {}
    phase_order: list[str] = []
    total_runs = 0
    single = True
    for r in records:
        total_runs += 1
        single = single and bool(r.get("single_sample"))
        group = group_of(r)
        name = r["variant"]["name"]
        cell = cells.setdefault((group, name), Cell(group, name))
        cell.runs += 1
        if not r["validity"]["valid"]:
            cell.invalid.append((r["run_id"], list(r["validity"]["failed_checks"])))
            continue
        phases: dict[str, float] = {}
        wall = None
        for m in r["metrics"]:
            if m["name"] == PHASE_METRIC and "phase" in m:
                phases[m["phase"]] = float(m["value"])
            elif m["name"] == WALL_METRIC:
                wall = float(m["value"])
            elif m["name"] in DISK_METRIC_LABELS and m["unit"] == "bytes":
                cell.disk_sizes.setdefault(m["name"], []).append(float(m["value"]))
        _merge_order(phase_order, [p for p in phases if p != TOTAL_PHASE])
        headline = phases.get(TOTAL_PHASE, wall)
        if headline is not None:
            cell.headline.append(headline)
            cell.headline_metric.add("total" if TOTAL_PHASE in phases else "wall_time")
            known = sum(value for phase, value in phases.items() if phase != TOTAL_PHASE)
            cell.other.append(max(0.0, headline - known))
        for k, v in phases.items():
            cell.phases.setdefault(k, []).append(v)

    baselines: dict[Group, str] = {}
    for group, name in sorted(cells):
        if (baseline is not None and name == baseline) or (baseline is None and is_default_baseline(name)):
            baselines.setdefault(group, name)
    return Report(cells, phase_order, baselines, total_runs, single)


# ----------------------------------------------------------------- summary.md


def _s(value: float | None, digits: int = 0) -> str:
    if value is None:
        return "–"
    return f"{value:.{digits}f}"


def render_summary(report: Report) -> str:
    out = ["# Benchmark summary", ""]
    out.append(
        "Generated by `bench.py plot` from `results.jsonl`. Statistics use valid runs only. "
        "The time is the `total` phase (`wall_time` when a run has no `total`), in seconds. "
        "Speedup = baseline median / variant median within the same host, environment, subject and accelerator."
    )
    out.append("")
    invalid = sum(len(c.invalid) for c in report.cells.values())
    out.append(f"Runs: {report.total_runs} ({report.total_runs - invalid} valid, {invalid} invalid).")
    if report.single_sample:
        out.append("")
        out.append("**Single measurement (n = 1):** no spread is available; treat differences as indicative only.")
    out.append("")
    if not report.cells:
        out.append("No results.")
        return "\n".join(out) + "\n"

    for group in report.groups():
        out.append(f"## {group.host} · {group.environment} · {group.label}")
        out.append("")
        baseline = report.baselines.get(group)
        out.append(f"Baseline: `{baseline}`." if baseline else "Baseline: none in this group, no speedup.")
        out.append("")
        cells = [report.cells[group, v] for v in report.variants(group)]
        extra_sizes = [
            name for name in DISK_METRIC_LABELS if name != ARTIFACT_METRIC and any(name in cell.disk_sizes for cell in cells)
        ]
        size_names = [ARTIFACT_METRIC, *extra_sizes]
        size_labels = [DISK_METRIC_LABELS[name] for name in size_names] if extra_sizes else ["Artifact"]
        size_columns = "".join(f"{label} (MiB) | " for label in size_labels)
        out.append(f"| Variant | n | Median (s) | Min (s) | Max (s) | Speedup | {size_columns}Note |")
        out.append("|---|---:|---:|---:|---:|---:|" + "---:|" * len(size_names) + "---|")
        for cell in cells:
            variant = cell.variant
            st = report.headline(group, variant)
            sp = report.speedup(group, variant)
            notes = []
            if st is not None and st.n == 1:
                notes.append("single measurement")
            if cell.invalid:
                notes.append(f"{len(cell.invalid)} invalid")
            if cell.headline_metric == {"wall_time"}:
                notes.append("wall time")
            elif len(cell.headline_metric) > 1:
                notes.append("mixed total/wall time")
            medians = (cell.median_size(name) for name in size_names)
            sizes = " | ".join(_s(size / 2**20 if size is not None else None) for size in medians)
            out.append(
                f"| `{variant}` | {st.n if st else 0} | {_s(st.median if st else None)} | {_s(st.min if st else None)} "
                f"| {_s(st.max if st else None)} | {_s(sp, 2) if sp is not None else '–'} | {sizes} | {'; '.join(notes)} |"
            )
        out.append("")
        phases = [p for p in report.phase_order if any(p in (report.cell(group, v) or Cell(group, v)).phases for v in report.variants(group))]
        if phases:
            out.append("Phase medians (s):")
            out.append("")
            out.append("| Variant | " + " | ".join(f"`{p}`" for p in phases) + " |")
            out.append("|---|" + "---:|" * len(phases))
            for variant in report.variants(group):
                cell = report.cell(group, variant)
                assert cell is not None
                row = [_s(statistics.median(cell.phases[p])) if p in cell.phases else "–" for p in phases]
                out.append(f"| `{variant}` | " + " | ".join(row) + " |")
            out.append("")
        invalid_rows = [(v, run, checks) for v in report.variants(group) for run, checks in report.cell(group, v).invalid]
        if invalid_rows:
            out.append("Invalid runs:")
            out.append("")
            for _v, run, checks in invalid_rows:
                out.append(f"- `{run}`: {', '.join(f'`{c}`' for c in checks) or 'no failed check recorded'}")
            out.append("")
    return "\n".join(out).rstrip("\n") + "\n"


def write_summary(report: Report, out_dir: Path) -> Path:
    path = Path(out_dir) / SUMMARY_FILE
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(render_summary(report), encoding="utf-8")
    return path


# ----------------------------------------------------------------- graphs


def matplotlib_available() -> bool:
    try:
        import matplotlib  # noqa: F401
    except ImportError:
        return False
    return True


def _pyplot():
    import matplotlib

    matplotlib.use("Agg")
    matplotlib.rcParams.update(
        {
            "svg.hashsalt": "sailwright-bench",
            "svg.fonttype": "none",
            "font.family": "DejaVu Sans",
            "font.size": 9,
            "axes.spines.top": False,
            "axes.spines.right": False,
        }
    )
    import matplotlib.pyplot as plt

    return plt


# A fixed, colour-blind friendly palette (Okabe-Ito), cycled for phases.
PALETTE = ("#0072B2", "#E69F00", "#009E73", "#CC79A7", "#56B4E9", "#D55E00", "#F0E442", "#000000", "#999999")
SVG_METADATA = {"Date": None, "Creator": None}


def _save(plt, fig, path: Path) -> Path:
    fig.savefig(path, format="svg", metadata=SVG_METADATA, bbox_inches="tight")
    plt.close(fig)
    return path


def _empty(plt, path: Path, title: str, message: str) -> Path:
    fig, ax = plt.subplots(figsize=(6, 1.6))
    ax.set_axis_off()
    ax.set_title(title)
    ax.text(0.5, 0.5, message, ha="center", va="center", transform=ax.transAxes)
    return _save(plt, fig, path)


def plot_phases(plt, report: Report, out_dir: Path) -> list[Path]:
    """Per host: stacked median phase durations per group/variant, min-max of the total when n >= 2."""
    paths = []
    for host in sorted({g.host for g in report.groups()}):
        rows = [(g, v) for g in report.groups() if g.host == host for v in report.variants(g)]
        rows = [(g, v) for g, v in rows if report.headline(g, v) is not None]
        path = out_dir / f"phases-{_slug(host)}.svg"
        if not rows:
            paths.append(_empty(plt, path, f"Phases on {host}", "no valid runs"))
            continue
        fig, ax = plt.subplots(figsize=(8, 0.5 * len(rows) + 1.6))
        labels = [f"{v}\n{g.environment} · {g.label}" for g, v in rows]
        y = list(range(len(rows)))
        left = [0.0] * len(rows)
        for i, phase in enumerate([*report.phase_order, OTHER_PHASE]):
            widths = []
            for g, v in rows:
                cell = report.cell(g, v)
                values = cell.other if phase == OTHER_PHASE else cell.phases.get(phase)
                widths.append(statistics.median(values) if values else 0.0)
            if not any(widths):
                continue
            ax.barh(y, widths, left=left, color=PALETTE[i % len(PALETTE)], label=phase, height=0.6)
            left = [a + b for a, b in zip(left, widths)]
        for j, (g, v) in enumerate(rows):
            st = report.headline(g, v)
            if st.n >= 2:
                ax.errorbar(
                    [st.median], [j], xerr=[[st.median - st.min], [st.max - st.median]], fmt="none", ecolor="#333333", capsize=3
                )
        ax.set_yticks(y, labels)
        ax.invert_yaxis()
        ax.set_xlabel("median seconds (bars: phases; whiskers: min–max of the total, n ≥ 2)")
        ax.set_title(f"Build phases on {host}")
        ax.legend(loc="upper center", bbox_to_anchor=(0.5, -0.12 - 0.02 * len(rows)), ncol=5, frameon=False)
        paths.append(_save(plt, fig, path))
    return paths


def plot_ablation(plt, report: Report, out_dir: Path) -> Path:
    """Speedup of every non-baseline variant against its group's baseline, sorted."""
    path = out_dir / "ablation.svg"
    rows = []
    for g in report.groups():
        for v in report.variants(g):
            sp = report.speedup(g, v)
            if v != report.baselines.get(g) and sp is not None:
                rows.append((sp, f"{v} ({g.host} · {g.label})"))
    if not rows:
        return _empty(plt, path, "Speedup vs baseline", "no variants besides the baseline yet")
    rows.sort(key=lambda r: (-r[0], r[1]))
    fig, ax = plt.subplots(figsize=(8, 0.4 * len(rows) + 1.4))
    colors = [PALETTE[2] if sp >= 1 else PALETTE[5] for sp, _ in rows]
    ax.barh(range(len(rows)), [sp for sp, _ in rows], color=colors, height=0.6)
    ax.axvline(1.0, color="#333333", linewidth=0.8)
    ax.set_yticks(range(len(rows)), [label for _, label in rows])
    ax.invert_yaxis()
    ax.set_xlabel("speedup (baseline median / variant median; > 1 is faster)")
    ax.set_title("Speedup vs baseline")
    return _save(plt, fig, path)


def plot_waterfall(plt, report: Report, out_dir: Path, order: Sequence[str] | None = None) -> list[Path]:
    """Per group: median time of each variant in the given order, as steps from the first one."""
    paths = []
    for g in report.groups():
        names = [v for v in report.variants(g) if report.headline(g, v) is not None]
        if order:
            names = [v for v in order if v in names]
        path = out_dir / f"waterfall-{g.slug}.svg"
        if not names:
            paths.append(_empty(plt, path, f"Waterfall {g.label}", "no valid runs for the selected variants"))
            continue
        medians = [report.headline(g, v).median for v in names]
        fig, ax = plt.subplots(figsize=(max(4.0, 1.1 * len(names) + 2), 3.6))
        prev = None
        for i, m in enumerate(medians):
            if prev is None:
                ax.bar(i, m, color=PALETTE[0], width=0.6)
            else:
                low, high = sorted((prev, m))
                ax.bar(i, high - low, bottom=low, color=PALETTE[2] if m <= prev else PALETTE[5], width=0.6)
            ax.text(i, m, f"{m:.0f} s", ha="center", va="bottom")
            prev = m
        ax.set_xticks(range(len(names)), names, rotation=30, ha="right")
        ax.set_ylabel("median seconds")
        ax.set_title(f"Cumulative steps, {g.label}\n{g.host} · {g.environment}")
        paths.append(_save(plt, fig, path))
    return paths


def _host_row(group: Group) -> str:
    return f"{group.host} · {group.environment}"


def heatmap_grid(report: Report) -> tuple[list[str], list[str], list[list[float | None]]]:
    """``(rows, columns, medians)`` of the heatmap: host x variant.

    A cell never mixes groups. When one host runs a variant name in more than
    one subject/accelerator group (an ``auto`` variant with KVM and TCG runs),
    that variant gets one column per group, labelled ``<variant> (<group>)``.
    """
    groups = report.groups()
    rows = sorted({_host_row(g) for g in groups})
    columns: list[tuple[str, str, list[Group]]] = []  # (label, variant, groups)
    for v in report.variants():
        with_v = [g for g in groups if report.cell(g, v) is not None]
        per_row: dict[str, set[Group]] = {}
        for g in with_v:
            per_row.setdefault(_host_row(g), set()).add(g)
        if any(len(gs) > 1 for gs in per_row.values()):
            for label in sorted({g.label for g in with_v}):
                columns.append((f"{v} ({label})", v, [g for g in with_v if g.label == label]))
        else:
            columns.append((v, v, with_v))
    grid: list[list[float | None]] = []
    for h in rows:
        row: list[float | None] = []
        for _label, variant, col_groups in columns:
            # At most one group per host row and column, so no cross-group median.
            stats = [x for g in col_groups if _host_row(g) == h and (x := report.headline(g, variant)) is not None]
            row.append(stats[0].median if stats else None)
        grid.append(row)
    return rows, [label for label, _v, _g in columns], grid


def plot_heatmap(plt, report: Report, out_dir: Path) -> Path:
    """Host x variant: median time, annotated; groups are never merged into one cell."""
    path = out_dir / "heatmap.svg"
    hosts, variants, grid = heatmap_grid(report)
    if not any(x is not None for row in grid for x in row):
        return _empty(plt, path, "Median time per host and variant", "no valid runs")
    import matplotlib.colors as mcolors
    from matplotlib import colormaps
    from matplotlib.patches import Rectangle

    present = [x for row in grid for x in row if x is not None]
    norm = mcolors.Normalize(vmin=min(present), vmax=max(present) if max(present) > min(present) else min(present) + 1)
    cmap = colormaps["viridis_r"]
    fig, ax = plt.subplots(figsize=(1.3 * len(variants) + 3, 0.6 * len(hosts) + 1.8))
    # Vector rectangles instead of imshow, and no colour bar (cells carry their
    # values): matplotlib embeds both as raster images in the SVG.
    for i, row in enumerate(grid):
        for j, x in enumerate(row):
            face = "#eeeeee" if x is None else cmap(norm(x))
            ax.add_patch(Rectangle((j - 0.5, i - 0.5), 1, 1, facecolor=face, edgecolor="white"))
            text_color = "black" if x is None or norm(x) < 0.5 else "white"
            ax.text(j, i, "–" if x is None else f"{x:.0f}", ha="center", va="center", color=text_color)
    ax.set_xlim(-0.5, len(variants) - 0.5)
    ax.set_ylim(len(hosts) - 0.5, -0.5)
    ax.spines[:].set_visible(False)
    ax.set_xticks(range(len(variants)), variants, rotation=30, ha="right")
    ax.set_yticks(range(len(hosts)), hosts)
    ax.set_title("Median time (s) per host and variant")
    return _save(plt, fig, path)


def plot_artifact_size(plt, report: Report, out_dir: Path) -> Path:
    path = out_dir / "artifact-size.svg"
    if any(name != ARTIFACT_METRIC for cell in report.cells.values() for name in cell.disk_sizes):
        return _plot_disk_sizes(plt, report, path)
    rows = [
        (f"{v} ({g.host} · {g.label})", size / 2**30)
        for g in report.groups()
        for v in report.variants(g)
        if (size := report.cells[g, v].median_size(ARTIFACT_METRIC)) is not None
    ]
    if not rows:
        return _empty(plt, path, "Artifact size", "no artifact sizes recorded")
    fig, ax = plt.subplots(figsize=(8, 0.4 * len(rows) + 1.4))
    ax.barh(range(len(rows)), [s for _, s in rows], color=PALETTE[4], height=0.6)
    for i, (_, s) in enumerate(rows):
        ax.text(s, i, f" {s:.2f}", va="center")
    ax.set_yticks(range(len(rows)), [label for label, _ in rows])
    ax.invert_yaxis()
    ax.set_xlabel("allocated size, median (GiB)")
    ax.set_title("Artifact size")
    return _save(plt, fig, path)


def _plot_disk_sizes(plt, report: Report, path: Path) -> Path:
    cells = [
        report.cells[g, v] for g in report.groups() for v in report.variants(g) if report.cells[g, v].disk_sizes
    ]
    series = [
        (name, label, color) for (name, label), color in zip(DISK_METRIC_LABELS.items(), PALETTE)
        if any(name in cell.disk_sizes for cell in cells)
    ]
    height = 0.8 / len(series)
    fig, ax = plt.subplots(figsize=(8, (0.25 * len(series) + 0.2) * len(cells) + 1.4))
    for i, (name, label, color) in enumerate(series):
        offset = (i - (len(series) - 1) / 2) * height
        medians = [(j + offset, size) for j, cell in enumerate(cells) if (size := cell.median_size(name)) is not None]
        bars = ax.barh(
            [y for y, _ in medians], [size / 2**30 for _, size in medians],
            color=color, height=height, label=label,
        )
        ax.bar_label(bars, fmt="%.2f", padding=2)
    ax.set_yticks(
        range(len(cells)),
        [f"{c.variant} ({c.group.host} · {c.group.environment} · {c.group.label})" for c in cells],
    )
    ax.invert_yaxis()
    ax.margins(x=0.1)
    ax.set_xlabel("Median size (GiB)")
    ax.set_title("Artifact and host disk usage")
    ax.legend(loc="upper left", bbox_to_anchor=(1, 1))
    return _save(plt, fig, path)


def write_graphs(report: Report, out_dir: Path, waterfall_order: Sequence[str] | None = None) -> list[Path]:
    """Write every SVG graph. Raises ImportError when matplotlib is missing."""
    plt = _pyplot()
    out_dir = Path(out_dir)
    out_dir.mkdir(parents=True, exist_ok=True)
    paths = plot_phases(plt, report, out_dir)
    paths.append(plot_ablation(plt, report, out_dir))
    paths += plot_waterfall(plt, report, out_dir, waterfall_order)
    paths.append(plot_heatmap(plt, report, out_dir))
    paths.append(plot_artifact_size(plt, report, out_dir))
    return paths
