from __future__ import annotations

import contextlib
import io
import json
import os
import socket
import tempfile
import threading
import unittest
from pathlib import Path
from unittest import mock

from scripts.bench import bench, core
from scripts.bench.adapter import AdapterError, Subject, register_adapter, resolve_adapter
from scripts.bench.core import (
    BenchError,
    Matrix,
    Runner,
    Variant,
    cleanup_run_dir,
    default_bench_dir,
    load_matrix,
    load_results,
    parse_matrix,
    plan_order,
    reparse_session,
    variant_hash,
)
from scripts.bench.disk import allocated_bytes, allocated_tree_bytes
from scripts.bench.hostinfo import HostInfo, cpu_slug, detect_environment, host_label
from scripts.bench.sanitize import Sanitizer
from scripts.bench.schema import validate_result
from scripts.bench.tests import fake_adapters
from scripts.bench.tests.fake_adapters import (
    PLANTED_HOME,
    PLANTED_HOST,
    PLANTED_USER,
    PLANTED_VALUES,
    FakeBuildAdapter,
    FakeRuntimeAdapter,
    LeakyFakeAdapter,
)

FAKE_HOST = HostInfo(
    label=host_label("linux", "amd64", "Example CPU 9000"),
    cpu_model="Example CPU 9000",
    cpu_cores=8,
    ram_bytes=16 * 2**30,
    os="linux",
    os_release="6.0.0-example",
    arch="amd64",
)
COMMIT = "0123456789abcdef0123456789abcdef01234567"


def make_runner(adapter_cls, bench_dir: Path, **kwargs) -> Runner:
    sanitizer = Sanitizer.for_local_host(
        extra_hostnames=[PLANTED_HOST], extra_usernames=[PLANTED_USER], extra_home_dirs=[PLANTED_HOME]
    )
    return Runner(
        adapter_cls, bench_dir, sanitizer=sanitizer, host=FAKE_HOST, environment="container", commit=COMMIT, **kwargs
    )


def read_lines(path: Path) -> list[dict]:
    return [json.loads(line) for line in path.read_text(encoding="utf-8").splitlines() if line.strip()]


class TempDirTest(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.tmp = Path(self._tmp.name)
        self.addCleanup(self._tmp.cleanup)


class DiskSamplerTest(TempDirTest):
    def test_scans_allocations_without_following_symlinks_or_counting_hard_links_twice(self) -> None:
        tree = self.tmp / "tree"
        tree.mkdir()
        outside = self.tmp / "outside"
        outside.mkdir()
        (outside / "data").write_bytes(b"outside" * 4096)
        self.assertIsNone(allocated_tree_bytes(tree / "missing"))
        if os.name == "nt":
            self.skipTest("creating symlinks may require privileges on Windows")
        link = tree / "link"
        link.symlink_to(outside, target_is_directory=True)
        self.assertIsNone(allocated_tree_bytes(link))
        nested = tree / "nested"
        nested.mkdir()
        data = nested / "one"
        data.write_bytes(b"data" * 4096)
        os.link(data, tree / "two")
        expected = sum(allocated_bytes(p.lstat()) for p in (tree, link, nested, data))
        self.assertEqual(allocated_tree_bytes(tree), expected)

    def test_missing_entry_during_walk_is_skipped(self) -> None:
        entry = mock.Mock()
        entry.stat.side_effect = FileNotFoundError
        with mock.patch.object(os, "scandir") as scan:
            scan.return_value.__enter__.return_value = [entry]
            self.assertEqual(allocated_tree_bytes(self.tmp), allocated_bytes(self.tmp.stat()))
        entry.stat.assert_called_once_with(follow_symlinks=False)

    def test_peak_retains_the_sample_before_the_tree_shrank(self) -> None:
        observed = threading.Event()
        expected = []
        scratch = self.tmp / "temporary.img"
        scratch.write_bytes(b"data" * 65536)
        scratch_size = allocated_bytes(scratch.stat())

        def measure(path):
            size = allocated_tree_bytes(path)
            if size is not None and size >= scratch_size:
                expected.append(size)
                observed.set()
            return size

        original_build = FakeBuildAdapter.run

        def build(adapter, ctx):
            staged = scratch.rename(ctx.run_dir / scratch.name)
            self.assertTrue(observed.wait(timeout=2))
            staged.unlink()
            return original_build(adapter, ctx)

        runner = make_runner(FakeBuildAdapter, self.tmp, disk_sample_interval_s=0.005)
        with mock.patch.object(FakeBuildAdapter, "run", build), mock.patch.object(core, "allocated_tree_bytes", measure):
            summary = runner.run(Matrix(variants=(Variant("growing", {}),)), reps=1, seed=1)
        self.assertEqual(summary.invalid, 0)
        row, = load_results(summary.results_path)
        peak, = [metric for metric in row["metrics"] if metric["name"] == core.RUN_DIR_PEAK_METRIC]
        self.assertEqual(peak, {"name": core.RUN_DIR_PEAK_METRIC, "value": max(expected), "unit": "bytes", "source": "core"})

    def test_takes_final_sample_and_stops_on_success_failure_and_exception(self) -> None:
        original_build = FakeBuildAdapter.run
        observed_threads = {}
        end_sizes = {}

        def build(adapter, ctx):
            observed_threads[ctx.variant] = [t for t in threading.enumerate() if t.name == "bench-disk-sampler"]
            try:
                return original_build(adapter, ctx)
            finally:
                end_sizes[ctx.variant] = allocated_tree_bytes(ctx.run_dir)

        variants = tuple(Variant(name, {"behaviour": name}) for name in ("ok", "exit3", "raise"))
        runner = make_runner(FakeBuildAdapter, self.tmp, disk_sample_interval_s=60)
        with mock.patch.object(FakeBuildAdapter, "run", build):
            summary = runner.run(Matrix(variants=variants), reps=1, seed=1)
        self.assertEqual(summary.invalid, 2)
        for row in load_results(summary.results_path):
            name = row["variant"]["name"]
            with self.subTest(behaviour=name):
                thread, = observed_threads[name]
                self.assertTrue(thread.daemon)
                self.assertFalse(thread.is_alive())
                peak, = [metric for metric in row["metrics"] if metric["name"] == core.RUN_DIR_PEAK_METRIC]
                self.assertEqual(peak["value"], end_sizes[name])


class MatrixAndOrderTest(TempDirTest):
    VARIANTS = tuple(Variant(n, {"x": i}) for i, n in enumerate(["a", "b", "c", "d"]))

    def test_seeded_order_is_reproducible_and_interleaved(self) -> None:
        first = [(v.name, r) for v, r in plan_order(self.VARIANTS, 5, seed=42)]
        second = [(v.name, r) for v, r in plan_order(self.VARIANTS, 5, seed=42)]
        self.assertEqual(first, second)
        other_seeds = {tuple((v.name, r) for v, r in plan_order(self.VARIANTS, 5, seed=s)) for s in range(1, 6)}
        self.assertGreater(len(other_seeds), 1, "different seeds should give different orders")
        self.assertEqual(len(first), 20)
        for rnd in range(5):
            chunk = first[rnd * 4 : rnd * 4 + 4]
            self.assertEqual(sorted(n for n, _ in chunk), ["a", "b", "c", "d"])
            self.assertEqual({r for _, r in chunk}, {rnd + 1})
        for prev, cur in zip(first, first[1:]):
            self.assertNotEqual(prev[0], cur[0], "no variant runs twice in a row")

    def test_run_records_given_seed_and_order(self) -> None:
        matrix = Matrix(variants=self.VARIANTS)
        s1 = make_runner(FakeBuildAdapter, self.tmp / "one").run(matrix, reps=3, seed=7)
        s2 = make_runner(FakeBuildAdapter, self.tmp / "two").run(matrix, reps=3, seed=7)
        order1 = [(r["variant"]["name"], r["repetition"]) for r in read_lines(s1.results_path)]
        order2 = [(r["variant"]["name"], r["repetition"]) for r in read_lines(s2.results_path)]
        self.assertEqual(order1, order2)
        self.assertEqual(order1, [(v.name, r) for v, r in plan_order(self.VARIANTS, 3, seed=7)])
        self.assertTrue(all(r["seed"] == 7 for r in read_lines(s1.results_path)))
        self.assertEqual(json.loads((s1.session_dir / "session.json").read_text())["seed"], 7)

    def test_random_seed_is_generated_and_recorded(self) -> None:
        summary = make_runner(FakeBuildAdapter, self.tmp).run(Matrix(variants=self.VARIANTS[:2]), reps=1)
        seeds = {r["seed"] for r in read_lines(summary.results_path)}
        self.assertEqual(seeds, {summary.seed})
        self.assertGreaterEqual(summary.seed, 0)

    def test_matrix_parsing(self) -> None:
        m = parse_matrix({"adapter": "fake_build", "study": "vm-build", "variants": [{"name": "a", "switches": {"k": 1}}]})
        self.assertEqual((m.adapter, m.study, m.variants[0].name), ("fake_build", "vm-build", "a"))
        self.assertEqual(parse_matrix([{"name": "a"}]).variants[0].switches, {})
        for bad in (
            {},
            {"variants": []},
            {"variants": [{"name": "a"}, {"name": "a"}]},
            {"variants": [{"name": "bad name"}]},
            {"variants": [{"name": "a", "switches": []}]},
            {"variants": [{"name": "a"}], "extra": 1},
            {"variants": [{"name": "a"}], "study": "Bad Study"},
        ):
            with self.subTest(bad=bad), self.assertRaises(BenchError):
                parse_matrix(bad)
        with self.assertRaises(BenchError):
            plan_order(self.VARIANTS, 0, seed=1)

    def test_matrix_rejects_non_finite_numbers_and_bad_names(self) -> None:
        path = self.tmp / "m.json"
        for text in ('[{"name": "a", "switches": {"x": NaN}}]', '[{"name": "a", "switches": {"x": [Infinity]}}]'):
            path.write_text(text)
            with self.subTest(text=text), self.assertRaises(BenchError):
                load_matrix(path)
        for data in (
            [{"name": "a", "switches": {"x": float("nan")}}],
            [{"name": "..", "switches": {}}],
            [{"name": "a", "switches": {"bad key": 1}}],
        ):
            with self.subTest(data=data), self.assertRaises(BenchError):
                parse_matrix(data)

    def test_variant_hash_is_stable_over_key_order(self) -> None:
        self.assertEqual(variant_hash({"a": 1, "b": [1, 2]}), variant_hash({"b": [1, 2], "a": 1}))
        self.assertNotEqual(variant_hash({"a": 1}), variant_hash({"a": 2}))
        self.assertRegex(variant_hash({}), r"^sha256:[0-9a-f]{64}$")

    def test_default_bench_dir(self) -> None:
        self.assertEqual(default_bench_dir({"SAILWRIGHT_BENCH_DIR": "/srv/bench"}), Path("/srv/bench"))
        if os.name != "nt":
            self.assertEqual(default_bench_dir({"XDG_CACHE_HOME": "/c"}), Path("/c/sailwright/bench"))
            self.assertEqual(default_bench_dir({}), Path.home() / ".cache" / "sailwright" / "bench")


class EndToEndTest(TempDirTest):
    def run_matrix(self, adapter_cls, variants, reps=2, seed=1, **kwargs):
        summary = make_runner(adapter_cls, self.tmp, **kwargs).run(Matrix(variants=tuple(variants)), reps=reps, seed=seed)
        return summary, read_lines(summary.results_path)

    def test_fake_adapter_end_to_end(self) -> None:
        summary, lines = self.run_matrix(
            FakeBuildAdapter, [Variant("baseline", {}), Variant("fast", {"accel": "kvm", "cache": True})], reps=2
        )
        self.assertEqual((summary.total, summary.invalid), (4, 0))
        self.assertEqual(len(lines), 4)
        for line in lines:
            self.assertEqual(validate_result(line), [])
            self.assertEqual(line["schema_version"], 1)
            self.assertTrue(line["validity"]["valid"], line["validity"])
            self.assertEqual((line["study"], line["environment"], line["exit_code"]), ("vm-build", "container", 0))
            self.assertEqual(line["subject"]["builder"], "fake-builder")
            self.assertEqual(line["host"]["tool_versions"], {"fake-builder": "1.2.3"})
            self.assertEqual(line["host"]["label"], "linux-amd64-example-9000")
            self.assertEqual((line["n_reps"], line["single_sample"]), (2, False))
            self.assertNotIn("/", line["raw_log"])
            phases = {m["phase"]: m["value"] for m in line["metrics"] if m["name"] == "phase_duration"}
            self.assertEqual(phases, {"boot": 1.5, "install": 12.25})
            names = {m["name"] for m in line["metrics"]}
            self.assertLessEqual({"wall_time", "artifact_size", "cache_hits"}, names)
            self.assertEqual(line["variant"]["hash"], variant_hash(line["variant"]["switches"]))
        self.assertEqual({l["accelerator"] for l in lines if l["variant"]["name"] == "fast"}, {"kvm"})
        self.assertEqual({l["accelerator"] for l in lines if l["variant"]["name"] == "baseline"}, {"tcg"})
        self.assertEqual(len(load_results(summary.results_path)), 4)

    def test_single_sample_marker(self) -> None:
        _, lines = self.run_matrix(FakeBuildAdapter, [Variant("only", {})], reps=1)
        self.assertEqual((lines[0]["n_reps"], lines[0]["single_sample"]), (1, True))

    def test_second_adapter_with_other_phases_and_metrics(self) -> None:
        _, lines = self.run_matrix(FakeRuntimeAdapter, [Variant("v1", {}), Variant("v2", {"cpus": 4})], reps=1)
        for line in lines:
            self.assertEqual(validate_result(line), [])
            self.assertEqual((line["study"], line["adapter"], line["accelerator"]), ("vm-runtime", "fake_runtime", "hvf"))
            self.assertEqual(line["subject"], {"os": "fakeos", "arch": "arm64", "os_version": "2.0", "backend": "fake-hypervisor"})
            phases = [m["phase"] for m in line["metrics"] if m["name"] == "phase_duration"]
            self.assertEqual(phases, ["pull", "start", "probe"])
            rps = [m for m in line["metrics"] if m["name"] == "requests_per_second"]
            self.assertEqual(rps, [{"name": "requests_per_second", "value": 1234.5, "unit": "1/s", "phase": "probe", "source": "log"}])
            self.assertTrue(line["validity"]["valid"])

    def test_failing_runs_do_not_abort_the_matrix(self) -> None:
        variants = [
            Variant("ok", {}),
            Variant("crash", {"behaviour": "raise"}),
            Variant("exit3", {"behaviour": "exit3"}),
            Variant("checkfail", {"behaviour": "check_fail"}),
            Variant("badswitch", {"behaviour": "bad_switch"}),
            Variant("badreturn", {"behaviour": "bad_return"}),
        ]
        summary, lines = self.run_matrix(FakeBuildAdapter, variants, reps=2)
        self.assertEqual(summary.total, 12)
        self.assertEqual(summary.invalid, 10)
        by_name = {}
        for line in lines:
            self.assertEqual(validate_result(line), [])
            by_name.setdefault(line["variant"]["name"], []).append(line)
        self.assertTrue(all(l["validity"]["valid"] for l in by_name["ok"]))
        crash = by_name["crash"][0]
        self.assertIsNone(crash["exit_code"])
        self.assertIn("adapter_error.run", crash["validity"]["failed_checks"])
        self.assertIn("exit_code", crash["validity"]["failed_checks"])
        self.assertEqual(by_name["exit3"][0]["exit_code"], 3)
        self.assertEqual(by_name["exit3"][0]["validity"]["failed_checks"], ["exit_code"])
        self.assertEqual(by_name["checkfail"][0]["validity"]["failed_checks"], ["marker"])
        self.assertIn("adapter_error.translate", by_name["badswitch"][0]["validity"]["failed_checks"])
        self.assertIn("adapter_error.run", by_name["badreturn"][0]["validity"]["failed_checks"])
        for line in lines:
            self.assertTrue((summary.session_dir / "runs" / line["run_id"] / line["raw_log"]).is_file())

    def test_core_error_becomes_an_invalid_line(self) -> None:
        runner = make_runner(FakeBuildAdapter, self.tmp)
        with mock.patch.object(Runner, "_execute", side_effect=OSError("disk full")):
            summary = runner.run(Matrix(variants=(Variant("a", {}),)), reps=1, seed=1)
        line = read_lines(summary.results_path)[0]
        self.assertEqual(validate_result(line), [])
        self.assertFalse(line["validity"]["valid"])
        self.assertIn("core_error", line["validity"]["failed_checks"])

    def test_cleanup_keeps_only_the_raw_log_after_validity_checks(self) -> None:
        summary, lines = self.run_matrix(FakeBuildAdapter, [Variant("a", {})], reps=1)
        line = lines[0]
        run_dir = summary.session_dir / "runs" / line["run_id"]
        self.assertEqual(sorted(p.name for p in run_dir.iterdir()), [line["raw_log"]])
        # Checks and artifact size ran before cleanup removed the artifact.
        self.assertIn({"name": "artifact_present", "passed": True}, [{k: c[k] for k in ("name", "passed")} for c in line["validity"]["checks"]])
        self.assertEqual([m["value"] for m in line["metrics"] if m["name"] == "artifact_size"], [4096])

    def test_cleanup_keeps_files_the_adapter_declares(self) -> None:
        summary, lines = self.run_matrix(FakeBuildAdapter, [Variant("a", {"keep": ["manifest.json", "scratch/nested"]})], reps=1)
        run_dir = summary.session_dir / "runs" / lines[0]["run_id"]
        kept = sorted(str(p.relative_to(run_dir)) for p in run_dir.rglob("*"))
        self.assertEqual(kept, sorted([lines[0]["raw_log"], "manifest.json", "scratch", "scratch/nested", "scratch/nested/tmp.bin"]))

    def test_cleanup_can_be_disabled(self) -> None:
        summary, lines = self.run_matrix(FakeBuildAdapter, [Variant("a", {})], reps=1, cleanup=False)
        self.assertTrue((summary.session_dir / "runs" / lines[0]["run_id"] / "disk.img").is_file())

    def test_cleanup_rejects_escaping_keep_paths_and_unlinks_symlinks(self) -> None:
        run_dir = self.tmp / "run"
        run_dir.mkdir()
        outside = self.tmp / "outside.txt"
        outside.write_text("keep me")
        (run_dir / "raw.log").write_text("log")
        (run_dir / "link").symlink_to(outside)
        (run_dir / "disk.img").write_bytes(b"\0" * 16)
        with self.assertRaises(AdapterError):
            cleanup_run_dir(run_dir, ["raw.log", "../outside.txt"])
        # The escaping entry is ignored; everything else is still cleaned up.
        self.assertEqual([p.name for p in run_dir.iterdir()], ["raw.log"])
        self.assertTrue(outside.is_file())

    def test_cleanup_drops_kept_symlinks_and_unusable_keep_entries(self) -> None:
        run_dir = self.tmp / "run"
        run_dir.mkdir()
        outside = self.tmp / "outside.log"
        outside.write_text("not ours")
        (run_dir / "raw.log").symlink_to(outside)
        (run_dir / "manifest.json").write_text("{}")
        real_commonpath = os.path.commonpath

        def commonpath(paths):
            if any(p.endswith("other-drive") for p in paths):
                raise ValueError("Paths don't have the same drive")
            return real_commonpath(paths)

        with mock.patch("scripts.bench.core.os.path.commonpath", side_effect=commonpath):
            with self.assertRaises(AdapterError) as caught:
                cleanup_run_dir(run_dir, ["raw.log", "manifest.json", "other-drive"])
        self.assertIn("raw.log", str(caught.exception))
        self.assertIn("other-drive", str(caught.exception))
        self.assertEqual([p.name for p in run_dir.iterdir()], ["manifest.json"])
        self.assertTrue(outside.is_file())

    def test_escaping_keep_entry_does_not_block_cleanup_in_a_run(self) -> None:
        summary, lines = self.run_matrix(FakeBuildAdapter, [Variant("a", {"keep": ["../x", "manifest.json"]})], reps=1)
        run_dir = summary.session_dir / "runs" / lines[0]["run_id"]
        self.assertEqual(sorted(p.name for p in run_dir.iterdir()), sorted([lines[0]["raw_log"], "manifest.json"]))
        self.assertIn("adapter_error.cleanup", lines[0]["validity"]["failed_checks"])

    def test_identifiers_named_like_local_user_or_host_are_not_rewritten(self) -> None:
        sanitizer = Sanitizer(hostnames=["build"], usernames=["ubuntu", "fake"], home_dirs=[PLANTED_HOME])
        runner = Runner(
            FakeBuildAdapter, self.tmp, sanitizer=sanitizer, host=FAKE_HOST, environment="host", commit=COMMIT
        )
        variants = (Variant("ubuntu", {"os": "ubuntu"}), Variant("build", {}), Variant("ubuntu_x", {"note": "ubuntu"}))
        summary = runner.run(Matrix(variants=variants), reps=2, seed=5)
        lines = read_lines(summary.results_path)
        self.assertEqual((summary.total, summary.invalid, len(lines)), (6, 0, 6))
        for line in lines:
            self.assertEqual(validate_result(line), [])
            self.assertTrue(line["validity"]["valid"], line["validity"])
            self.assertEqual(line["adapter"], "fake_build")
            self.assertEqual(line["subject"]["builder"], "fake-builder")
            self.assertEqual(line["host"]["tool_versions"], {"fake-builder": "1.2.3"})
            self.assertIn(line["variant"]["name"], line["run_id"])
        names = {line["variant"]["name"] for line in lines}
        self.assertEqual(names, {"ubuntu", "build", "ubuntu_x"})
        ubuntu = next(l for l in lines if l["variant"]["name"] == "ubuntu")
        self.assertEqual(ubuntu["subject"]["os"], "ubuntu")
        # Free text is still sanitized.
        ubuntu_x = next(l for l in lines if l["variant"]["name"] == "ubuntu_x")
        self.assertEqual(ubuntu_x["variant"]["switches"], {"note": "<user>"})

    def test_subject_descriptors_keep_words_equal_to_user_or_host_names(self) -> None:
        sanitizer = Sanitizer(hostnames=["ubuntu"], usernames=["ubuntu", "root"], home_dirs=["/root"])
        runner = Runner(FakeBuildAdapter, self.tmp, sanitizer=sanitizer, host=FAKE_HOST, environment="host", commit=COMMIT)
        switches = {"os_version": "Ubuntu 24.04.1 LTS", "edition": "root server at /root/x on 10.0.0.5"}
        summary = runner.run(Matrix(variants=(Variant("a", switches),)), reps=1, seed=1)
        line = read_lines(summary.results_path)[0]
        self.assertEqual(validate_result(line), [])
        self.assertEqual(line["subject"]["os_version"], "Ubuntu 24.04.1 LTS")
        # Path and address redaction still apply; only name replacement is skipped.
        self.assertEqual(line["subject"]["edition"], "root server at <home>/x on <ip>")
        # Other free text still gets name replacement.
        self.assertEqual(line["variant"]["switches"]["os_version"], "<host> 24.04.1 LTS")

    def test_bad_names_cost_one_record_not_the_run(self) -> None:
        _, lines = self.run_matrix(FakeBuildAdapter, [Variant("bad", {"behaviour": "bad_names"})], reps=1)
        line = lines[0]
        self.assertEqual(validate_result(line), [])
        self.assertEqual(line["exit_code"], 0)
        self.assertFalse(line["validity"]["valid"])
        self.assertEqual(line["validity"]["failed_checks"], ["adapter_error.parse", "adapter_error.parse"])
        self.assertEqual(line["subject"]["os"], "fakeos")
        names = {m["name"] for m in line["metrics"]}
        self.assertLessEqual({"wall_time", "phase_duration", "cache_hits", "artifact_size"}, names)
        self.assertNotIn("cache hits per sec", names)
        checks = {c["name"]: c["passed"] for c in line["validity"]["checks"]}
        self.assertTrue(checks["exit_code"])
        self.assertTrue(checks["marker"])

    def test_bad_subject_and_tool_names_are_reported_not_fatal(self) -> None:
        class OddAdapter(FakeBuildAdapter):
            name = "fake_odd"

            def subject(self, switches):
                return Subject(os="Some OS 11", arch="amd64")

            def tool_versions(self):
                return {"good-tool": "2.0", "bad tool": "1.0"}

        _, lines = self.run_matrix(OddAdapter, [Variant("a", {})], reps=1)
        line = lines[0]
        self.assertEqual(validate_result(line), [])
        self.assertEqual(line["host"]["tool_versions"], {"good-tool": "2.0"})
        self.assertEqual(line["subject"], {"os": "unknown", "arch": "unknown"})
        self.assertIn("adapter_error.subject", line["validity"]["failed_checks"])
        self.assertIn("adapter_error.tool_versions", line["validity"]["failed_checks"])
        self.assertEqual(line["exit_code"], 0)

    def test_failing_fallback_never_aborts_the_matrix(self) -> None:
        runner = make_runner(FakeBuildAdapter, self.tmp)
        with mock.patch.object(Runner, "_finish", side_effect=BenchError("simulated schema failure")):
            summary = runner.run(Matrix(variants=(Variant("a", {}), Variant("b", {}))), reps=2, seed=1)
        lines = read_lines(summary.results_path)
        self.assertEqual((summary.total, summary.invalid, len(lines)), (4, 4, 4))
        self.assertEqual(summary.failed_runs, [l["run_id"] for l in lines])
        for line in lines:
            self.assertEqual(validate_result(line), [])
            self.assertIn("core_error", line["validity"]["failed_checks"])
            self.assertIn("core_error.fallback", line["validity"]["failed_checks"])

    def test_sanitization_of_every_string(self) -> None:
        summary, lines = self.run_matrix(
            LeakyFakeAdapter,
            [Variant("leaky", {"mirror": f"http://{fake_adapters.PLANTED_IPV4}/x", "dir": f"{PLANTED_HOME}/out"})],
            reps=1,
        )
        text = summary.results_path.read_text(encoding="utf-8")
        forbidden = [*PLANTED_VALUES, "fe80::1", "52:54:00:12:34:56", "C:\\\\Users", "/var/tmp", str(self.tmp)]
        hostname = socket.gethostname()
        if len(hostname) >= 3:
            forbidden.append(hostname)
        for value in forbidden:
            with self.subTest(value=value):
                self.assertNotIn(value.lower(), text.lower())
        line = lines[0]
        self.assertEqual(validate_result(line), [])
        self.assertIn("<ip>", text)
        self.assertEqual(line["subject"]["edition"], "built in <home>/x via <ip>")
        self.assertIn("<home>", line["variant"]["switches"]["dir"])
        upload = next(c for c in line["validity"]["checks"] if c["name"] == "upload")
        self.assertNotIn(fake_adapters.PLANTED_IPV6, upload["detail"])
        # Names inside angle brackets (the usual author/mail form) are redacted too.
        self.assertIn("author <<user>@<host>> owner <<user>>", upload["detail"])
        self.assertIn("<<user>@<host>>", line["host"]["tool_versions"]["fake-builder"])


class ReparseTest(TempDirTest):
    def test_reparse_rebuilds_from_raw_logs_and_keeps_old_file(self) -> None:
        summary = make_runner(FakeBuildAdapter, self.tmp).run(
            Matrix(variants=(Variant("a", {}), Variant("crash", {"behaviour": "raise"}))), reps=2, seed=3
        )
        before_text = summary.results_path.read_text(encoding="utf-8")
        before = read_lines(summary.results_path)
        # One run's raw log is gone: its line must be kept, not lost.
        gone = before[0]
        (summary.session_dir / "runs" / gone["run_id"] / gone["raw_log"]).unlink()

        sanitizer = Sanitizer.for_local_host()
        result = reparse_session(summary.session_dir, adapter_override="fake_build_v2", sanitizer=sanitizer)
        self.assertEqual((result.rebuilt, result.kept), (3, 1))
        self.assertEqual(result.backup_path.read_text(encoding="utf-8"), before_text)
        after = read_lines(summary.results_path)
        self.assertEqual([l["run_id"] for l in after], [l["run_id"] for l in before])
        self.assertEqual(after[0], gone)
        for old, new in zip(before[1:], after[1:]):
            self.assertEqual(validate_result(new), [])
            self.assertEqual(new["adapter"], "fake_build_v2")
            self.assertIn("reparsed_at", new)
            self.assertIn("phases_total", {m["name"] for m in new["metrics"]})
            core_old = [m for m in old["metrics"] if m["source"] != "log"]
            self.assertEqual([m for m in new["metrics"] if m["source"] != "log"], core_old)
            self.assertEqual(new["validity"]["valid"], old["validity"]["valid"])
            self.assertEqual(
                [c for c in new["validity"]["checks"] if c["source"] != "log"],
                [c for c in old["validity"]["checks"] if c["source"] != "log"],
            )

    def test_reparse_keeps_results_file_in_place_until_replaced(self) -> None:
        summary = make_runner(FakeRuntimeAdapter, self.tmp).run(Matrix(variants=(Variant("a", {}),)), reps=1, seed=1)
        before = summary.results_path.read_text(encoding="utf-8")
        seen: list[bool] = []
        real_replace = os.replace

        def replace(src, dst):
            seen.append(summary.results_path.is_file())
            return real_replace(src, dst)

        with mock.patch("scripts.bench.core.os.replace", side_effect=replace):
            result = reparse_session(summary.session_dir, sanitizer=Sanitizer.for_local_host())
        self.assertEqual(seen, [True])
        self.assertEqual(result.backup_path.read_text(encoding="utf-8"), before)

    def test_reparse_heals_a_parser_crash(self) -> None:
        summary = make_runner(FakeBuildAdapter, self.tmp).run(
            Matrix(variants=(Variant("a", {"behaviour": "parse_crash"}),)), reps=1, seed=1
        )
        (before,) = read_lines(summary.results_path)
        self.assertFalse(before["validity"]["valid"])
        self.assertEqual(before["validity"]["failed_checks"], ["adapter_error.parse"])
        crash = next(c for c in before["validity"]["checks"] if c["name"] == "adapter_error.parse")
        self.assertEqual(crash["source"], "log")
        self.assertNotIn("phase_duration", {m["name"] for m in before["metrics"]})

        result = reparse_session(summary.session_dir, adapter_override="fake_build_v2", sanitizer=Sanitizer.for_local_host())
        self.assertEqual((result.rebuilt, result.kept), (1, 0))
        (after,) = read_lines(summary.results_path)
        self.assertEqual(validate_result(after), [])
        self.assertTrue(after["validity"]["valid"], after["validity"])
        self.assertNotIn("adapter_error.parse", {c["name"] for c in after["validity"]["checks"]})
        log_metrics = {m["name"] for m in after["metrics"] if m["source"] == "log"}
        self.assertLessEqual({"phase_duration", "cache_hits", "phases_total"}, log_metrics)

    def test_reparse_is_idempotent_with_placeholder_word_names(self) -> None:
        sanitizer = Sanitizer(hostnames=["host"], usernames=["user", "home"], home_dirs=["/home/user"])
        runner = Runner(FakeBuildAdapter, self.tmp, sanitizer=sanitizer, host=FAKE_HOST, environment="host", commit=COMMIT)
        switches = {"note": "user home on host in /home/user/x", "behaviour": "check_fail"}
        summary = runner.run(Matrix(variants=(Variant("a", switches),)), reps=1, seed=1)
        (before,) = read_lines(summary.results_path)
        self.assertEqual(before["variant"]["switches"]["note"], "<user> <user> on <host> in <home>/x")
        reparse_session(summary.session_dir, sanitizer=sanitizer)
        (first,) = read_lines(summary.results_path)
        reparse_session(summary.session_dir, sanitizer=sanitizer)
        (second,) = read_lines(summary.results_path)
        first.pop("reparsed_at")
        second.pop("reparsed_at")
        self.assertEqual(first, second)
        self.assertEqual(second["variant"], before["variant"])
        self.assertEqual(second["host"], before["host"])
        self.assertEqual(second["subject"], before["subject"])
        key = lambda c: c["name"]  # noqa: E731
        self.assertEqual(sorted(second["validity"]["checks"], key=key), sorted(before["validity"]["checks"], key=key))

    def test_reparse_ignores_a_symlinked_raw_log(self) -> None:
        summary = make_runner(FakeBuildAdapter, self.tmp).run(Matrix(variants=(Variant("a", {}),)), reps=1, seed=1)
        (line,) = read_lines(summary.results_path)
        log_path = summary.session_dir / "runs" / line["run_id"] / line["raw_log"]
        target = self.tmp / "elsewhere.log"
        target.write_text(log_path.read_text(encoding="utf-8"))
        log_path.unlink()
        log_path.symlink_to(target)
        result = reparse_session(summary.session_dir, sanitizer=Sanitizer.for_local_host())
        self.assertEqual((result.rebuilt, result.kept), (0, 1))

    def test_reparse_with_recorded_adapter_is_idempotent(self) -> None:
        summary = make_runner(FakeRuntimeAdapter, self.tmp).run(Matrix(variants=(Variant("a", {}),)), reps=2, seed=1)
        before = read_lines(summary.results_path)
        reparse_session(summary.session_dir, sanitizer=Sanitizer.for_local_host())
        after = read_lines(summary.results_path)
        for old, new in zip(before, after):
            new.pop("reparsed_at")
            self.assertEqual(old, new)


class RegistryTest(unittest.TestCase):
    def test_resolve_by_name_and_module_path(self) -> None:
        self.assertIs(resolve_adapter("fake_build"), FakeBuildAdapter)
        self.assertIs(resolve_adapter("scripts.bench.tests.fake_adapters:FakeRuntimeAdapter"), FakeRuntimeAdapter)
        for bad in ("does_not_exist", "Bad-Name", "scripts.bench.tests.fake_adapters:Nope", "no.such.module:X"):
            with self.subTest(bad=bad), self.assertRaises(AdapterError):
                resolve_adapter(bad)

    def test_duplicate_names_are_rejected(self) -> None:
        with self.assertRaises(AdapterError):

            @register_adapter
            class Clash(FakeBuildAdapter):  # noqa: F811 - intentionally clashing name
                name = "fake_build"


class HostInfoTest(unittest.TestCase):
    def test_label_and_slug(self) -> None:
        self.assertEqual(cpu_slug("AMD Ryzen 9 7950X 16-Core Processor"), "amd-ryzen-9-7950x-16-core")
        self.assertEqual(cpu_slug("Intel(R) Core(TM) i7-9750H CPU @ 2.60GHz"), "intel-core-i7-9750h")
        self.assertEqual(host_label("Darwin", "arm64", "Apple M2 Pro"), "darwin-arm64-apple-m2-pro")

    def test_environment_override(self) -> None:
        self.assertEqual(detect_environment({"SAILWRIGHT_BENCH_ENVIRONMENT": "host"}), "host")
        self.assertIn(detect_environment({}), ("host", "container"))
        with self.assertRaises(ValueError):
            detect_environment({"SAILWRIGHT_BENCH_ENVIRONMENT": "vm"})


class CliTest(TempDirTest):
    def call(self, *argv: str) -> tuple[int, str]:
        out = io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(out):
            code = bench.main(list(argv))
        return code, out.getvalue()

    def test_run_reparse_plot(self) -> None:
        matrix = self.tmp / "matrix.json"
        matrix.write_text(json.dumps({"adapter": "fake_build", "variants": [{"name": "a"}, {"name": "b", "switches": {"accel": "kvm"}}]}))
        bench_dir = self.tmp / "out"
        with mock.patch.dict(os.environ, {"SAILWRIGHT_BENCH_DIR": str(bench_dir)}):
            code, out = self.call("run", "--matrix", str(matrix), "--reps", "2", "--seed", "11")
            self.assertEqual(code, 0, out)
            (session_dir,) = [p for p in bench_dir.iterdir() if p.is_dir()]
            lines = read_lines(session_dir / "results.jsonl")
            self.assertEqual(len(lines), 4)
            self.assertTrue(all(validate_result(l) == [] for l in lines))

            code, out = self.call("reparse", "--session", session_dir.name)
            self.assertEqual(code, 0, out)
            self.assertIn("rebuilt 4 lines", out)
            self.assertEqual(len(list(session_dir.glob("results.jsonl.bak-*"))), 1)

            code, out = self.call("plot", "--session", str(session_dir), "--summary-only")
            self.assertEqual(code, 0, out)
            summary_md = (session_dir / "summary.md").read_text()
            self.assertIn("| `a` | 2 |", summary_md)

    def test_run_with_invalid_runs_exits_1_after_the_whole_matrix(self) -> None:
        matrix = self.tmp / "matrix.json"
        matrix.write_text(json.dumps({"adapter": "fake_build", "variants": [{"name": "ok"}, {"name": "bad", "switches": {"behaviour": "exit3"}}]}))
        bench_dir = self.tmp / "out"
        code, out = self.call("--bench-dir", str(bench_dir), "run", "--matrix", str(matrix), "--reps", "2", "--seed", "4")
        self.assertEqual(code, 1, out)
        self.assertIn("4 runs, 2 invalid", out)
        (session_dir,) = [p for p in bench_dir.iterdir() if p.is_dir()]
        lines = read_lines(session_dir / "results.jsonl")
        self.assertEqual(len(lines), 4)
        failed = [l["run_id"] for l in lines if not l["validity"]["valid"]]
        self.assertEqual(len(failed), 2)
        self.assertIn("invalid runs: " + ", ".join(failed), out)
        self.assertIn("results: ", out)

    def test_plot_reads_only_results_jsonl(self) -> None:
        summary = make_runner(FakeRuntimeAdapter, self.tmp).run(Matrix(variants=(Variant("a", {}),)), reps=2, seed=1)
        lone = self.tmp / "lone"
        lone.mkdir()
        (lone / "results.jsonl").write_bytes(summary.results_path.read_bytes())
        code, out = self.call("plot", "--session", str(lone), "--summary-only")
        self.assertEqual(code, 0, out)
        self.assertEqual(sorted(p.name for p in lone.iterdir()), ["results.jsonl", "summary.md"])
        self.assertIn("| `a` | 2 |", (lone / "summary.md").read_text())

    def test_plot_without_matplotlib_writes_summary_and_exits_2(self) -> None:
        summary = make_runner(FakeRuntimeAdapter, self.tmp).run(Matrix(variants=(Variant("a", {}),)), reps=1, seed=1)
        with mock.patch("scripts.bench.plot.matplotlib_available", return_value=False):
            code, out = self.call("plot", "--session", str(summary.session_dir))
        self.assertEqual(code, 2, out)
        self.assertIn("matplotlib", out)
        self.assertTrue((summary.session_dir / "summary.md").is_file())

    def test_dry_run_prints_every_run_and_creates_nothing(self) -> None:
        matrix = self.tmp / "matrix.json"
        matrix.write_text(json.dumps({"adapter": "fake_build", "variants": [{"name": "a"}, {"name": "b", "switches": {"accel": "kvm"}}]}))
        bench_dir = self.tmp / "out"
        code, out = self.call("--bench-dir", str(bench_dir), "run", "--matrix", str(matrix), "--reps", "2", "--seed", "3", "--dry-run")
        self.assertEqual(code, 0, out)
        self.assertEqual(len([l for l in out.splitlines() if l.startswith("[")]), 4)
        self.assertIn("seed 3", out)
        self.assertFalse(bench_dir.exists())

    def test_unexpected_harness_errors_exit_2_without_traceback(self) -> None:
        matrix = self.tmp / "matrix.json"
        matrix.write_text(json.dumps({"adapter": "fake_build", "variants": [{"name": "a"}]}))
        blocker = self.tmp / "a-file"
        blocker.write_text("not a directory")
        self.enterContext(mock.patch.dict(os.environ))
        os.environ.pop("SAILWRIGHT_BENCH_DEBUG", None)
        code, out = self.call("--bench-dir", str(blocker / "sub"), "run", "--matrix", str(matrix), "--reps", "1")
        self.assertEqual(code, 2, out)
        self.assertIn("bench: error: ", out)
        self.assertNotIn("Traceback", out)

        with mock.patch.object(FakeBuildAdapter, "__init__", side_effect=RuntimeError("constructor broke")):
            code, out = self.call("--bench-dir", str(self.tmp / "o"), "run", "--matrix", str(matrix), "--reps", "1")
        self.assertEqual(code, 2, out)
        self.assertIn("bench: error: RuntimeError: constructor broke", out)
        self.assertNotIn("Traceback", out)

        with mock.patch.object(FakeBuildAdapter, "__init__", side_effect=RuntimeError("constructor broke")), \
                mock.patch.dict(os.environ, {"SAILWRIGHT_BENCH_DEBUG": "1"}):
            code, out = self.call("--bench-dir", str(self.tmp / "o"), "run", "--matrix", str(matrix), "--reps", "1")
        self.assertEqual(code, 2, out)
        self.assertIn("Traceback", out)
        self.assertIn("bench: error: RuntimeError: constructor broke", out)

    def test_adapter_flag_overrides_matrix_and_errors_exit_2(self) -> None:
        matrix = self.tmp / "matrix.json"
        matrix.write_text(json.dumps([{"name": "a"}]))
        code, out = self.call("--bench-dir", str(self.tmp / "o"), "run", "--matrix", str(matrix), "--reps", "1")
        self.assertEqual(code, 2)
        self.assertIn("no adapter", out)
        code, out = self.call("--bench-dir", str(self.tmp / "o"), "run", "--matrix", str(matrix), "--reps", "1", "--adapter", "fake_runtime")
        self.assertEqual(code, 0, out)
        code, _ = self.call("--bench-dir", str(self.tmp / "o"), "reparse", "--session", "missing")
        self.assertEqual(code, 2)


if __name__ == "__main__":
    unittest.main()
