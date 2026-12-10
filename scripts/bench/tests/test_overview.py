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
from scripts.bench.core import BENCH_DIR_ENV, BenchError, default_bench_dir, load_results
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
        return overview.load_overview(self.root)

    def markdown(self) -> str:
        return overview.render_overview(self.overview(), self.root)

    def main(self, *args: str) -> int:
        """``bench.py overview`` with this fixture as the published study folder."""
        with mock.patch.object(overview, "STUDY_DIR", self.root):
            return bench.main(["overview", *args])


def _gib(value: float) -> str:
    return f"{value / GIB:.2f}"


def rows_by(ov: overview.Overview) -> dict[tuple[str, str, str], overview.Row]:
    return {(r.session.folder, r.platform.slug, r.variant): r for r in ov.rows}


def table_lines(markdown: str) -> list[list[str]]:
    """Cells of the variant table rows (not the session list)."""
    rows = [[c.strip() for c in line.strip("|").split("|")] for line in markdown.splitlines() if line.startswith("| 2026")]
    return [r for r in rows if len(r) == 11]


class ParsingTest(unittest.TestCase):
    def test_session_label_from_folder(self) -> None:
        self.assertEqual(overview.Session("20261206T151726Z-cp2-amd64-kvm").label, "2026-12-06 cp2-amd64-kvm")
        for name in ("adhoc", "20261206T151726Z-", "20261206T151726Z-Upper", "20261206T151726Z-a.b",
                     "20261206T151726Z-a b", "x20261206T151726Z-a", "20261206T151726Z-a\n"):
            self.assertFalse(overview.is_session_folder(name), name)
            with self.assertRaises(ValueError):
                overview.Session(name)

    def test_published_session_folders_match_the_pattern(self) -> None:
        results = overview.STUDY_DIR / overview.RESULTS_NAME
        if not results.is_dir():
            self.skipTest("no published sessions")
        folders = [p.name for p in results.iterdir() if p.is_dir()]
        self.assertTrue(folders)
        self.assertEqual([n for n in folders if not overview.is_session_folder(n)], [])

    def test_discovers_only_session_folders_with_results(self) -> None:
        with Fixture() as f:
            (f.results / "20261203T000000Z-empty").mkdir()
            (f.results / "README.md").write_text("not a session\n")
            with contextlib.redirect_stderr(io.StringIO()) as err:
                names = [s.folder for s, _ in overview.discover_sessions(f.results)]
            self.assertEqual(names, ["20261201T000000Z-old", "20261202T000000Z-new"])
            self.assertEqual(err.getvalue(), "")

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
            self.assertNotIn(row, ov.valid_rows(row.platform))
            self.assertNotIn(row, ov.timed_rows(row.platform))
            self.assertIn("| 2026-12-03 broken | 1 | 0 | 1 |", f.markdown())

    def test_valid_run_without_a_timer_is_counted(self) -> None:
        tcg = next(r for r in fixture("results-n1.jsonl") if r["accelerator"] == "tcg")
        untimed = drop_metric(drop_metric(retag(tcg, session="u"), "phase_duration"), "wall_time")
        self.assertTrue(any(m["name"] == "artifact_size" for m in untimed["metrics"]))
        with Fixture({"20261206T000000Z-untimed": [untimed]}) as f:
            [row] = f.overview().rows
            self.assertEqual((row.n_valid, row.n_invalid, row.stats), (1, 0, None))
            self.assertIsNotNone(row.artifact)
            self.assertEqual(f.overview().valid_rows(row.platform), [row])
            self.assertEqual(f.overview().timed_rows(row.platform), [])
            [line] = table_lines(f.markdown())
            self.assertEqual(line[5:10], ["1", "–", "–", "–", _gib(row.artifact)])
            self.assertIn("| 2026-12-06 untimed | 1 | 1 | 0 |", f.markdown())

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
            second = overview.render_overview(f.overview(), f.root)
            self.assertEqual(first, second)
        with Fixture() as g:  # another folder, same content
            self.assertEqual(g.markdown(), first)

    def test_command_writes_markdown_twice_byte_identical(self) -> None:
        with Fixture() as f:
            with contextlib.redirect_stdout(io.StringIO()) as stdout:
                self.assertEqual(f.main("--markdown-only"), 0)
                first = f.out.read_bytes()
                self.assertEqual(f.main("--markdown-only"), 0)
            self.assertEqual(stdout.getvalue(), "wrote overview.md\n" * 2)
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
                self.assertEqual(f.main("--markdown-only"), 0)
            embeds = re.findall(r"!\[[^]]*\]\(([^)]+)\)", f.out.read_text(encoding="utf-8"))
            self.assertEqual(embeds, ["overview/time-amd64-kvm.svg"])

    def test_missing_matplotlib_leaves_existing_output_untouched(self) -> None:
        with Fixture() as f:
            f.out.write_text("custom page\n", encoding="utf-8")
            with mock.patch.object(plot, "matplotlib_available", return_value=False), \
                    contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
                self.assertNotEqual(f.main(), 0)
                self.assertEqual(f.out.read_text(encoding="utf-8"), "custom page\n")
                self.assertFalse((f.root / "overview").exists())
                # The Markdown-only mode stays available without matplotlib.
                self.assertEqual(f.main("--markdown-only"), 0)
            self.assertNotEqual(f.out.read_text(encoding="utf-8"), "custom page\n")

    def test_summary_links_are_fixed_relative_names(self) -> None:
        with Fixture() as f:
            (f.results / "20261201T000000Z-old" / "summary.md").write_text("# s\n")
            text = f.markdown()
            self.assertIn("[2026-12-01 old](results/20261201T000000Z-old/summary.md)", text)
            self.assertIn("| 2026-12-02 new | 9 |", text)  # no summary.md, no link
            self.assertNotIn(str(f.root), text)
            self.assertNotIn("](..", text)

    def test_folders_not_named_like_a_session_are_skipped_unnamed(self) -> None:
        # Folders named like an address and a login, built at runtime: neither may reach any output.
        address = str(ipaddress.IPv4Address((192 << 24) | (168 << 16) | (7 << 8) | 31))
        for name in (address, SYNTHETIC_NAMES[0], f"20261203T000000Z-{SYNTHETIC_NAMES[0]}.{address}"):
            sessions = fixture_sessions()
            sessions[name] = [retag(r, session="x") for r in sessions["20261201T000000Z-old"]]
            with Fixture(sessions) as f:
                (f.results / name / "summary.md").write_text("# s\n")
                modes = [["--markdown-only"]] + ([[]] if HAS_MATPLOTLIB else [])
                for mode in modes:
                    with contextlib.redirect_stdout(io.StringIO()) as out, \
                            contextlib.redirect_stderr(io.StringIO()) as err:
                        self.assertEqual(f.main(*mode), 0)
                    warning = "bench: warning: skipped 1 folder that does not match the session naming pattern\n"
                    self.assertEqual(err.getvalue(), warning)
                    outputs = [f.out, *sorted((f.root / "overview").glob("*.svg"))]
                    self.assertEqual(len(outputs), 5 if mode == [] else 1)
                    for text in [out.getvalue(), err.getvalue(), *(p.read_text(encoding="utf-8") for p in outputs)]:
                        self.assertNotIn(name, text)
                        self.assertEqual(private_findings(text, SYNTHETIC_NAMES), [])
                text = f.out.read_text(encoding="utf-8")
                self.assertIn("| 2026-12-01 old | 3 |", text)
                session_lines = re.findall(r"^\|[^|]+\| \d+ \| \d+ \| \d+ \|$", text, re.M)
                self.assertEqual(len(session_lines), 2)  # only the two named sessions

    def test_cli_rejects_path_options(self) -> None:
        for option in ("--results", "--out"):
            for mode in (["--markdown-only"], []):
                with Fixture() as f:
                    before = sorted(f.root.rglob("*"))
                    target = str(f.root / "elsewhere.md")
                    with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()) as err, \
                            self.assertRaises(SystemExit) as exit_:
                        f.main(option, target, *mode)
                    self.assertEqual(exit_.exception.code, 2)
                    self.assertIn("unrecognized arguments", err.getvalue())
                    self.assertEqual(sorted(f.root.rglob("*")), before, (option, mode))

    def test_errors_print_no_local_path_or_argument(self) -> None:
        # Local names built at runtime from an address and a login: a temporary folder named after them
        # holds the study, and the former path options get them as values. Neither may reach stderr.
        address = ".".join(str(octet) for octet in (172, 16, 9, 44))
        login = "".join(("bench", "user", "x"))
        local = f"{login}@{address}"
        modes = [["--markdown-only"]] + ([[]] if HAS_MATPLOTLIB else [])

        def run(f: Fixture, *args: str) -> tuple[int, str]:
            with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()) as err:
                try:
                    code = f.main(*args)
                except SystemExit as exit_:
                    code = exit_.code
            return code, err.getvalue()

        def check(f: Fixture, code: int, err: str, expected: str) -> None:
            self.assertEqual(code, 2)
            self.assertIn(expected, err)
            for text in (local, login, address, str(f.root), str(f.root.resolve()), tempfile.gettempdir()):
                self.assertNotIn(text, err)
            self.assertEqual(private_findings(err, [login]), [])

        for mode in modes:
            with self.subTest(case="results folder missing", mode=mode), Fixture({}) as f:
                f.root = f.root / local
                f.root.mkdir()
                code, err = run(f, *mode)
                check(f, code, err, f"cannot read {overview.PUBLISHED_RESULTS}: ")
                self.assertEqual(list(f.root.iterdir()), [])
            with self.subTest(case="page not writable", mode=mode), Fixture() as f:
                (f.root / local).mkdir()
                f.results.rename(f.root / local / "results")
                f.root = f.root / local
                (f.root / overview.PAGE_NAME).mkdir()
                code, err = run(f, *mode)
                check(f, code, err, f"cannot write {overview.PUBLISHED_PAGE}: ")
            with self.subTest(case="invalid result file", mode=mode), Fixture() as f:
                session = sorted(f.results.iterdir())[0]
                with (session / "results.jsonl").open("a", encoding="utf-8") as fh:
                    fh.write(json.dumps({"raw_log": str(f.root / local)}) + "\n")
                code, err = run(f, *mode)
                check(f, code, err, f"{overview.PUBLISHED_RESULTS}/{session.name}/results.jsonl does not match")
            for option in ("--results", "--out"):
                with self.subTest(case=option, mode=mode), Fixture() as f:
                    before = sorted(f.root.rglob("*"))
                    code, err = run(f, option, str(f.root / local), *mode)
                    check(f, code, err, "bench: error: overview: unrecognized arguments\n")
                    code, err = run(f, f"{option}={f.root / local}", *mode)
                    check(f, code, err, "bench: error: overview: unrecognized arguments\n")
                    code, err = run(f, "--markdown-only=" + local, *mode)
                    check(f, code, err, "bench: error: overview: invalid arguments\n")
                    self.assertEqual(sorted(f.root.rglob("*")), before)

    def test_malformed_json_reports_the_real_line_without_content(self) -> None:
        login = "".join(("bench", "user", "x"))
        with Fixture() as f:
            session = sorted(f.results.iterdir())[0]
            lines = (session / "results.jsonl").read_text(encoding="utf-8").split("\n")
            # A valid first record may hold a literal line separator inside a JSON string. Records end at LF
            # only, so neither it nor a vertical tab may shift the reported line.
            first = json.loads(lines[0])
            first["subject"]["os_version"] = "1.0\u2028\u2029\x85 build"
            lines[0] = json.dumps(first, ensure_ascii=False)
            # A record per line: break line 3 and leave a value after the break that must not be echoed.
            (session / "results.jsonl").write_bytes(
                "\n".join(
                    [lines[0], lines[1] + "\r", '\x0b{"raw_log": "/home/' + login + '/x.log", broken', *lines[3:]]
                ).encode("utf-8")
            )
            with self.assertRaises(BenchError) as raised:
                overview.discover_sessions(f.results)
            self.assertEqual(
                str(raised.exception), f"{overview.PUBLISHED_RESULTS}/{session.name}/results.jsonl line 3 is not JSON"
            )
            with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()) as err:
                self.assertEqual(f.main("--markdown-only"), 2)
            self.assertEqual(
                err.getvalue(),
                f"bench: error: {overview.PUBLISHED_RESULTS}/{session.name}/results.jsonl line 3 is not JSON\n",
            )
            self.assertNotIn(login, err.getvalue())
            self.assertNotIn(str(f.root), err.getvalue())

    def test_unresolvable_bench_dir_does_not_break_the_overview(self) -> None:
        # "~name" has no home directory here, so resolving the bench directory raises. The overview never
        # uses that directory, so it must still write its page and print nothing about local paths.
        env = {BENCH_DIR_ENV: "~no-such-account-xyz/bench"}
        with Fixture() as f, mock.patch.dict("os.environ", env):
            with self.assertRaises(RuntimeError):
                default_bench_dir()
            with contextlib.redirect_stdout(io.StringIO()) as out, contextlib.redirect_stderr(io.StringIO()) as err:
                code = f.main("--markdown-only")
            self.assertEqual((code, err.getvalue()), (0, ""))
            self.assertIn(f"wrote {overview.PAGE_NAME}", out.getvalue())
            self.assertTrue((f.root / overview.PAGE_NAME).is_file())
            # The other commands still resolve it, and keep failing as before.
            with self.assertRaises(RuntimeError):
                bench.main(["plot", "--session", "x"])

    def test_unexpected_errors_print_only_their_type(self) -> None:
        login = "".join(("bench", "user", "x"))
        with Fixture() as f, mock.patch.object(overview, "render_overview",
                                               side_effect=RuntimeError(f"/home/{login}/x")):
            with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()) as err:
                self.assertEqual(f.main("--markdown-only"), 2)
        self.assertEqual(err.getvalue(), "bench: error: overview: unexpected RuntimeError\n")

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
        if not (overview.STUDY_DIR / overview.RESULTS_NAME).is_dir():
            self.skipTest("no published sessions")
        ov = overview.load_overview()
        text = overview.render_overview(ov)
        self.assertEqual(private_findings(text, SYNTHETIC_NAMES), [])
        self.assertEqual(text, overview.render_overview(ov))
        page = overview.STUDY_DIR / overview.PAGE_NAME
        if page.is_file():  # the committed page matches the generator
            self.assertEqual(page.read_text(encoding="utf-8"), text)


@unittest.skipUnless(HAS_MATPLOTLIB, "matplotlib is not installed (see scripts/bench/README.md)")
class ChartTest(unittest.TestCase):
    def generate(self, f: Fixture) -> dict[str, bytes]:
        with contextlib.redirect_stdout(io.StringIO()) as stdout:
            code = f.main()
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

    def test_artifact_chart_shows_valid_runs_without_a_timer(self) -> None:
        tcg = next(r for r in fixture("results-n1.jsonl") if r["accelerator"] == "tcg")
        untimed = drop_metric(drop_metric(retag(tcg, session="u"), "phase_duration"), "wall_time")
        with Fixture({"20261206T000000Z-untimed": [untimed]}) as f:
            files = self.generate(f)
            size = files["artifact-size-arm64-tcg.svg"].decode()
            self.assertIn("2026-12-06 untimed · baseline-arm64-tcg-server", size)
            self.assertNotIn("no valid runs", size)
            time = files["time-arm64-tcg.svg"].decode()
            self.assertIn("no timed runs", time)
            self.assertNotIn("no valid runs", time)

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
