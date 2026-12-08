"""Tests of the packer_qemu_ubuntu adapter with fixture logs.

The fixtures in ``fixtures/packer_qemu_ubuntu`` are built from the documented
``packer build -machine-readable`` format (QEMU plugin v1.1.8 messages), the
wrapper's ``set -x`` trace and the template's SW_BENCH_* marker lines. They
are not recorded builds: the first measurement run checks the parser against
a real log.
"""

from __future__ import annotations

import contextlib
import io
import json
import os
import re
import select
import shlex
import signal
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from pathlib import Path
from unittest import mock

from scripts.bench import core
from scripts.bench.adapter import RunContext, resolve_adapter
from scripts.bench.adapters import packer_qemu_ubuntu as pq
from scripts.bench.core import load_matrix, load_results, parse_matrix, parsed_to_records, reparse_session
from scripts.bench.disk import allocated_bytes, allocated_tree_bytes
from scripts.bench.hostinfo import HostInfo
from scripts.bench.sanitize import Sanitizer
from scripts.bench.tests.fake_adapters import PLANTED_HOST, PLANTED_USER

FIXTURES = Path(__file__).resolve().parent / "fixtures" / "packer_qemu_ubuntu"
REPO_ROOT = Path(__file__).resolve().parents[3]
BASELINE_MATRIX = REPO_ROOT / "docs" / "benchmarks" / "qemu-linux-build" / "matrix-baseline.json"


def fixture(name: str) -> str:
    return (FIXTURES / name).read_text(encoding="utf-8")


def _ts_of(text: str, needle: str) -> str:
    return next(l.split(",", 1)[0] for l in text.splitlines() if needle in l and re.match(r"^\d{10},", l))


def phases(parsed) -> dict[str, float]:
    return {p.name: p.duration_s for p in parsed.phases}


def checks(parsed) -> dict[str, tuple[bool, str]]:
    return {c.name: (c.passed, c.detail) for c in parsed.checks}


def failed(parsed) -> list[str]:
    return [c.name for c in parsed.checks if not c.passed]


def context(run_dir: Path, switches: dict, adapter: pq.PackerQemuUbuntu | None = None) -> RunContext:
    adapter = adapter or pq.PackerQemuUbuntu()
    return RunContext(
        run_id="0001-v-r1",
        run_dir=run_dir,
        log_path=run_dir / "0001-v-r1.log",
        variant="v",
        switches=switches,
        repetition=1,
        invocation=adapter.translate(switches),
    )


class ParserTest(unittest.TestCase):
    def test_amd64_kvm_server_phases_and_checks(self) -> None:
        text = fixture("amd64-kvm-server.txt")
        parsed = pq.parse_log(text)
        self.assertEqual(
            phases(parsed),
            {
                "boot": 3.0,
                "install": 392.0,
                "cloudinit": 60.0,
                "apt_base": 120.0,
                "apt_desktop": 1.0,
                "finalize": 4.0,
                "shutdown": 29.0,
                "export": 20.0,
                "total": 680.0,
            },
        )
        self.assertEqual([p.name for p in parsed.phases], list(pq.PHASE_ORDER))
        self.assertEqual(failed(parsed), [])
        self.assertEqual(checks(parsed)["guest.kernel"][1], "running 6.8.0-90-generic (generic); next boot vmlinuz-6.8.0-90-generic")
        self.assertEqual(checks(parsed)["accelerator"], (True, "expected kvm, wrapper chose kvm"))
        self.assertEqual(checks(parsed)["guest.apt_proxy"], (True, "no apt proxy settings"))
        self.assertEqual(pq.detect_accelerator(text), "kvm")

    def test_proxy_check_failure_and_missing_marker(self) -> None:
        log = fixture("amd64-kvm-server.txt")
        residue = log.replace("apt_proxy pass no apt proxy settings", "apt_proxy fail apt proxy configured")
        self.assertEqual(failed(pq.parse_log(residue)), ["guest.apt_proxy"])
        incomplete = "\n".join(line for line in log.splitlines() if "SW_BENCH_CHECK apt_proxy" not in line)
        self.assertEqual(failed(pq.parse_log(incomplete)), ["guest.apt_proxy"])
        older = incomplete.replace("SW_BENCH_ADAPTER expect apt_proxy=off\n", "")
        self.assertEqual(failed(pq.parse_log(older)), [])

    def test_fixture_totals_start_at_the_iso_retrieval_record(self) -> None:
        for path in sorted(FIXTURES.glob("*.txt")):
            with self.subTest(fixture=path.name):
                text = fixture(path.name)
                first = next(line for line in text.splitlines() if re.match(r"^\d{10},", line))
                start, record = first.split(",", 1)
                self.assertEqual(record, ",ui,say,==> qemu.ubuntu: Retrieving ISO")
                if "Build 'qemu.ubuntu' finished after" in text:
                    end = _ts_of(text, "Build 'qemu.ubuntu' finished after")
                    self.assertEqual(phases(pq.parse_log(text))["total"], int(end) - int(start))

    def test_server_without_apt_desktop_markers_is_complete(self) -> None:
        parsed = pq.parse_log(fixture("arm64-tcg-server.txt"))
        self.assertNotIn("apt_desktop", phases(parsed))
        self.assertEqual(phases(parsed)["install"], 2392.0)
        self.assertEqual(checks(parsed)["phases.complete"], (True, "all required phases found"))
        self.assertEqual(failed(parsed), [])

    def test_desktop_retry_spans_every_attempt(self) -> None:
        parsed = pq.parse_log(fixture("amd64-kvm-desktop.txt"))
        self.assertEqual(phases(parsed)["apt_desktop"], 900.0)
        self.assertEqual(phases(parsed)["apt_base"], 120.0)  # first start to last end, including the failed attempt
        attempts = {m.phase: m.value for m in parsed.metrics if m.name == "phase_attempts"}
        self.assertEqual(attempts["apt_base"], 2)
        self.assertIn("guest.gdm3", checks(parsed))
        # Guest stderr arrives as ui,error; it is counted but does not fail the build.
        self.assertEqual([m.value for m in parsed.metrics if m.name == "ui_error_lines"], [1])
        self.assertEqual(failed(parsed), [])

    def test_final_retry_needs_an_end_after_its_start_in_log_order(self) -> None:
        text = fixture("amd64-kvm-server.txt")
        end = next(line for line in text.splitlines() if "SW_BENCH_PHASE apt_base end" in line)
        # A previous end at the very same timestamp cannot close the retry.
        retry = end.removesuffix("end") + "start"
        incomplete = text.replace(end, f"{end}\n{retry}")
        parsed = pq.parse_log(incomplete)
        self.assertNotIn("apt_base", phases(parsed))
        self.assertEqual(checks(parsed)["phases.complete"], (False, "missing: apt_base"))
        attempts = {m.phase: m.value for m in parsed.metrics if m.name == "phase_attempts"}
        self.assertEqual(attempts["apt_base"], 2)

        complete = incomplete.replace(retry, f"{retry}\n{end}")
        parsed = pq.parse_log(complete)
        self.assertEqual(phases(parsed)["apt_base"], 120.0)
        self.assertEqual(failed(parsed), [])

    def test_tcg_from_forced_software_emulation(self) -> None:
        text = fixture("arm64-tcg-server.txt")
        self.assertEqual(pq.detect_accelerator(text), "tcg")
        self.assertEqual(checks(pq.parse_log(text))["accelerator"], (True, "expected tcg, wrapper chose tcg"))

    def test_accelerator_from_the_packer_build_trace(self) -> None:
        cross = "+ packer build -machine-readable -var host_os=linux -var host_arch=amd64 -var use_hardware_acceleration=true -var arch=arm64 x.pkr.hcl"
        native = cross.replace("arch=arm64", "arch=amd64")
        quoted = "+ packer build -var host_os=linux -var host_arch=arm64 -var 'cache_dir=/a b' -var use_hardware_acceleration=true -var arch=arm64 t"
        self.assertEqual(pq.detect_accelerator(cross), "tcg")
        self.assertEqual(pq.detect_accelerator(native), "kvm")
        self.assertEqual(pq.detect_accelerator(quoted), "kvm")
        self.assertEqual(pq.detect_accelerator("nothing here"), None)

    def test_kvm_fallback_makes_a_kvm_run_invalid(self) -> None:
        text = fixture("amd64-kvm-server.txt")
        text = text.replace("KVM acceleration probe succeeded; using hardware acceleration.", "KVM acceleration is unavailable or incomplete on this host; falling back to software emulation.")
        text = text.replace("use_hardware_acceleration=true", "use_hardware_acceleration=false")
        parsed = pq.parse_log(text)
        self.assertEqual(checks(parsed)["accelerator"], (False, "expected kvm, wrapper chose tcg"))

    def test_desktop_without_apt_desktop_markers_is_incomplete(self) -> None:
        text = fixture("amd64-kvm-desktop.txt")
        self.assertEqual(pq.detect_edition(text), "desktop")
        cut = "\n".join(l for l in text.splitlines() if "SW_BENCH_PHASE apt_desktop" not in l) + "\n"
        parsed = pq.parse_log(cut)
        self.assertEqual(checks(parsed)["phases.complete"], (False, "missing: apt_desktop"))
        # Only a start marker: the phase is not complete either.
        half = "\n".join(l for l in text.splitlines() if "SW_BENCH_PHASE apt_desktop end" not in l) + "\n"
        self.assertEqual(checks(pq.parse_log(half))["phases.complete"], (False, "missing: apt_desktop"))

    def test_desktop_edition_from_the_adapter_header_without_a_trace(self) -> None:
        text = fixture("amd64-kvm-desktop.txt")
        lines = [l for l in text.splitlines() if not l.startswith("+ packer build") and "SW_BENCH_PHASE apt_desktop" not in l]
        self.assertIsNone(pq.detect_edition("\n".join(lines)))
        with_header = "SW_BENCH_ADAPTER expect ubuntu_type=desktop\n" + "\n".join(lines) + "\n"
        self.assertEqual(pq.detect_edition(with_header), "desktop")
        self.assertEqual(checks(pq.parse_log(with_header))["phases.complete"], (False, "missing: apt_desktop"))
        self.assertEqual(pq.detect_edition(fixture("amd64-kvm-server.txt")), "server")

    def test_non_positive_total_is_invalid(self) -> None:
        text = re.sub(r"(?m)^\d{10},", "1764930000,", fixture("amd64-kvm-server.txt"))
        parsed = pq.parse_log(text)
        self.assertNotIn("total", phases(parsed))
        self.assertEqual(checks(parsed)["phases.complete"], (False, "total not positive (0 s)"))
        self.assertIn("phases.complete", failed(parsed))

    def test_same_second_subphases_stay_valid(self) -> None:
        # A server's apt_desktop skip and an export that finishes in the same
        # second are legitimate zero-length phases at whole-second resolution.
        text = fixture("amd64-kvm-server.txt")
        text = re.sub(r"(?m)^\d{10}(,,ui,(?:say|message),.*SW_BENCH_PHASE apt_desktop end)", lambda m: _ts_of(text, "SW_BENCH_PHASE apt_desktop start") + m.group(1), text)
        finished = _ts_of(text, "Running post-processor:")
        text = re.sub(r"(?m)^\d{10}(,,ui,say,Build 'qemu\.ubuntu' finished after)", lambda m: finished + m.group(1), text)
        parsed = pq.parse_log(text)
        self.assertEqual(phases(parsed)["apt_desktop"], 0.0)
        self.assertEqual(phases(parsed)["export"], 0.0)
        self.assertGreater(phases(parsed)["total"], 0)
        self.assertEqual(failed(parsed), [])

    def test_decision_that_differs_from_the_request(self) -> None:
        # A tcg request whose wrapper trace shows a native KVM build.
        text = fixture("arm64-tcg-server.txt").replace("SW_BENCH_ADAPTER expect accelerator=tcg", "SW_BENCH_ADAPTER expect accelerator=kvm")
        self.assertEqual(checks(pq.parse_log(text))["accelerator"], (False, "expected kvm, wrapper chose tcg"))

    def test_failed_build(self) -> None:
        parsed = pq.parse_log(fixture("amd64-failed-ssh-timeout.txt"))
        self.assertEqual(phases(parsed), {"boot": 3.0})
        result = checks(parsed)
        self.assertEqual(result["packer.build"], (False, "Build 'qemu.ubuntu' errored after 1 hour 10 seconds: Timeout waiting for SSH."))
        self.assertFalse(result["phases.complete"][0])
        self.assertIn("install", result["phases.complete"][1])
        self.assertNotIn("apt_desktop", result["phases.complete"][1])
        self.assertEqual(result["guest.validate"][0], False)

    def test_invalid_guest_checks(self) -> None:
        parsed = pq.parse_log(fixture("amd64-kvm-server-invalid-checks.txt"))
        self.assertEqual(sorted(failed(parsed)), ["guest.dns", "guest.systemd"])
        # The escaped comma in the detail is decoded.
        self.assertEqual(checks(parsed)["guest.systemd"][1], "degraded: failed units a.service, b.service")
        self.assertEqual(phases(parsed)["total"], 680.0)

    def test_tolerated_systemd_failure_keeps_run_valid(self) -> None:
        detail = "state=degraded tolerated_failed_units=fwupd-refresh.service"
        text = fixture("amd64-kvm-server.txt").replace(
            "SW_BENCH_CHECK systemd pass running", f"SW_BENCH_CHECK systemd pass {detail}"
        )
        parsed = pq.parse_log(text)
        self.assertEqual(checks(parsed)["guest.systemd"], (True, detail))
        self.assertEqual(failed(parsed), [])

    def test_truncated_log_and_unfinished_phase(self) -> None:
        text = fixture("amd64-kvm-server.txt")
        cut = text[: text.index("SW_BENCH_PHASE apt_base end")]
        parsed = pq.parse_log(cut.rsplit("\n", 1)[0] + "\n")
        self.assertNotIn("apt_base", phases(parsed))
        self.assertNotIn("total", phases(parsed))
        self.assertEqual(checks(parsed)["packer.build"], (False, "build did not finish"))

    def test_log_without_machine_readable_lines(self) -> None:
        parsed = pq.parse_log("==> qemu.ubuntu: Starting VM, booting from CD-ROM\n")
        self.assertEqual(parsed.phases, [])
        self.assertIn("log.machine_readable", failed(parsed))

    def test_unescape_and_multi_line_messages(self) -> None:
        line = "1764930000,,ui,message,    qemu.ubuntu: a%!(PACKER_COMMA) b\\n    qemu.ubuntu: SW_BENCH_CHECK x pass c%!(PACKER_COMMA)d"
        events = pq.ui_events(pq.machine_readable_lines(line))
        self.assertEqual([e.text for e in events], ["    qemu.ubuntu: a, b", "    qemu.ubuntu: SW_BENCH_CHECK x pass c,d"])
        self.assertEqual(checks(pq.parse_log(line))["guest.x"], (True, "c,d"))

    def test_marker_text_inside_other_output_is_ignored(self) -> None:
        line = "1764930000,,ui,message,    qemu.ubuntu: + echo 'SW_BENCH_PHASE cloudinit start'"
        self.assertEqual(pq.parse_log(line).phases, [])

    def test_parsed_records_are_accepted_by_the_core(self) -> None:
        for name in sorted(p.name for p in FIXTURES.glob("*.txt")):
            with self.subTest(fixture=name):
                metrics, check_records = parsed_to_records(pq.parse_log(fixture(name)))
                self.assertFalse([c for c in check_records if c["name"].startswith("adapter_error")])
                self.assertTrue(all(m["source"] == "log" for m in metrics))


class TranslateTest(unittest.TestCase):
    def setUp(self) -> None:
        self.adapter = pq.PackerQemuUbuntu()

    def test_every_switch_kind(self) -> None:
        inv = self.adapter.translate(
            {
                "arch": "arm64",  # target -> wrapper arg
                "ubuntu_type": "desktop",  # target -> wrapper arg
                "accelerator": "tcg",  # expectation -> forced software emulation
                "cpus": 8,  # resource -> wrapper arg
                "memory": 8192,  # resource -> wrapper arg
                "perf_batch_apt": True,  # perf bool -> PKR_VAR
                "perf_minimal_source": False,  # perf bool -> PKR_VAR
                "perf_tcg_tb_size": 2048,  # perf int -> PKR_VAR
                "perf_disk_cache": "unsafe",  # perf string -> PKR_VAR
            }
        )
        self.assertEqual(
            list(inv.args),
            ["--arch", "arm64", "--ubuntu-type", "desktop", "--install-source", "installer", "--cpus", "8", "--memory", "8192"],
        )
        for name, value in {
            "DEV_ALCHEMY_QEMU_FORCE_SOFTWARE_EMULATION": "1",
            "PKR_VAR_perf_batch_apt": "true",
            "PKR_VAR_perf_minimal_source": "false",
            "PKR_VAR_perf_tcg_tb_size": "2048",
            "PKR_VAR_perf_disk_cache": "unsafe",
            "PKR_VAR_perf_disk_aio": "",
            "PKR_VAR_perf_arm64_machine_options": "",
        }.items():
            self.assertEqual(inv.env[name], value)
        self.assertNotIn("PKR_VAR_perf_amd64_net_device", inv.env)
        self.assertNotIn("PKR_VAR_perf_amd64_tcg_cpu_model", inv.env)
        self.assertNotIn("PKR_VAR_perf_export_method", inv.env)

    def test_defaults(self) -> None:
        inv = self.adapter.translate({"arch": "amd64"})
        self.assertEqual(list(inv.args), ["--arch", "amd64", "--ubuntu-type", "server", "--install-source", "installer"])
        self.assertEqual(inv.env["PKR_VAR_perf_tcg_thread"], "multi")
        self.assertIn("PKR_VAR_perf_amd64_tcg_cpu_model", inv.env)
        self.assertNotIn("DEV_ALCHEMY_QEMU_FORCE_SOFTWARE_EMULATION", inv.env)

    def test_inapplicable_switches_are_omitted_even_when_set(self) -> None:
        inv = self.adapter.translate({
            "arch": "amd64", "accelerator": "kvm", "perf_disk_aio": "threads",
            "perf_tcg_thread": "single", "perf_arm64_machine_options": ",highmem=off",
        })
        for name in ("perf_disk_aio", "perf_tcg_thread", "perf_arm64_machine_options"):
            self.assertNotIn(f"PKR_VAR_{name}", inv.env)

    def test_fstrim_is_passed_and_recorded_as_a_boolean(self) -> None:
        matrix = parse_matrix([
            {"name": str(enabled).lower(), "switches": {
                "arch": "amd64", "perf_fstrim": enabled, "perf_disk_discard": "unmap",
            }}
            for enabled in (False, True)
        ])

        def fake_build(adapter: pq.PackerQemuUbuntu, ctx: RunContext) -> int:
            env = adapter.run_env(ctx, {})
            self.assertEqual(env["PKR_VAR_perf_fstrim"], str(ctx.switches["perf_fstrim"]).lower())
            adapter.artifact_path(ctx).write_bytes(b"image")
            ctx.log_path.write_text(fixture("amd64-kvm-server.txt"))
            return 0

        with (
            tempfile.TemporaryDirectory() as tmp,
            mock.patch.object(pq.PackerQemuUbuntu, "_run_build", fake_build),
            mock.patch.object(pq.PackerQemuUbuntu, "tool_versions", return_value={}),
        ):
            summary = core.Runner(pq.PackerQemuUbuntu, Path(tmp)).run(matrix, reps=1, seed=1)
            self.assertEqual((summary.total, summary.invalid), (2, 0))
            records = {row["variant"]["name"]: row for row in load_results(summary.results_path)}
            self.assertIs(records["true"]["variant"]["switches"]["perf_fstrim"], True)
            self.assertIs(records["false"]["variant"]["switches"]["perf_fstrim"], False)

    def test_invalid_switches(self) -> None:
        for switches in (
            {},
            {"arch": "riscv64"},
            {"arch": "amd64", "ubuntu_type": "core"},
            {"arch": "amd64", "accelerator": "hvf"},
            {"arch": "amd64", "cpus": 0},
            {"arch": "amd64", "memory": "4096"},
            {"arch": "amd64", "perf_batch_apt": "yes"},
            {"arch": "amd64", "perf_fstrim": "true"},
            {"arch": "amd64", "perf_tcg_cpus": -1},
            {"arch": "amd64", "perf_tcg_cpus": True},
            {"arch": "amd64", "perf_disk_cache": 1},
            {"arch": "amd64", "perf_validate": False},
            {"arch": "amd64", "perf_apt_proxy": pq.APT_PROXY_URL},
            {"arch": "amd64", "apt_proxy": "hot"},
            {"arch": "amd64", "apt_proxy": False},
            {"arch": "amd64", "perf_unknown": True},
            {"arch": "amd64", "disk": "virtio"},
        ):
            with self.subTest(switches=switches), self.assertRaises(ValueError):
                self.adapter.translate(switches)

    def test_run_environment_and_command(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            run_dir = Path(tmp)
            ctx = context(run_dir, {"arch": "amd64", "ubuntu_type": "server", "perf_disk_cache": "none"}, self.adapter)
            base = {"PATH": "/usr/bin", "PKR_VAR_perf_disk_cache": "unsafe", "PKR_VAR_perf_batch_apt": "true", "DEV_ALCHEMY_QEMU_FORCE_SOFTWARE_EMULATION": "1"}
            env = self.adapter.run_env(ctx, base)
            self.assertEqual(env["PATH"], "/usr/bin")
            self.assertEqual(env["PKR_VAR_perf_disk_cache"], "none")
            self.assertEqual(env["PKR_VAR_perf_batch_apt"], "false")
            self.assertNotIn("DEV_ALCHEMY_QEMU_FORCE_SOFTWARE_EMULATION", env)
            self.assertEqual(env["PKR_VAR_perf_validate"], "true")
            self.assertEqual(env["DEV_ALCHEMY_PACKER_MACHINE_READABLE"], "1")
            self.assertEqual(
                self.adapter.command(ctx),
                [
                    "bash",
                    "build/packer/linux/ubuntu/linux-ubuntu-qemu.sh",
                    "--arch",
                    "amd64",
                    "--ubuntu-type",
                    "server",
                    "--install-source",
                    "installer",
                    "--headless",
                    "--build-output-dir",
                    str(run_dir / "packer-output"),
                    "--artifact-output-path",
                    str(run_dir / "qemu-ubuntu-server-packer-amd64.qcow2"),
                ],
            )
            described = self.adapter.describe(ctx)
            self.assertIn("PKR_VAR_perf_validate=true", described)
            self.assertIn("PKR_VAR_perf_disk_cache=none", described)
            self.assertIn("--build-output-dir " + str(run_dir / "packer-output"), described)

    def test_replaying_the_preview_gives_the_child_the_same_environment(self) -> None:
        """The dry-run text, run in a shell with stale overrides, sets what run() sets."""
        dump = [sys.executable, "-c", "import json, os, sys; json.dump({k: v for k, v in os.environ.items() if k.startswith(('PKR_VAR_', 'DEV_ALCHEMY_'))}, open(sys.argv[1], 'w'))"]
        stale = {
            "DEV_ALCHEMY_QEMU_FORCE_SOFTWARE_EMULATION": "1",
            "PKR_VAR_perf_batch_apt": "true",
            "PKR_VAR_perf_disk_cache": "stale-value",
            "PKR_VAR_perf_not_in_the_template": "x",
            "PKR_VAR_perf_validate": "false",
        }
        for switches in ({"arch": "amd64", "accelerator": "kvm"}, {"arch": "arm64", "accelerator": "tcg", "perf_disk_cache": "none"}):
            with self.subTest(switches=switches), tempfile.TemporaryDirectory() as tmp:
                run_dir = Path(tmp)
                ctx = context(run_dir, switches, self.adapter)
                ctx.log_path.touch()
                env = {**os.environ, **stale}
                with mock.patch.dict(os.environ, stale):
                    with mock.patch.object(self.adapter, "command", return_value=[*dump, str(run_dir / "real.json")]):
                        self.adapter.run(ctx)
                    with mock.patch.object(self.adapter, "command", return_value=[*dump, str(run_dir / "replay.json")]):
                        shown = self.adapter.describe(ctx)
                subprocess.run(["bash", "-c", shown], env=env, check=True)
                real = json.loads((run_dir / "real.json").read_text())
                replay = json.loads((run_dir / "replay.json").read_text())
                self.assertEqual(replay, real)
                self.assertEqual(real["PKR_VAR_perf_validate"], "true")
                self.assertEqual(real["PKR_VAR_perf_batch_apt"], "false")
                self.assertNotIn("PKR_VAR_perf_not_in_the_template", real)
                if switches["accelerator"] == "kvm":
                    self.assertNotIn("DEV_ALCHEMY_QEMU_FORCE_SOFTWARE_EMULATION", real)
                    self.assertEqual(real["PKR_VAR_perf_disk_cache"], "")
                else:
                    self.assertEqual(real["DEV_ALCHEMY_QEMU_FORCE_SOFTWARE_EMULATION"], "1")
                    self.assertEqual(real["PKR_VAR_perf_disk_cache"], "none")
                # Only names of inherited variables appear, never their values or unrelated ones.
                self.assertNotIn("stale-value", shown)
                self.assertNotIn("PATH=", shown)


class RunTest(unittest.TestCase):
    """run() with a stand-in wrapper: no Packer, no VM."""

    def test_run_writes_header_and_output_and_detects_the_accelerator(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            run_dir = Path(tmp)
            adapter = pq.PackerQemuUbuntu()
            ctx = context(run_dir, {"arch": "arm64", "accelerator": "tcg"}, adapter)
            ctx.log_path.touch()
            fake = [sys.executable, "-c", "import sys; print(open(sys.argv[1]).read(), end='')", str(FIXTURES / "arm64-tcg-server.txt")]
            with mock.patch.object(adapter, "command", return_value=fake):
                code = adapter.run(ctx)
            self.assertEqual(code, 0)
            log = ctx.log_path.read_text()
            self.assertTrue(log.startswith("SW_BENCH_ADAPTER expect accelerator=tcg\nSW_BENCH_ADAPTER expect ubuntu_type=server\nSW_BENCH_ADAPTER command "))
            self.assertEqual(adapter.accelerator(ctx.switches), "tcg")
            self.assertEqual(adapter.parse(log).phases[-1].name, "total")
            # translate() for the next run forgets the detected accelerator.
            adapter.translate({"arch": "amd64", "accelerator": "kvm"})
            self.assertEqual(adapter.accelerator({"arch": "amd64", "accelerator": "kvm"}), "unknown")

    def test_pre_launch_failure_reports_an_unknown_accelerator(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            run_dir = Path(tmp)
            adapter = pq.PackerQemuUbuntu()
            ctx = context(run_dir, {"arch": "amd64", "accelerator": "kvm"}, adapter)
            ctx.log_path.touch()
            fake = ["bash", "-c", "echo 'packer: command not found' >&2; exit 127"]
            with mock.patch.object(adapter, "command", return_value=fake):
                self.assertEqual(adapter.run(ctx), 127)
            self.assertEqual(adapter.accelerator(ctx.switches), "unknown")
            # The request stays in the expected-accelerator check, which fails.
            parsed = adapter.parse(ctx.log_path.read_text())
            self.assertEqual(checks(parsed)["accelerator"], (False, "expected kvm, wrapper chose unknown"))

    def test_decision_differing_from_the_request_is_reported(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            run_dir = Path(tmp)
            adapter = pq.PackerQemuUbuntu()
            ctx = context(run_dir, {"arch": "amd64", "accelerator": "kvm"}, adapter)
            ctx.log_path.touch()
            fake = ["bash", "-c", "echo 'KVM acceleration is unavailable or incomplete on this host; falling back to software emulation.'"]
            with mock.patch.object(adapter, "command", return_value=fake):
                adapter.run(ctx)
            self.assertEqual(adapter.accelerator(ctx.switches), "tcg")
            self.assertEqual(checks(adapter.parse(ctx.log_path.read_text()))["accelerator"], (False, "expected kvm, wrapper chose tcg"))

    def test_interrupt_stops_the_process_group_and_keeps_the_log(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            run_dir = Path(tmp)
            adapter = pq.PackerQemuUbuntu()
            ctx = context(run_dir, {"arch": "amd64"}, adapter)
            ctx.log_path.touch()
            marker = run_dir / "still-running"
            # The wrapper and a grandchild (like packer under bash) in one group.
            fake = ["bash", "-c", f"echo started; (sleep 2; touch {marker}) & wait"]
            timer = threading.Timer(0.5, lambda: os.kill(os.getpid(), signal.SIGINT))
            with mock.patch.object(adapter, "command", return_value=fake), mock.patch.object(pq, "STOP_GRACE_S", 0.2):
                timer.start()
                try:
                    with self.assertRaises(KeyboardInterrupt):
                        adapter.run(ctx)
                finally:
                    timer.cancel()
            time.sleep(2.5)
            self.assertFalse(marker.exists(), "the wrapper's process group outlived the interrupt")
            log = ctx.log_path.read_text()
            self.assertIn("started", log)
            self.assertIn("interrupted (KeyboardInterrupt), process group stopped", log)

    def test_stop_kills_a_term_ignoring_child_after_reaping_the_wrapper(self) -> None:
        wrapper = (
            "import os, signal\n"
            "if os.fork() == 0:\n"
            "    signal.signal(signal.SIGTERM, signal.SIG_IGN)\n"
            "    os.write(1, b'ready\\n')\n"
            "    os.read(0, 1)\n"
            "    os.write(1, b'child continued\\n')\n"
            "else:\n"
            "    signal.pause()\n"
        )
        with subprocess.Popen(
            [sys.executable, "-c", wrapper], stdin=subprocess.PIPE, stdout=subprocess.PIPE, start_new_session=True
        ) as proc:
            try:
                self.assertTrue(select.select([proc.stdout], [], [], 5)[0], "child did not signal readiness")
                self.assertEqual(proc.stdout.readline(), b"ready\n")
                with mock.patch.object(pq, "STOP_GRACE_S", 0.2), mock.patch.object(os, "killpg", wraps=os.killpg) as killpg:
                    self.assertEqual(pq._stop(proc), 124)
                self.assertEqual(proc.returncode, -signal.SIGTERM)
                with self.assertRaises(ChildProcessError):
                    os.waitpid(proc.pid, os.WNOHANG)
                killpg.assert_any_call(proc.pid, signal.SIGKILL)
                # The wrapper and child share the pipe. EOF while the input
                # is still open proves the blocked child lost its writer.
                self.assertTrue(select.select([proc.stdout], [], [], 5)[0], "child still holds the pipe open")
                self.assertEqual(proc.stdout.read(1), b"")
            finally:
                with contextlib.suppress(ProcessLookupError):
                    os.killpg(proc.pid, signal.SIGKILL)

    def test_timeout_stops_the_process_group(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            run_dir = Path(tmp)
            adapter = pq.PackerQemuUbuntu()
            ctx = context(run_dir, {"arch": "amd64"}, adapter)
            ctx.log_path.touch()
            fake = [sys.executable, "-c", "import time; time.sleep(60)"]
            with mock.patch.object(adapter, "command", return_value=fake), mock.patch.dict(os.environ, {pq.TIMEOUT_ENV: "1"}):
                code = adapter.run(ctx)
            self.assertEqual(code, 124)
            self.assertIn("timeout after 1 s", ctx.log_path.read_text())


def proxy_request(cache: Path, stamp: int) -> None:
    """Append one apt-cacher-ng transfer log line, as the daemon writes it."""
    with (cache / pq.APT_CACHE_TRANSFER_LOG).open("a", encoding="utf-8") as fh:
        fh.write(f"{stamp}|O|1024|127.0.0.1|ubuntu/pool/main/h/hello/hello_2.10-3_amd64.deb\n")


class AptProxyUsedTest(unittest.TestCase):
    def run_variant(self, mode: str, warmup_requests: int, measured_requests: int) -> list:
        @contextlib.contextmanager
        def fake_cache(run_dir: Path):
            (run_dir / "apt-cacher-ng" / "cache").mkdir(parents=True)
            yield lambda: None

        def fake_build(adapter: pq.PackerQemuUbuntu, ctx: RunContext) -> int:
            warmup = ctx.run_dir.name == "warm-up"
            cache = (ctx.run_dir.parent if warmup else ctx.run_dir) / "apt-cacher-ng"
            for _ in range(warmup_requests if warmup else measured_requests):
                # The warm-up ends long before the measured build starts.
                proxy_request(cache, int(time.time()) - 600 if warmup else int(time.time()))
            adapter.artifact_path(ctx).write_bytes(b"image")
            return 0

        with tempfile.TemporaryDirectory() as tmp, mock.patch.object(pq.PackerQemuUbuntu, "_run_build", fake_build):
            adapter = pq.PackerQemuUbuntu(apt_cache=fake_cache)
            ctx = context(Path(tmp), {"arch": "amd64", "apt_proxy": mode}, adapter)
            with adapter.prepare_run(ctx):
                adapter.run(ctx)
            return adapter.post_run_checks(ctx)

    def used(self, checks: list):
        return next((c for c in checks if c.name == "apt_proxy.used"), None)

    def test_requests_during_the_measured_build_pass(self) -> None:
        for mode in ("cold", "warm"):
            with self.subTest(mode=mode):
                check = self.used(self.run_variant(mode, warmup_requests=3, measured_requests=2))
                self.assertTrue(check.passed, check.detail)
                self.assertEqual(check.detail, "2 apt-cacher-ng requests during the measured build")

    def test_no_requests_fail(self) -> None:
        for mode in ("cold", "warm"):
            with self.subTest(mode=mode):
                check = self.used(self.run_variant(mode, warmup_requests=0, measured_requests=0))
                self.assertFalse(check.passed)
                self.assertEqual(check.detail, "apt-cacher-ng transfer log missing")

    def test_warm_requests_only_during_the_warmup_fail(self) -> None:
        check = self.used(self.run_variant("warm", warmup_requests=5, measured_requests=0))
        self.assertFalse(check.passed)
        self.assertEqual(check.detail, "no apt-cacher-ng requests during the measured build")

    def test_off_has_no_proxy_check(self) -> None:
        self.assertIsNone(self.used(self.run_variant("off", warmup_requests=0, measured_requests=0)))

    def test_unparsable_lines_and_missing_marker(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            cache = Path(tmp)
            (cache / pq.APT_CACHE_TRANSFER_LOG).write_text("not a transfer line\n|O|1|x|y\n")
            self.assertEqual(pq._apt_proxy_used(cache).detail, "no start marker for the measured build")
            (cache / pq.APT_CACHE_MEASURED_START).write_text("0\n")
            self.assertFalse(pq._apt_proxy_used(cache).passed)
            proxy_request(cache, 1)
            self.assertTrue(pq._apt_proxy_used(cache).passed)


class AptProxyTest(unittest.TestCase):
    def test_matrix_prepares_each_cache_and_times_only_the_measured_build(self) -> None:
        matrix = parse_matrix([
            {"name": mode, "switches": {"arch": "amd64", "apt_proxy": mode}}
            for mode in ("off", "cold", "warm")
        ])
        calls = {variant.name: [] for variant in matrix.variants}
        apt_sizes = {}
        now = 0

        @contextlib.contextmanager
        def fake_cache(run_dir: Path):
            nonlocal now
            mode = "warm" if "-warm-" in run_dir.name else "cold"
            calls[mode].append("start")
            cache = run_dir / "apt-cacher-ng"
            data = cache / "cache"
            data.mkdir(parents=True)
            self.assertEqual(list(data.iterdir()), [])
            now += 10
            try:
                yield lambda: None
            finally:
                (data / "daemon-state").write_bytes(b"flush")
                apt_sizes[run_dir.name] = allocated_tree_bytes(data)
                now += 10
                calls[mode].append("stop")

        def fake_build(adapter: pq.PackerQemuUbuntu, ctx: RunContext) -> int:
            nonlocal now
            mode = ctx.switches["apt_proxy"]
            env = adapter.run_env(ctx, {pq.APT_PROXY_ENV: "stale"})
            self.assertEqual(env[pq.APT_PROXY_ENV], "" if mode == "off" else pq.APT_PROXY_URL)
            warmup = ctx.run_dir.name == "warm-up"
            if warmup:
                calls[mode].append("warm-up")
                (ctx.run_dir.parent / "apt-cacher-ng" / "cache" / "package.deb").write_bytes(b"prefetched")
                now += 100
            else:
                calls[mode].append("measure")
                if mode != "off":
                    cache = ctx.run_dir / "apt-cacher-ng"
                    self.assertEqual((cache / "cache" / "package.deb").exists(), mode == "warm")
                    (cache / "cache" / "downloaded.deb").write_bytes(b"downloaded")
                    proxy_request(cache, int(time.time()))
                self.assertFalse((ctx.run_dir / "warm-up").exists())
                now += 7
            adapter.artifact_path(ctx).write_bytes(b"image")
            ctx.log_path.write_text("warm-up build\n" if warmup else fixture("amd64-kvm-server.txt"))
            return 0

        with tempfile.TemporaryDirectory() as tmp:
            bench_dir = Path(tmp) / "bench"
            with (
                mock.patch.object(pq, "_apt_cache", fake_cache),
                mock.patch.object(pq.PackerQemuUbuntu, "_run_build", fake_build),
                mock.patch.object(pq.PackerQemuUbuntu, "tool_versions", return_value={}),
                mock.patch.object(core, "time") as clock,
            ):
                clock.monotonic.side_effect = lambda: now
                runner = core.Runner(pq.PackerQemuUbuntu, bench_dir, sanitizer=Sanitizer(usernames=["warm", "cold"]))
                summary = runner.run(matrix, reps=2, seed=1)
            self.assertEqual((summary.total, summary.invalid), (6, 0))
            self.assertEqual(calls["off"], ["measure"] * 2)
            self.assertEqual(calls["cold"], ["start", "measure", "stop"] * 2)
            self.assertEqual(calls["warm"], ["start", "warm-up", "measure", "stop"] * 2)
            for row in load_results(summary.results_path):
                mode = row["variant"]["name"]
                self.assertEqual(row["apt_proxy"], mode)
                self.assertEqual(row["variant"]["switches"]["apt_proxy"], mode)
                self.assertEqual(next(m for m in row["metrics"] if m["name"] == "wall_time")["value"], 7)
                cache_sizes = [m["value"] for m in row["metrics"] if m["name"] == "input_cache_apt_bytes"]
                self.assertEqual(cache_sizes, [] if mode == "off" else [apt_sizes[row["run_id"]]])
                run_dir = summary.session_dir / "runs" / row["run_id"]
                self.assertEqual((run_dir / row["raw_log"]).read_text(), fixture("amd64-kvm-server.txt"))
                self.assertEqual((run_dir / pq.WARMUP_LOG).exists(), mode == "warm")
                self.assertFalse((run_dir / "apt-cacher-ng").exists())

    def test_failed_warmup_stops_cache_and_skips_measurement(self) -> None:
        events = []

        @contextlib.contextmanager
        def fake_cache(_run_dir: Path):
            events.append("start")
            try:
                yield lambda: None
            finally:
                events.append("stop")

        matrix = parse_matrix([{"name": "warm", "switches": {"arch": "amd64", "apt_proxy": "warm"}}])
        with (
            tempfile.TemporaryDirectory() as tmp,
            mock.patch.object(pq, "_apt_cache", fake_cache),
            mock.patch.object(pq.PackerQemuUbuntu, "_run_build", return_value=17) as build,
            mock.patch.object(pq.PackerQemuUbuntu, "tool_versions", return_value={}),
        ):
            summary = core.Runner(pq.PackerQemuUbuntu, Path(tmp)).run(matrix, reps=1)
            (row,) = load_results(summary.results_path)
            build.assert_called_once()
            self.assertEqual(build.call_args.args[0].log_path.name, pq.WARMUP_LOG)
            self.assertEqual(events, ["start", "stop"])
            self.assertEqual(row["apt_proxy"], "warm")
            self.assertIn("adapter_error.run", row["validity"]["failed_checks"])
            self.assertNotIn("wall_time", [m["name"] for m in row["metrics"]])

    def test_cache_error_keeps_mode_and_redacts_cache_path(self) -> None:
        def fail_cache(run_dir: Path):
            raise RuntimeError(f"unwritable CacheDir={run_dir / 'apt-cacher-ng' / 'cache'}")

        matrix = parse_matrix([{"name": "cold", "switches": {"arch": "amd64", "apt_proxy": "cold"}}])
        with (
            tempfile.TemporaryDirectory() as tmp,
            mock.patch.object(pq, "_apt_cache", fail_cache),
            mock.patch.object(pq.PackerQemuUbuntu, "tool_versions", return_value={}),
            mock.patch.object(pq.PackerQemuUbuntu, "_run_build") as build,
        ):
            summary = core.Runner(pq.PackerQemuUbuntu, Path(tmp)).run(matrix, reps=1)
            build.assert_not_called()
            (row,) = load_results(summary.results_path)
            self.assertEqual(row["apt_proxy"], "cold")
            failure = next(c for c in row["validity"]["checks"] if c["name"] == "adapter_error.run")
            self.assertIn("CacheDir=<path>", failure["detail"])
            self.assertNotIn(tmp, summary.results_path.read_text())

    def test_dry_run_shows_mode_and_warmup_without_starting_cache(self) -> None:
        matrix = parse_matrix([
            {"name": mode, "switches": {"arch": "amd64", "apt_proxy": mode}}
            for mode in ("off", "cold", "warm")
        ])
        with tempfile.TemporaryDirectory() as tmp, mock.patch.object(pq, "_apt_cache") as start_cache:
            bench_dir = Path(tmp) / "bench"
            preview = core.dry_run(pq.PackerQemuUbuntu, matrix, 1, bench_dir, seed=1)
            start_cache.assert_not_called()
            self.assertFalse(bench_dir.exists())
            for mode in ("off", "cold", "warm"):
                line = next(line for line in preview if f"apt_proxy={mode}" in line)
                self.assertEqual(line.count(f"{pq.APT_PROXY_ENV}={pq.APT_PROXY_URL}"), {"off": 0, "cold": 1, "warm": 2}[mode])
                self.assertEqual("warm-up (unmeasured)" in line, mode == "warm")

    def test_cache_daemon_waits_for_its_pid_and_stops_on_interrupt(self) -> None:
        with (
            tempfile.TemporaryDirectory() as tmp,
            mock.patch.object(pq.subprocess, "Popen") as launch,
            mock.patch.object(pq.socket, "create_connection", side_effect=[ConnectionRefusedError, mock.DEFAULT]) as probe,
            mock.patch.object(pq.time, "sleep"),
            mock.patch.object(pq, "_stop") as stop,
        ):
            run_dir = Path(tmp)
            daemon = launch.return_value
            daemon.pid = 42
            daemon.poll.return_value = None

            def start(args, **kwargs):
                options = dict(arg.split("=", 1) for arg in args[3:])
                self.assertEqual(options["ForeGround"], "1")
                self.assertEqual(options["Port"], str(pq.APT_PROXY_PORT))
                cache = Path(options["CacheDir"])
                self.assertTrue(cache.is_relative_to(run_dir))
                self.assertEqual(list(cache.iterdir()), [])
                Path(options["PidFile"]).write_text(str(daemon.pid))
                self.assertTrue(kwargs["start_new_session"])
                return daemon

            launch.side_effect = start
            with self.assertRaises(KeyboardInterrupt), pq._apt_cache(run_dir):
                raise KeyboardInterrupt
            launch.assert_called_once()
            self.assertEqual(probe.call_args_list, [mock.call(("127.0.0.1", pq.APT_PROXY_PORT), timeout=mock.ANY)] * 2)
            stop.assert_called_once_with(daemon)

    def test_cache_daemon_exit_invalidates_run(self) -> None:
        host = HostInfo(
            label="linux-amd64-unknown", cpu_model="unknown", cpu_cores=None, ram_bytes=None,
            os="linux", os_release="unknown", arch="amd64",
        )
        for mode, failed_phase, expected_builds in (
            ("cold", "startup", []),
            ("warm", "warm-up", ["warm-up"]),
            ("cold", "measured", ["measured"]),
            ("warm", "measured", ["warm-up", "measured"]),
        ):
            with (
                self.subTest(mode=mode, failed_phase=failed_phase),
                tempfile.TemporaryDirectory() as tmp,
                mock.patch.object(pq.subprocess, "Popen") as launch,
                mock.patch.object(pq.socket, "create_connection") as probe,
                mock.patch.object(pq, "_stop") as stop,
                mock.patch.object(pq.PackerQemuUbuntu, "tool_versions", return_value={}),
            ):
                daemon = launch.return_value
                daemon.pid = 42
                daemon.poll.return_value = None
                builds = []

                def start(args, **_kwargs):
                    options = dict(arg.split("=", 1) for arg in args[3:])
                    Path(options["PidFile"]).write_text(str(daemon.pid))
                    return daemon

                def connect(*_args, **_kwargs):
                    if failed_phase == "startup":
                        daemon.poll.return_value = 1
                    return mock.DEFAULT

                def fake_build(adapter: pq.PackerQemuUbuntu, ctx: RunContext) -> int:
                    phase = "warm-up" if ctx.log_path.name == pq.WARMUP_LOG else "measured"
                    builds.append(phase)
                    if phase == failed_phase:
                        daemon.poll.return_value = 1
                    adapter.artifact_path(ctx).write_bytes(b"image")
                    ctx.log_path.write_text(fixture("amd64-kvm-server.txt"))
                    return 0

                launch.side_effect = start
                probe.side_effect = connect
                matrix = parse_matrix([{"name": mode, "switches": {"arch": "amd64", "apt_proxy": mode}}])
                runner = core.Runner(
                    pq.PackerQemuUbuntu, Path(tmp), sanitizer=Sanitizer(),
                    host=host, environment="host", commit="unknown",
                )
                with mock.patch.object(pq.PackerQemuUbuntu, "_run_build", fake_build):
                    summary = runner.run(matrix, reps=1)

                self.assertEqual(builds, expected_builds)
                launch.assert_called_once()
                probe.assert_called_once()
                stop.assert_called_once_with(daemon)
                self.assertEqual(summary.invalid, 1)
                (row,) = load_results(summary.results_path)
                self.assertEqual(row["apt_proxy"], mode)
                failure = next(c for c in row["validity"]["checks"] if c["name"] == "adapter_error.run")
                detail = "at startup" if failed_phase == "startup" else "during the run"
                self.assertIn(f"apt-cacher-ng exited {detail} with status 1", failure["detail"])


class ArtifactTest(unittest.TestCase):
    def test_allocated_size_not_apparent_size(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            run_dir = Path(tmp)
            adapter = pq.PackerQemuUbuntu()
            ctx = context(run_dir, {"arch": "amd64"}, adapter)
            self.assertIsNone(adapter.artifact_size(ctx))
            self.assertIsNone(adapter.artifact_apparent_size(ctx))
            self.assertEqual([c.passed for c in adapter.post_run_checks(ctx)], [False])
            image = adapter.artifact_path(ctx)
            with image.open("wb") as fh:  # sparse: 64 MiB apparent, a few KiB written
                fh.write(b"x" * 4096)
                fh.truncate(64 * 2**20)
            size = adapter.artifact_size(ctx)
            self.assertEqual(size, image.stat().st_blocks * 512)
            self.assertLess(size, image.stat().st_size)
            self.assertEqual(adapter.artifact_apparent_size(ctx), 64 * 2**20)
            self.assertEqual([c.passed for c in adapter.post_run_checks(ctx)], [True])


class DiskMetricsSanitizationTest(unittest.TestCase):
    def test_artifact_and_cache_metrics_keep_only_numbers_and_fixed_names(self) -> None:
        matrix = parse_matrix([
            {"name": source, "switches": {"arch": "amd64", "install_source": source, "apt_proxy": "cold"}}
            for source in ("installer", "cloudimg")
        ])
        fixture_names = {"installer": "amd64-kvm-server.txt", "cloudimg": "amd64-kvm-server-cloudimg.txt"}
        expected = {}

        @contextlib.contextmanager
        def fake_cache(run_dir: Path):
            cache = run_dir / "apt-cacher-ng" / "cache"
            cache.mkdir(parents=True)
            yield lambda: None
            (cache / f"{PLANTED_HOST}-package.deb").write_bytes(b"package")
            expected[run_dir.name]["input_cache_apt_bytes"] = allocated_tree_bytes(cache)

        def fake_build(adapter: pq.PackerQemuUbuntu, ctx: RunContext) -> int:
            source = ctx.switches["install_source"]
            media = media_dir / ("installer.iso" if source == "installer" else "cloud.img")
            media.write_bytes(b"media")
            trace = fixture(fixture_names[source])
            ctx.log_path.write_text(re.sub(r"iso_url=\S+", lambda _: shlex.quote(f"iso_url={media}"), trace))
            proxy_request(ctx.run_dir / "apt-cacher-ng", int(time.time()))
            image = adapter.artifact_path(ctx)
            with image.open("wb") as fh:
                fh.write(b"image")
                fh.truncate(8 * 2**20)
            expected[ctx.run_id] = {
                "artifact_size": allocated_bytes(image.stat()),
                "artifact_apparent_size": image.stat().st_size,
                "run_dir_peak_bytes": allocated_tree_bytes(ctx.run_dir),
                f"input_cache_{'iso' if source == 'installer' else 'cloudimg'}_bytes": allocated_bytes(media.stat()),
            }
            return 0

        with tempfile.TemporaryDirectory() as tmp:
            media_dir = Path(tmp) / f"{PLANTED_USER}'s cache"
            media_dir.mkdir()
            bench_dir = Path(tmp) / f"{PLANTED_USER}-bench"
            sanitizer = Sanitizer(hostnames=[PLANTED_HOST], usernames=[PLANTED_USER])
            with (
                mock.patch.object(pq, "_apt_cache", fake_cache),
                mock.patch.object(pq.PackerQemuUbuntu, "_run_build", fake_build),
                mock.patch.object(pq.PackerQemuUbuntu, "tool_versions", return_value={}),
            ):
                summary = core.Runner(pq.PackerQemuUbuntu, bench_dir, sanitizer=sanitizer).run(matrix, reps=1, seed=1)
            self.assertEqual(summary.invalid, 0)
            for reparse in (False, True):
                if reparse:
                    result = reparse_session(summary.session_dir, sanitizer=sanitizer)
                    self.assertEqual(result.rebuilt, 2)
                for row in load_results(summary.results_path):
                    with self.subTest(source=row["install_source"], reparse=reparse):
                        disk_metrics = {m["name"]: m for m in row["metrics"] if m["unit"] == "bytes"}
                        self.assertEqual({name: m["value"] for name, m in disk_metrics.items()}, expected[row["run_id"]])
                        self.assertTrue(all(type(m["value"]) is int for m in disk_metrics.values()))
                        text = json.dumps(row)
                        for private in (PLANTED_USER, PLANTED_HOST, str(media_dir), "installer.iso", "cloud.img", "package.deb"):
                            self.assertNotIn(private, text)

    def test_missing_media_and_proxy_cache_are_omitted(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            adapter = pq.PackerQemuUbuntu()
            ctx = context(Path(tmp), {"arch": "amd64", "apt_proxy": "warm"})
            self.assertEqual(adapter.input_cache_sizes(ctx), {})
            missing = shlex.quote(f"iso_url={Path(tmp) / 'missing.iso'}")
            ctx.log_path.write_text(f"+ packer build -var {missing}\n")
            self.assertEqual(adapter.input_cache_sizes(ctx), {})


class DescriptionTest(unittest.TestCase):
    def test_subject_and_registration(self) -> None:
        self.assertIs(resolve_adapter("packer_qemu_ubuntu"), pq.PackerQemuUbuntu)
        subject = pq.PackerQemuUbuntu().subject({"arch": "arm64", "ubuntu_type": "desktop"})
        self.assertEqual((subject.os, subject.arch, subject.edition, subject.builder), ("ubuntu", "arm64", "desktop", "packer-qemu"))
        self.assertRegex(subject.os_version or "", r"^\d+\.\d+(\.\d+)?$")

    def test_tool_versions_from_version_commands(self) -> None:
        outputs = {
            ("qemu-system-x86_64", "--version"): "QEMU emulator version 8.2.2 (Debian 1:8.2.2+ds-0ubuntu1)\nCopyright (c) 2003-2023\n",
            ("qemu-system-aarch64", "--version"): None,
            ("qemu-img", "--version"): "qemu-img version 8.2.2 (Debian 1:8.2.2+ds-0ubuntu1)\n",
            ("packer", "version"): "Packer v1.16.3\n",
            ("packer", "plugins", "required", "t.pkr.hcl"): "github.com/hashicorp/qemu >= 1.1.0\n/plugins/github.com/hashicorp/qemu/packer-plugin-qemu_v1.1.8_x5.0_linux_amd64\n",
        }
        versions = pq.collect_tool_versions(lambda argv: outputs.get(tuple(argv)), template="t.pkr.hcl")
        self.assertEqual(
            versions,
            {
                "qemu-system-x86_64": "8.2.2 (Debian 1:8.2.2+ds-0ubuntu1)",
                "qemu-img": "8.2.2 (Debian 1:8.2.2+ds-0ubuntu1)",
                "packer": "v1.16.3",
                "packer-plugin-qemu": "v1.1.8",
            },
        )
        self.assertEqual(pq.collect_tool_versions(lambda argv: None), {})

    def test_plugin_version_is_the_one_selected_for_the_template(self) -> None:
        calls = []
        required = (
            "github.com/hashicorp/qemu >= 1.1.0\n"
            "/plugins/github.com/hashicorp/qemu/packer-plugin-qemu_v1.1.10_x5.0_linux_amd64\n"
            "/plugins/github.com/hashicorp/qemu/packer-plugin-qemu_v1.1.8_x5.0_linux_amd64\n"
            "/plugins/github.com/hashicorp/qemu/packer-plugin-qemu_v1.1.9_x5.0_linux_amd64\n"
        )

        def run(argv):
            calls.append(tuple(argv))
            return required if argv[:3] == ["packer", "plugins", "required"] else None

        versions = pq.collect_tool_versions(run)
        self.assertEqual(versions, {"packer-plugin-qemu": "v1.1.10"})
        self.assertIn(("packer", "plugins", "required", str(REPO_ROOT / pq.TEMPLATE)), calls)
        self.assertNotIn(("packer", "plugins", "installed"), calls)
        # No installed binary satisfies the template yet: nothing is reported.
        self.assertEqual(pq.collect_tool_versions(lambda argv: "github.com/hashicorp/qemu >= 1.1.0\n" if "required" in argv else None), {})


class BaselineMatrixTest(unittest.TestCase):
    def test_baseline_matrix_translates(self) -> None:
        matrix = load_matrix(BASELINE_MATRIX)
        self.assertEqual(matrix.adapter, "packer_qemu_ubuntu")
        adapter = pq.PackerQemuUbuntu()
        seen = set()
        for variant in matrix.variants:
            sw = variant.switches
            self.assertFalse([k for k in sw if k.startswith("perf_")], "baseline keeps every perf switch off")
            adapter.translate(sw)
            seen.add((sw["arch"], sw["accelerator"], sw["ubuntu_type"]))
        self.assertEqual(seen, {("amd64", "kvm", "server"), ("arm64", "tcg", "server"), ("amd64", "kvm", "desktop")})

    def test_amd64_rejects_a_literal_dollar_in_the_bench_dir_before_launch(self) -> None:
        from scripts.bench import bench

        with tempfile.TemporaryDirectory() as tmp:
            bench_dir = Path(tmp) / "bench-$cache"
            args = ["--bench-dir", str(bench_dir), "run", "--matrix", str(BASELINE_MATRIX), "--reps", "1", "--dry-run"]
            with contextlib.redirect_stderr(io.StringIO()) as stderr:
                self.assertEqual(bench.main(args), 2)
            self.assertIn("amd64 Packer export requires a benchmark path without $", stderr.getvalue())
            self.assertFalse(bench_dir.exists())

            bench_dir.mkdir()
            adapter = pq.PackerQemuUbuntu()
            ctx = context(bench_dir, {"arch": "amd64"}, adapter)
            with mock.patch.object(subprocess, "Popen") as launch:
                with self.assertRaisesRegex(ValueError, r"amd64 Packer export requires a benchmark path without \$"):
                    adapter.run(ctx)
            launch.assert_not_called()

    def test_dry_run_of_the_baseline_matrix(self) -> None:
        import contextlib
        import io

        from scripts.bench import bench

        with tempfile.TemporaryDirectory() as tmp:
            out = io.StringIO()
            bench_dir = Path(tmp) / "bench"
            with contextlib.redirect_stdout(out):
                code = bench.main(["--bench-dir", str(bench_dir), "run", "--matrix", str(BASELINE_MATRIX), "--reps", "1", "--seed", "1", "--dry-run"])
            self.assertEqual(code, 0, out.getvalue())
            self.assertFalse(bench_dir.exists())
            lines = [l for l in out.getvalue().splitlines() if l.startswith("[")]
            self.assertEqual(len(lines), 3)
            arm = next(l for l in lines if "arm64" in l)
            self.assertIn("DEV_ALCHEMY_QEMU_FORCE_SOFTWARE_EMULATION=1", arm)
            for line in lines:
                self.assertIn("DEV_ALCHEMY_PACKER_MACHINE_READABLE=1 ", line)
                self.assertIn("PKR_VAR_perf_validate=true ", line)
                self.assertIn("--build-output-dir " + str(bench_dir / "dry-run" / "runs"), line)

    def test_relative_bench_root_from_another_directory(self) -> None:
        """The wrapper writes where the core checks, measures and cleans up."""
        from scripts.bench import bench
        from scripts.bench.core import load_results

        with tempfile.TemporaryDirectory() as tmp:
            caller = Path(tmp).resolve()
            seen = caller / "seen.txt"
            wrapper = caller / "stand-in-wrapper.sh"
            wrapper.write_text(
                "#!/usr/bin/env bash\n"
                'while [ $# -gt 0 ]; do case "$1" in --artifact-output-path) out="$2"; shift;; --build-output-dir) dir="$2"; shift;; esac; shift; done\n'
                f'printf "%s\\n%s\\n%s\\n" "$PWD" "$dir" "$out" > {seen}\n'
                'mkdir -p "$dir"; head -c 8192 /dev/zero > "$out"\n',
                encoding="utf-8",
            )
            matrix = caller / "matrix.json"
            matrix.write_text(json.dumps({"adapter": "packer_qemu_ubuntu", "variants": [{"name": "v", "switches": {"arch": "amd64"}}]}))
            previous = os.getcwd()
            os.chdir(caller)
            try:
                with mock.patch.object(pq, "WRAPPER", str(wrapper)), mock.patch.object(pq.PackerQemuUbuntu, "tool_versions", return_value={}), contextlib.redirect_stdout(io.StringIO()):
                    preview = io.StringIO()
                    with contextlib.redirect_stdout(preview):
                        bench.main(["--bench-dir", "bench", "run", "--matrix", "matrix.json", "--reps", "1", "--seed", "1", "--dry-run"])
                    bench.main(["--bench-dir", "bench", "run", "--matrix", "matrix.json", "--reps", "1", "--seed", "1"])
            finally:
                os.chdir(previous)
            cwd, out_dir, image = seen.read_text().splitlines()
            self.assertEqual(Path(cwd), REPO_ROOT)
            self.assertTrue(Path(image).is_relative_to(caller / "bench"), image)
            self.assertTrue(Path(out_dir).is_relative_to(caller / "bench"), out_dir)
            self.assertIn("--artifact-output-path " + str(caller / "bench" / "dry-run" / "runs"), preview.getvalue())
            self.assertFalse((REPO_ROOT / "bench").exists())
            (session,) = [p for p in (caller / "bench").iterdir() if p.is_dir()]
            (record,) = load_results(session / "results.jsonl")
            self.assertEqual(record["apt_proxy"], "off")
            run_checks = {c["name"]: c["passed"] for c in record["validity"]["checks"]}
            self.assertTrue(run_checks["artifact.exists"])
            self.assertIn("artifact_size", [m["name"] for m in record["metrics"]])
            self.assertFalse(Path(image).exists(), "the core's cleanup removed the image the wrapper wrote")

    def test_documented_commands_are_valid_shell(self) -> None:
        readme = (BASELINE_MATRIX.parent / "README.md").read_text(encoding="utf-8")
        blocks = re.findall(r"^```bash\n(.*?)^```", readme, re.MULTILINE | re.DOTALL)
        self.assertTrue(any("bench plot" in b for b in blocks))
        for block in blocks:
            with self.subTest(block=block):
                result = subprocess.run(["bash", "-n"], input=block, capture_output=True, text=True, check=False)
                self.assertEqual(result.returncode, 0, result.stderr)

    def test_matrix_is_plain_json(self) -> None:
        data = json.loads(BASELINE_MATRIX.read_text())
        parse_matrix(data)


if __name__ == "__main__":
    unittest.main()
