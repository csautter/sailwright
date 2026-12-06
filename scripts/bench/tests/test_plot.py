"""Tests of bench.py plot: summary.md without matplotlib, SVG graphs only when it is installed.

The fixture results files in ``fixtures/results`` were produced by the real
core replaying the adapter's fixture logs (n = 1, n = 3 with one invalid run,
baseline only). ``results-mixed-accelerators.jsonl`` is derived from the
baseline-only line: one ``auto`` variant name with a KVM and a TCG run on the
same host, plus the baseline. ``results-varying-phases.jsonl`` has three
runs with different phase distributions and totals.
"""

from __future__ import annotations

import contextlib
import io
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

from scripts.bench import bench, plot
from scripts.bench.core import load_results
from scripts.bench.schema import validate_result

RESULTS = Path(__file__).resolve().parent / "fixtures" / "results"
REPO_ROOT = Path(__file__).resolve().parents[3]
HAS_MATPLOTLIB = plot.matplotlib_available()


def report(name: str, baseline: str | None = None) -> plot.Report:
    return plot.build_report(load_results(RESULTS / name), baseline=baseline)


def disk_report() -> plot.Report:
    rows = load_results(RESULTS / "results-n3.jsonl")
    for row in rows:
        variant = row["variant"]["name"]
        rep = row["repetition"]
        if variant.startswith("baseline"):
            sizes = {"artifact_apparent_size": 4000, "run_dir_peak_bytes": 2000 * rep, "input_cache_iso_bytes": 2500}
        elif variant.startswith("batch-apt"):
            sizes = {"input_cache_cloudimg_bytes": 750, "input_cache_apt_bytes": 9999 if rep == 2 else 100 * rep}
        else:  # an older row without the new metrics
            continue
        row["metrics"].extend({"name": name, "value": mib * 2**20, "unit": "bytes", "source": "run"} for name, mib in sizes.items())
        assert not validate_result(row)
    return plot.build_report(rows)


def table_rows(markdown: str) -> dict[str, list[str]]:
    """Rows of the main per-group tables (not the phase tables), keyed by variant."""
    rows = {}
    in_main = False
    for line in markdown.splitlines():
        if line.startswith("| Variant | n |"):
            in_main = True
        elif not line.startswith("|"):
            in_main = False
        elif in_main and line.startswith("| `"):
            cells = [c.strip() for c in line.strip("|").split("|")]
            rows[cells[0].strip("`")] = cells[1:]
    return rows


class SummaryTest(unittest.TestCase):
    def test_single_measurements(self) -> None:
        text = plot.render_summary(report("results-n1.jsonl"))
        self.assertIn("**Single measurement (n = 1):**", text)
        rows = table_rows(text)
        self.assertEqual(set(rows), {"baseline-amd64-kvm-server", "baseline-arm64-tcg-server", "baseline-amd64-kvm-desktop"})
        n, median, low, high, speedup, artifact, note = rows["baseline-amd64-kvm-server"]
        self.assertEqual((n, median, low, high, speedup, artifact, note), ("1", "681", "681", "681", "1.00", "2048", "single measurement"))
        self.assertEqual(rows["baseline-arm64-tcg-server"][1], "2681")
        self.assertEqual(text.count("## "), 3)  # one section per subject/accelerator group

    def test_repeated_measurements_with_an_invalid_run(self) -> None:
        text = plot.render_summary(report("results-n3.jsonl"))
        self.assertNotIn("Single measurement", text)
        rows = table_rows(text)
        self.assertEqual(rows["baseline-amd64-kvm-server"][:5], ["3", "688", "681", "695", "1.00"])
        self.assertEqual(rows["disk-cache-unsafe-amd64-kvm-server"][:5], ["3", "678", "671", "685", "1.01"])
        self.assertEqual(rows["batch-apt-amd64-kvm-server"][:5], ["2", "718", "711", "725", "0.96"])
        self.assertIn("1 invalid", rows["batch-apt-amd64-kvm-server"][6])
        self.assertIn("- `0006-batch-apt-amd64-kvm-server-r2`: `exit_code`", text)
        self.assertIn("Runs: 9 (8 valid, 1 invalid).", text)
        # The baseline row comes first, the others sorted by name.
        self.assertEqual(list(rows), ["baseline-amd64-kvm-server", "batch-apt-amd64-kvm-server", "disk-cache-unsafe-amd64-kvm-server"])

    def test_baseline_only(self) -> None:
        text = plot.render_summary(report("results-baseline-only.jsonl"))
        self.assertEqual(list(table_rows(text)), ["baseline-amd64-kvm-server"])
        self.assertIn("Baseline: `baseline-amd64-kvm-server`.", text)

    def test_explicit_baseline_and_missing_baseline(self) -> None:
        rows = table_rows(plot.render_summary(report("results-n3.jsonl", baseline="disk-cache-unsafe-amd64-kvm-server")))
        self.assertEqual(rows["disk-cache-unsafe-amd64-kvm-server"][4], "1.00")
        rows = table_rows(plot.render_summary(report("results-n3.jsonl", baseline="nope")))
        self.assertEqual({r[4] for r in rows.values()}, {"–"})

    def test_phase_order_follows_the_runs(self) -> None:
        self.assertEqual(
            report("results-n1.jsonl").phase_order,
            ["boot", "install", "cloudinit", "apt_base", "apt_desktop", "finalize", "shutdown", "export"],
        )

    def test_summary_is_deterministic_and_written(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            first = plot.write_summary(report("results-n3.jsonl"), Path(tmp) / "a").read_bytes()
            second = plot.write_summary(report("results-n3.jsonl"), Path(tmp) / "b").read_bytes()
            self.assertEqual(first, second)

    def test_disk_medians_exclude_invalid_and_missing_samples(self) -> None:
        text = plot.render_summary(disk_report())
        rows = table_rows(text)
        self.assertIn(
            "| Allocated artifact (MiB) | Apparent artifact (MiB) | Peak run dir (MiB) | "
            "ISO cache (MiB) | Cloud image cache (MiB) | APT cache (MiB) |",
            text,
        )
        self.assertEqual(rows["baseline-amd64-kvm-server"][5:11], ["2048", "4000", "4000", "2500", "–", "–"])
        self.assertEqual(rows["batch-apt-amd64-kvm-server"][6:11], ["–", "–", "–", "750", "200"])
        self.assertEqual(rows["disk-cache-unsafe-amd64-kvm-server"][6:11], ["–"] * 5)

    def test_phase_chart_uses_per_run_residuals_and_measured_total_whiskers(self) -> None:
        plt = mock.Mock()
        fig, ax = mock.Mock(), mock.Mock()
        plt.subplots.return_value = (fig, ax)
        plot.plot_phases(plt, report("results-varying-phases.jsonl"), Path("."))

        bars = {call.kwargs["label"]: call.args[1] for call in ax.barh.call_args_list}
        # Per-run residuals are 0, 5 and 115. The stacked medians total 20,
        # while the measured total has median 110 and spans 100 to 130.
        self.assertEqual(bars, {"boot": [15.0], "other": [5.0]})
        self.assertEqual(ax.errorbar.call_args.args, ([110.0], [0]))
        self.assertEqual(ax.errorbar.call_args.kwargs["xerr"], [[10.0], [20.0]])

    def test_heatmap_keeps_accelerators_of_one_variant_apart(self) -> None:
        rows, columns, grid = plot.heatmap_grid(report("results-mixed-accelerators.jsonl"))
        self.assertEqual(rows, ["linux-amd64-example-9000 · container"])
        self.assertEqual(
            columns,
            ["auto-amd64-server (ubuntu-server-amd64-kvm)", "auto-amd64-server (ubuntu-server-amd64-tcg)", "baseline-amd64-kvm-server"],
        )
        # Each cell is one group's median, never a median across groups.
        self.assertEqual(grid, [[681.0, 2724.0, 681.0]])

    def test_heatmap_without_repeated_variants_has_one_column_each(self) -> None:
        rows, columns, grid = plot.heatmap_grid(report("results-n1.jsonl"))
        self.assertEqual(columns, ["baseline-amd64-kvm-desktop", "baseline-amd64-kvm-server", "baseline-arm64-tcg-server"])
        self.assertEqual(len(rows), 1)
        self.assertEqual(grid[0][1], 681.0)

    def test_empty_report(self) -> None:
        self.assertIn("No results.", plot.render_summary(plot.build_report([])))

    def test_core_and_adapter_import_without_matplotlib(self) -> None:
        code = (
            "import sys; sys.modules['matplotlib'] = None\n"
            "import scripts.bench.bench, scripts.bench.core, scripts.bench.plot\n"
            "import scripts.bench.adapters.packer_qemu_ubuntu\n"
            "assert not scripts.bench.plot.matplotlib_available()\n"
        )
        result = subprocess.run([sys.executable, "-c", code], cwd=REPO_ROOT, capture_output=True, text=True, check=False)
        self.assertEqual(result.returncode, 0, result.stderr)


@unittest.skipUnless(HAS_MATPLOTLIB, "matplotlib is not installed (see scripts/bench/README.md)")
class GraphTest(unittest.TestCase):
    def plot(self, name: str, out: Path) -> list[str]:
        session = out / "session"
        session.mkdir(parents=True)
        shutil.copy(RESULTS / name, session / "results.jsonl")
        with contextlib.redirect_stdout(io.StringIO()) as stdout:
            code = bench.main(["plot", "--session", str(session)])
        self.assertEqual(code, 0, stdout.getvalue())
        return sorted(p.name for p in session.iterdir())

    def test_graphs_for_every_fixture_are_deterministic(self) -> None:
        for name in (
            "results-n1.jsonl", "results-n3.jsonl", "results-baseline-only.jsonl",
            "results-mixed-accelerators.jsonl", "results-varying-phases.jsonl",
        ):
            with self.subTest(results=name), tempfile.TemporaryDirectory() as tmp:
                first = self.plot(name, Path(tmp) / "a")
                second = self.plot(name, Path(tmp) / "b")
                self.assertEqual(first, second)
                svgs = [f for f in first if f.endswith(".svg")]
                for expected in ("ablation.svg", "heatmap.svg", "artifact-size.svg", "phases-linux-amd64-example-9000.svg"):
                    self.assertIn(expected, svgs)
                self.assertTrue(any(f.startswith("waterfall-") for f in svgs))
                self.assertIn("summary.md", first)
                for svg in svgs:
                    a = (Path(tmp) / "a" / "session" / svg).read_bytes()
                    b = (Path(tmp) / "b" / "session" / svg).read_bytes()
                    self.assertEqual(a, b, svg)
                    text = a.decode("utf-8")
                    # Renders on GitHub: self-contained, no scripts, rasters or dates.
                    self.assertNotIn("<script", text)
                    self.assertNotIn("<image", text)
                    self.assertNotIn("<dc:date>", text)
                    self.assertNotRegex(text, r'href="(?!#)')

    def test_heatmap_labels_groups_apart(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            text = plot.plot_heatmap(plot._pyplot(), report("results-mixed-accelerators.jsonl"), Path(tmp)).read_text()
            self.assertIn("auto-amd64-server (ubuntu-server-amd64-kvm)", text)
            self.assertIn("auto-amd64-server (ubuntu-server-amd64-tcg)", text)

    def test_disk_plot_renders_every_recorded_size_series(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            path = plot.plot_artifact_size(plot._pyplot(), disk_report(), Path(tmp))
            text = path.read_text(encoding="utf-8")
            self.assertEqual(path.name, "artifact-size.svg")
            for label in (
                "Allocated artifact", "Apparent artifact", "Peak run dir", "ISO cache", "Cloud image cache", "APT cache",
            ):
                self.assertIn(label, text)
            self.assertIn(">3.91</text>", text)  # 4,000 MiB in GiB
            self.assertIn(">0.20</text>", text)  # 200 MiB in GiB, omitting the invalid run

    def test_waterfall_order(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            out = Path(tmp)
            r = report("results-n3.jsonl")
            plt = plot._pyplot()
            (path,) = plot.plot_waterfall(plt, r, out, order=["disk-cache-unsafe-amd64-kvm-server", "baseline-amd64-kvm-server"])
            text = path.read_text()
            self.assertLess(text.index("disk-cache-unsafe-amd64-kvm-server"), text.index("baseline-amd64-kvm-server"))
            self.assertNotIn("batch-apt", text)


if __name__ == "__main__":
    unittest.main()
