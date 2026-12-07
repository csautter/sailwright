"""Tests of bench.py overview: the Markdown without matplotlib, the charts only when it is installed.

Sessions are built in a temporary results folder from the fixture lines in
``fixtures/results`` (copied and edited, then validated against the schema),
so every case below is a small, explicit variation of a real result line.
"""

from __future__ import annotations

import contextlib
import copy
import io
import ipaddress
import json
import re
import tempfile
import unittest
from unittest import mock
from collections.abc import Iterable
from pathlib import Path

from scripts.bench import bench, overview, plot
from scripts.bench.core import load_results
from scripts.bench.schema import validate_result

FIXTURES = Path(__file__).resolve().parent / "fixtures" / "results"
HAS_MATPLOTLIB = plot.matplotlib_available()
GIB = 2**30


def fixture(name: str) -> list[dict]:
    return load_results(FIXTURES / name)


def retag(record: dict, *, session: str, variant: str | None = None, **fields) -> dict:
    """A copy of a fixture line moved to another session, optionally renamed or with fields set."""
    r = copy.deepcopy(record)
    r["session_id"] = session
    if variant is not None:
        r["variant"]["name"] = variant
        r["run_id"] = f"{r['repetition']:04d}-{variant}-r{r['repetition']}"
        r["raw_log"] = r["run_id"] + ".log"
    for key, value in fields.items():
        r[key] = value
    return r


def set_total(record: dict, seconds: float) -> dict:
    for m in record["metrics"]:
        if m["name"] == "phase_duration" and m.get("phase") == "total":
            m["value"] = seconds
    return record


def drop_metric(record: dict, name: str) -> dict:
    record["metrics"] = [m for m in record["metrics"] if m["name"] != name]
    return record


def invalidate(record: dict) -> dict:
    record["validity"] = {"valid": False, "failed_checks": ["exit_code"],
                          "checks": [{"name": "exit_code", "passed": False, "detail": "exit code 1", "source": "core"}]}
    record["exit_code"] = 1
    return record


def write_sessions(root: Path, sessions: dict[str, list[dict]]) -> Path:
    results = root / "results"
    for folder, records in sessions.items():
        (results / folder).mkdir(parents=True)
        for r in records:
            errors = validate_result(r)
            assert not errors, errors
        (results / folder / "results.jsonl").write_text("".join(json.dumps(r) + "\n" for r in records), encoding="utf-8")
    return results


def fixture_sessions() -> dict[str, list[dict]]:
    """Two sessions sharing variant names, an older one without the newer fields, one invalid run, two platforms."""
    n1 = {r["variant"]["name"]: r for r in fixture("results-n1.jsonl")}
    n3 = fixture("results-n3.jsonl")
    old = [retag(r, session="20261201T000000Z-old") for r in n1.values()]
    new = []
    for r in n3:
        r = retag(r, session="20261202T000000Z-new", install_source="installer", apt_proxy="off")
        if r["variant"]["name"].startswith("batch-apt"):
            r["install_source"] = "cloudimg"
            r["variant"]["switches"]["perf_cloudimg_upgrade"] = "batch"
            drop_metric(r, "artifact_size")
        new.append(r)
    return {"20261201T000000Z-old": old, "20261202T000000Z-new": new}


class Fixture:
    def __init__(self, sessions: dict[str, list[dict]] | None = None) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.root = Path(self._tmp.name)
        self.results = write_sessions(self.root, sessions if sessions is not None else fixture_sessions())
        self.out = self.root / "overview.md"

    def __enter__(self) -> Fixture:
        return self

    def __exit__(self, *exc) -> None:
        self._tmp.cleanup()

    def overview(self) -> overview.Overview:
        return overview.load_overview(self.results)

    def markdown(self) -> str:
        return overview.render_overview(self.overview(), self.out, self.results)


def rows_by(ov: overview.Overview) -> dict[tuple[str, str, str], overview.Row]:
    return {(r.session.folder, r.platform.slug, r.variant): r for r in ov.rows}


def table_lines(markdown: str) -> list[list[str]]:
    """Cells of the variant table rows (not the session list)."""
    rows = [[c.strip() for c in line.strip("|").split("|")] for line in markdown.splitlines() if line.startswith("| 2026")]
    return [r for r in rows if len(r) == 11]


class ParsingTest(unittest.TestCase):
    def test_session_label_from_folder(self) -> None:
        self.assertEqual(overview.Session("20261206T151726Z-cp2-amd64-kvm").label, "2026-12-06 cp2-amd64-kvm")
        self.assertEqual(overview.Session("adhoc").label, "adhoc")

    def test_discovers_only_session_folders_with_results(self) -> None:
        with Fixture() as f:
            (f.results / "empty-folder").mkdir()
            (f.results / "README.md").write_text("not a session\n")
            names = [s.folder for s, _ in overview.discover_sessions(f.results)]
            self.assertEqual(names, ["20261201T000000Z-old", "20261202T000000Z-new"])

    def test_recorded_fields_or_none(self) -> None:
        r = fixture("results-n1.jsonl")[0]
        self.assertIsNone(overview.install_source_of(r))
        self.assertIsNone(overview.apt_proxy_of(r))
        self.assertIsNone(overview.upgrade_mode_of(r))
        r = retag(r, session="s", install_source="cloudimg", apt_proxy="warm")
        r["variant"]["switches"]["perf_cloudimg_upgrade"] = "unattended"
        self.assertEqual((overview.install_source_of(r), overview.apt_proxy_of(r)), ("cloudimg", "warm"))
        self.assertEqual(overview.upgrade_mode_of(r), "unattended")
        # The effective mode from the passing check wins over the requested switch.
        r["validity"]["checks"].append({"name": "cloudimg.upgrade", "passed": True, "detail": "mode=batch"})
        self.assertEqual(overview.upgrade_mode_of(r), "batch")


class AggregationTest(unittest.TestCase):
    def test_platforms_are_separated_and_editions_get_own_tables(self) -> None:
        with Fixture() as f:
            ov = f.overview()
            self.assertEqual([p.label for p in ov.platforms()], ["amd64 / KVM", "arm64 / TCG"])
            kvm = ov.platforms()[0]
            self.assertEqual([s.edition for s in ov.subjects(kvm)], ["desktop", "server"])
            text = f.markdown()
            self.assertLess(text.index("## amd64 / KVM"), text.index("## arm64 / TCG"))
            self.assertIn("### ubuntu · desktop · linux-amd64-example-9000 · container", text)
            self.assertIn("### ubuntu · server · linux-amd64-example-9000 · container", text)

    def test_same_variant_in_two_sessions_stays_two_rows(self) -> None:
        sessions = fixture_sessions()
        base = next(r for r in sessions["20261201T000000Z-old"] if r["variant"]["name"] == "baseline-amd64-kvm-server")
        sessions["20261202T000000Z-new"].append(set_total(retag(base, session="20261202T000000Z-new"), 100.0))
        with Fixture(sessions) as f:
            rows = rows_by(f.overview())
            old = rows["20261201T000000Z-old", "amd64-kvm", "baseline-amd64-kvm-server"]
            new = rows["20261202T000000Z-new", "amd64-kvm", "baseline-amd64-kvm-server"]
            self.assertEqual((old.n_valid, new.n_valid), (1, 4))
            self.assertEqual(old.stats.median, 681.0)
            self.assertEqual(sorted(new.cell.headline)[0], 100.0)

    def test_statistics_and_invalid_runs(self) -> None:
        with Fixture() as f:
            rows = rows_by(f.overview())
            batch = rows["20261202T000000Z-new", "amd64-kvm", "batch-apt-amd64-kvm-server"]
            self.assertEqual((batch.n_valid, batch.n_invalid), (2, 1))
            text = f.markdown()
            line = next(c for c in table_lines(text) if c[1] == "`batch-apt-amd64-kvm-server`")
            self.assertEqual(line[5], "2 (1 invalid)")
            # The invalid run's 9999 s never enters median, min or max.
            self.assertEqual(batch.stats.values, sorted(batch.stats.values))
            self.assertNotIn(9999.0, batch.cell.headline)
            self.assertEqual(line[6:9], [plot._s(batch.stats.median), plot._s(batch.stats.min), plot._s(batch.stats.max)])

    def test_invalid_only_row_has_no_statistics(self) -> None:
        sessions = fixture_sessions()
        tcg = next(r for r in sessions["20261201T000000Z-old"] if r["accelerator"] == "tcg")
        broken = invalidate(retag(tcg, session="20261203T000000Z-broken", accelerator="unknown"))
        sessions["20261203T000000Z-broken"] = [broken]
        with Fixture(sessions) as f:
            ov = f.overview()
            row = rows_by(ov)["20261203T000000Z-broken", "arm64-tcg", "baseline-arm64-tcg-server"]
            self.assertEqual((row.n_valid, row.n_invalid, row.stats), (0, 1, None))
            self.assertIn("accelerator not detected", row.notes)
            line = next(c for c in table_lines(f.markdown()) if c[0] == "2026-12-03 broken")
            self.assertEqual(line[5:10], ["0 (1 invalid)", "–", "–", "–", "–"])
            self.assertNotIn(row, ov.chart_rows(row.platform))
            self.assertIn("| 2026-12-03 broken | 1 | 0 | 1 |", f.markdown())

    def test_valid_and_undetected_repetitions_of_one_variant_stay_one_row(self) -> None:
        tcg = next(r for r in fixture("results-n1.jsonl") if r["accelerator"] == "tcg")
        session = "20261205T000000Z-arm"
        valid = retag(tcg, session=session, install_source="cloudimg")
        valid["variant"]["switches"]["accelerator"] = "tcg"
        broken = invalidate(retag(tcg, session=session, accelerator="unknown"))
        broken["variant"]["switches"]["accelerator"] = "tcg"
        broken["repetition"] = 2
        broken["run_id"] = valid["run_id"] + "-2"
        with Fixture({session: [valid, broken]}) as f:
            ov = f.overview()
            self.assertEqual(len(ov.rows), 1)
            row = ov.rows[0]
            self.assertEqual(row.platform, overview.Platform("arm64", "tcg"))
            self.assertEqual((row.n_valid, row.n_invalid), (1, 1))
            self.assertIn("accelerator not detected", row.notes)
            [line] = table_lines(f.markdown())
            self.assertEqual(line[2], "cloudimg")
            self.assertEqual(line[5:7], ["1 (1 invalid)", plot._s(row.stats.median)])
            # plot keeps grouping on the recorded accelerator.
            report = plot.build_report([valid, broken])
            self.assertEqual(sorted(g.accelerator for g, _ in report.cells), ["tcg", "unknown"])

    def test_measured_row_metadata_comes_from_valid_runs(self) -> None:
        server = next(r for r in fixture("results-n1.jsonl") if r["variant"]["name"] == "baseline-amd64-kvm-server")
        # A valid run whose upgrade check reports the implicit batch mode, and a run that failed before the check.
        valid = retag(server, session="m", variant="cloudimg", install_source="cloudimg")
        valid["validity"]["checks"].append({"name": "cloudimg.upgrade", "passed": True, "detail": "mode=batch",
                                            "source": "log"})
        failed = invalidate(retag(server, session="m", variant="cloudimg"))
        failed["repetition"] = 2
        # An invalid-only row keeps its explicitly requested mode.
        requested = invalidate(retag(server, session="m", variant="requested", install_source="cloudimg"))
        requested["variant"]["switches"]["perf_cloudimg_upgrade"] = "unattended"
        with Fixture({"20261204T000000Z-mixed": [valid, failed, requested]}) as f:
            lines = {c[1]: c for c in table_lines(f.markdown())}
            self.assertEqual(lines["`cloudimg`"][2:6], ["cloudimg", "batch", "–", "1 (1 invalid)"])
            self.assertEqual(lines["`requested`"][2:6], ["cloudimg", "unattended", "–", "0 (1 invalid)"])

    def test_missing_fields_show_a_dash(self) -> None:
        with Fixture() as f:
            lines = {(c[0], c[1]): c for c in table_lines(f.markdown())}
            old = lines["2026-12-01 old", "`baseline-amd64-kvm-server`"]
            self.assertEqual(old[2:5], ["–", "–", "–"])  # no install source, upgrade mode or apt proxy recorded
            new = lines["2026-12-02 new", "`baseline-amd64-kvm-server`"]
            self.assertEqual(new[2:5], ["installer", "–", "off"])
            batch = lines["2026-12-02 new", "`batch-apt-amd64-kvm-server`"]
            self.assertEqual(batch[2:5], ["cloudimg", "batch", "off"])
            self.assertEqual(batch[9], "–")  # artifact size not recorded
            self.assertEqual(old[9], "2.00")  # 2048 MiB

    def test_baseline_and_best_marks(self) -> None:
        with Fixture() as f:
            ov = f.overview()
            rows = rows_by(ov)
            kvm = overview.Platform("amd64", "kvm")
            server = [s for s in ov.subjects(kvm) if s.edition == "server"][0]
            table = ov.table(kvm, server)
            # Sorted by session, baseline first, then variant name.
            self.assertEqual(
                [(r.session.folder, r.variant) for r in table],
                [
                    ("20261201T000000Z-old", "baseline-amd64-kvm-server"),
                    ("20261202T000000Z-new", "baseline-amd64-kvm-server"),
                    ("20261202T000000Z-new", "batch-apt-amd64-kvm-server"),
                    ("20261202T000000Z-new", "disk-cache-unsafe-amd64-kvm-server"),
                ],
            )
            self.assertEqual([r.baseline for r in table], [True, True, False, False])
            fastest = min(table, key=lambda r: r.stats.median)
            self.assertEqual([r for r in table if r.best], [fastest])
            # A table with one measured row marks no best.
            desktop = rows["20261201T000000Z-old", "amd64-kvm", "baseline-amd64-kvm-desktop"]
            self.assertFalse(desktop.best)
            self.assertIn("**baseline**; single measurement", f.markdown())

    def test_best_tie_goes_to_the_earlier_session_then_the_name(self) -> None:
        server = next(r for r in fixture("results-n1.jsonl") if r["variant"]["name"] == "baseline-amd64-kvm-server")
        sessions = {
            "20261202T000000Z-b": [set_total(retag(server, session="b", variant="zeta"), 500.0),
                                   set_total(retag(server, session="b", variant="alpha"), 500.0)],
            "20261201T000000Z-a": [set_total(retag(server, session="a", variant="omega"), 500.0)],
        }
        with Fixture(sessions) as f:
            best = [r for r in f.overview().rows if r.best]
            self.assertEqual([(r.session.folder, r.variant) for r in best], [("20261201T000000Z-a", "omega")])
        del sessions["20261201T000000Z-a"]
        with Fixture(sessions) as f:
            self.assertEqual([r.variant for r in f.overview().rows if r.best], ["alpha"])


class MarkdownTest(unittest.TestCase):
    def test_markdown_is_deterministic(self) -> None:
        with Fixture() as f:
            first = f.markdown()
            second = overview.render_overview(f.overview(), f.out, f.results)
            self.assertEqual(first, second)
        with Fixture() as g:  # another folder, same content
            self.assertEqual(g.markdown(), first)

    def test_command_writes_markdown_twice_byte_identical(self) -> None:
        with Fixture() as f:
            args = ["overview", "--results", str(f.results), "--out", str(f.out), "--markdown-only"]
            with contextlib.redirect_stdout(io.StringIO()):
                self.assertEqual(bench.main(args), 0)
                first = f.out.read_bytes()
                self.assertEqual(bench.main(args), 0)
            self.assertEqual(f.out.read_bytes(), first)
            self.assertIn(b"[`results`](results/)", first)
            self.assertFalse((f.root / "overview").exists())
            # No chart files yet: no image embeds that would be broken links.
            self.assertNotIn(b"![", first)
            # Charts that exist are embedded.
            svg = f.root / "overview" / "time-amd64-kvm.svg"
            svg.parent.mkdir()
            svg.write_text("<svg/>")
            with contextlib.redirect_stdout(io.StringIO()):
                self.assertEqual(bench.main(args), 0)
            embeds = re.findall(r"!\[[^]]*\]\(([^)]+)\)", f.out.read_text(encoding="utf-8"))
            self.assertEqual(embeds, ["overview/time-amd64-kvm.svg"])

    def test_missing_matplotlib_leaves_existing_output_untouched(self) -> None:
        with Fixture() as f:
            f.out.write_text("custom page\n", encoding="utf-8")
            args = ["overview", "--results", str(f.results), "--out", str(f.out)]
            with mock.patch.object(plot, "matplotlib_available", return_value=False), \
                    contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
                self.assertNotEqual(bench.main(args), 0)
                self.assertEqual(f.out.read_text(encoding="utf-8"), "custom page\n")
                self.assertFalse((f.root / "overview").exists())
                # The Markdown-only mode stays available without matplotlib.
                self.assertEqual(bench.main([*args, "--markdown-only"]), 0)
            self.assertNotEqual(f.out.read_text(encoding="utf-8"), "custom page\n")

    def test_links_never_leave_the_page_folder(self) -> None:
        with Fixture() as f:
            (f.results / "20261201T000000Z-old" / "summary.md").write_text("# s\n")
            elsewhere = f.root / "pages" / "overview.md"
            text = overview.render_overview(f.overview(), elsewhere, f.results)
            self.assertNotIn("](..", text)
            self.assertNotIn(str(f.root), text)
            text = f.markdown()
            self.assertIn("[2026-12-01 old](results/20261201T000000Z-old/summary.md)", text)
            self.assertIn("| 2026-12-02 new | 9 |", text)  # no summary.md, no link

    def test_results_folder_outside_the_page_folder_is_never_named(self) -> None:
        # Custom roots named like an address and a login, built at runtime: neither may reach the output.
        address = str(ipaddress.IPv4Address((192 << 24) | (168 << 16) | (7 << 8) | 31))
        for name in (address, SYNTHETIC_NAMES[0]):
            with Fixture() as f:
                custom = f.root / name
                f.results.rename(custom)
                (custom / "20261201T000000Z-old" / "summary.md").write_text("# s\n")
                out = f.root / "pages" / "overview.md"
                modes = [["--markdown-only"]] + ([[]] if HAS_MATPLOTLIB else [])
                for mode in modes:
                    args = ["overview", "--results", str(custom), "--out", str(out), *mode]
                    with contextlib.redirect_stdout(io.StringIO()):
                        self.assertEqual(bench.main(args), 0)
                    outputs = [out, *sorted((out.parent / "overview").glob("*.svg"))]
                    self.assertEqual(len(outputs), 5 if mode == [] else 1)
                    for path in outputs:
                        text = path.read_text(encoding="utf-8")
                        self.assertNotIn(name, text, path.name)
                        self.assertEqual(private_findings(text, SYNTHETIC_NAMES), [], path.name)
                text = out.read_text(encoding="utf-8")
                self.assertIn("every session in the results folder;", text)
                self.assertIn("| 2026-12-01 old | 3 |", text)  # summary outside the page folder: no link

    def test_out_without_md_suffix_is_rejected_before_writing(self) -> None:
        for out_name in ("report", "report.txt", ".md"):
            for mode in (["--markdown-only"], []):
                with Fixture() as f:
                    before = sorted(f.root.rglob("*"))
                    args = ["overview", "--results", str(f.results), "--out", str(f.root / out_name), *mode]
                    with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()) as err:
                        self.assertEqual(bench.main(args), 2, (out_name, mode))
                    self.assertIn(".md", err.getvalue())
                    self.assertEqual(sorted(f.root.rglob("*")), before, (out_name, mode))

    def test_empty_results(self) -> None:
        with Fixture({}) as f:
            f.results.mkdir()
            self.assertTrue(f.markdown().endswith("No results.\n"))


PRIVATE_PATTERNS = (
    (r"(?:^|[\s(`\"'=])/[A-Za-z0-9_.-]", "absolute path"),
    (r"[A-Za-z]:\\", "Windows path"),
    (r"~/", "home path"),
    (r"\b[0-9a-f]{40}\b", "git commit"),
    (r"\.log\b", "raw log"),
)


# Account names that are also ordinary words of the page ("repository root").
GENERIC_NAMES = {"root"}


def private_findings(text: str, names: Iterable[str] = ()) -> list[str]:
    """Privacy pattern matches in ``text``, plus whole-word matches of ``names`` (login and host names).

    Tests pass fixed synthetic names: the account running them may be named like a public word of the page.
    """
    findings = [f"{what}: {m.group(0)!r}" for pattern, what in PRIVATE_PATTERNS for m in re.finditer(pattern, text, re.M)]
    findings += [f"IP address: {ip}" for ip in re.findall(r"\b\d{1,3}(?:\.\d{1,3}){3}\b", text) if ip != "10.0.2.2"]
    for name in sorted(set(names) - GENERIC_NAMES):
        if len(name) >= 3 and re.search(rf"\b{re.escape(name)}\b", text):
            findings.append(f"local name: {name}")
    return findings


# Synthetic login and host names for the name check; never the account running the tests.
SYNTHETIC_NAMES = ("benchlogin", "benchhost")


class PrivacyTest(unittest.TestCase):
    def test_scanner_finds_private_data(self) -> None:
        # Positive cases are built at runtime, so this file holds no literal private address or local path.
        unix_path = "/".join(["", "home", "someone", "x"])
        windows_path = "\\".join(["C:", "Users", "x"])
        private_ip = str(ipaddress.IPv4Address((192 << 24) | (168 << 16) | (1 << 8) | 20))
        self.assertTrue(ipaddress.IPv4Address(private_ip).is_private)
        leaks = (f"see {unix_path}", windows_path, f"at {private_ip}", "log 0001-a-r1.log", "a" * 40)
        for leak in leaks:
            self.assertTrue(private_findings(leak), leak)
        self.assertEqual(private_findings(f"at {private_ip}"), [f"IP address: {private_ip}"])
        self.assertEqual(private_findings("proxy http://10.0.2.2:3142"), [])
        self.assertFalse(private_findings("proxy http://10.0.2.2:3142, link (results/x/summary.md), 24.04.5"))

    def test_scanner_finds_injected_local_names(self) -> None:
        self.assertEqual(private_findings("built on benchhost by benchlogin", SYNTHETIC_NAMES),
                         ["local name: benchhost", "local name: benchlogin"])
        self.assertEqual(private_findings("benchhosts", SYNTHETIC_NAMES), [])  # whole words only
        self.assertEqual(private_findings("repository root", ("root",)), [])
        # Public subject words are never compared to the account running the tests.
        self.assertEqual(private_findings("### ubuntu · server", SYNTHETIC_NAMES), [])

    def test_fixture_markdown_has_no_private_data(self) -> None:
        with Fixture() as f:
            self.assertEqual(private_findings(f.markdown(), SYNTHETIC_NAMES), [])

    def test_published_sessions_markdown_has_no_private_data(self) -> None:
        if not overview.DEFAULT_RESULTS_DIR.is_dir():
            self.skipTest("no published sessions")
        ov = overview.load_overview(overview.DEFAULT_RESULTS_DIR)
        text = overview.render_overview(ov, overview.DEFAULT_OUT, overview.DEFAULT_RESULTS_DIR)
        self.assertEqual(private_findings(text, SYNTHETIC_NAMES), [])
        self.assertEqual(text, overview.render_overview(ov, overview.DEFAULT_OUT, overview.DEFAULT_RESULTS_DIR))


@unittest.skipUnless(HAS_MATPLOTLIB, "matplotlib is not installed (see scripts/bench/README.md)")
class ChartTest(unittest.TestCase):
    def generate(self, f: Fixture) -> dict[str, bytes]:
        with contextlib.redirect_stdout(io.StringIO()) as stdout:
            code = bench.main(["overview", "--results", str(f.results), "--out", str(f.out)])
        self.assertEqual(code, 0, stdout.getvalue())
        files = {p.name: p.read_bytes() for p in (f.root / "overview").iterdir()}
        files["overview.md"] = f.out.read_bytes()
        return files

    def test_charts_are_deterministic_and_private(self) -> None:
        with Fixture() as f:
            first = self.generate(f)
            self.assertEqual(
                sorted(first),
                ["artifact-size-amd64-kvm.svg", "artifact-size-arm64-tcg.svg", "overview.md",
                 "time-amd64-kvm.svg", "time-arm64-tcg.svg"],
            )
            self.assertEqual(self.generate(f), first)
            for name, data in first.items():
                text = data.decode("utf-8")
                self.assertEqual(private_findings(text, SYNTHETIC_NAMES), [], name)
                if name.endswith(".svg"):
                    self.assertNotIn("<script", text)
                    self.assertNotIn("<image", text)
                    self.assertNotIn("<dc:date>", text)
                    self.assertNotRegex(text, r'href="(?!#)')
            time_kvm = first["time-amd64-kvm.svg"].decode()
            self.assertIn("2026-12-01 old · baseline-amd64-kvm-server (server)", time_kvm)
            self.assertIn("2026-12-02 new · baseline-amd64-kvm-server (server)", time_kvm)
            self.assertIn("best time", time_kvm)
            size_kvm = first["artifact-size-amd64-kvm.svg"].decode()
            self.assertIn(">–</text>", size_kvm.replace(" –", "–"))  # batch-apt has no artifact size

    def test_neighbouring_svgs_survive(self) -> None:
        with Fixture() as f:
            folder = f.root / "overview"
            folder.mkdir()
            neighbours = [folder / n for n in ("time-comparison.svg", "artifact-size-notes.svg",
                                               "time-arm64-hvf.svg", "notes.svg")]
            for path in neighbours:
                path.write_text("<svg/>")
            files = self.generate(f)
            for path in neighbours:
                self.assertEqual(path.read_text(), "<svg/>", path.name)
            self.assertIn("time-amd64-kvm.svg", files)
            # Full generation embeds two charts per platform.
            embeds = re.findall(r"!\[[^]]*\]\(([^)]+)\)", files["overview.md"].decode())
            self.assertEqual(embeds, ["overview/time-amd64-kvm.svg", "overview/artifact-size-amd64-kvm.svg",
                                      "overview/time-arm64-tcg.svg", "overview/artifact-size-arm64-tcg.svg"])


if __name__ == "__main__":
    unittest.main()
