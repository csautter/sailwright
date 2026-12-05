"""Tests of the packer_qemu_ubuntu adapter with fixture logs.

The fixtures in ``fixtures/packer_qemu_ubuntu`` are built from the documented
``packer build -machine-readable`` format (QEMU plugin v1.1.8 messages), the
wrapper's ``set -x`` trace and the template's SW_BENCH_* marker lines. They
are not recorded builds: the first measurement run checks the parser against
a real log.
"""

from __future__ import annotations

import json
import os
import re
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

from scripts.bench.adapter import RunContext, resolve_adapter
from scripts.bench.adapters import packer_qemu_ubuntu as pq
from scripts.bench.core import load_matrix, parse_matrix, parsed_to_records

FIXTURES = Path(__file__).resolve().parent / "fixtures" / "packer_qemu_ubuntu"
REPO_ROOT = Path(__file__).resolve().parents[3]
BASELINE_MATRIX = REPO_ROOT / "docs" / "benchmarks" / "qemu-linux-build" / "matrix-baseline.json"


def fixture(name: str) -> str:
    return (FIXTURES / name).read_text(encoding="utf-8")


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
                "total": 681.0,
            },
        )
        self.assertEqual([p.name for p in parsed.phases], list(pq.PHASE_ORDER))
        self.assertEqual(failed(parsed), [])
        self.assertEqual(checks(parsed)["guest.kernel"][1], "running 6.8.0-90-generic (generic); next boot vmlinuz-6.8.0-90-generic")
        self.assertEqual(checks(parsed)["accelerator"], (True, "expected kvm, wrapper chose kvm"))
        self.assertEqual(pq.detect_accelerator(text), "kvm")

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
        self.assertEqual(phases(parsed)["total"], 681.0)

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
            ["--arch", "arm64", "--ubuntu-type", "desktop", "--cpus", "8", "--memory", "8192"],
        )
        self.assertEqual(
            dict(inv.env),
            {
                "DEV_ALCHEMY_QEMU_FORCE_SOFTWARE_EMULATION": "1",
                "PKR_VAR_perf_batch_apt": "true",
                "PKR_VAR_perf_minimal_source": "false",
                "PKR_VAR_perf_tcg_tb_size": "2048",
                "PKR_VAR_perf_disk_cache": "unsafe",
            },
        )

    def test_defaults(self) -> None:
        inv = self.adapter.translate({"arch": "amd64"})
        self.assertEqual(list(inv.args), ["--arch", "amd64", "--ubuntu-type", "server"])
        self.assertEqual(dict(inv.env), {})
        self.assertEqual(dict(self.adapter.translate({"arch": "amd64", "accelerator": "kvm"}).env), {})

    def test_invalid_switches(self) -> None:
        for switches in (
            {},
            {"arch": "riscv64"},
            {"arch": "amd64", "ubuntu_type": "core"},
            {"arch": "amd64", "accelerator": "hvf"},
            {"arch": "amd64", "cpus": 0},
            {"arch": "amd64", "memory": "4096"},
            {"arch": "amd64", "perf_batch_apt": "yes"},
            {"arch": "amd64", "perf_tcg_cpus": -1},
            {"arch": "amd64", "perf_tcg_cpus": True},
            {"arch": "amd64", "perf_disk_cache": 1},
            {"arch": "amd64", "perf_validate": False},
            {"arch": "amd64", "perf_unknown": True},
            {"arch": "amd64", "disk": "virtio"},
        ):
            with self.subTest(switches=switches), self.assertRaises(ValueError):
                self.adapter.translate(switches)

    def test_perf_switches_match_the_template(self) -> None:
        template = (REPO_ROOT / pq.TEMPLATE).read_text(encoding="utf-8")
        variables = dict(re.findall(r'variable "(perf_\w+)" \{\s*type\s*=\s*(\w+)', template))
        self.assertEqual(set(variables) - {"perf_validate"}, set(pq.PERF_SWITCHES))
        kinds = {"string": str, "number": int, "bool": bool}
        for name, kind in pq.PERF_SWITCHES.items():
            with self.subTest(name=name):
                self.assertIs(kinds[variables[name]], kind)

    def test_run_environment_and_command(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            run_dir = Path(tmp)
            ctx = context(run_dir, {"arch": "amd64", "ubuntu_type": "server", "perf_disk_cache": "none"}, self.adapter)
            base = {"PATH": "/usr/bin", "PKR_VAR_perf_disk_cache": "unsafe", "PKR_VAR_perf_batch_apt": "true", "DEV_ALCHEMY_QEMU_FORCE_SOFTWARE_EMULATION": "1"}
            env = self.adapter.run_env(ctx, base)
            self.assertEqual(env["PATH"], "/usr/bin")
            self.assertEqual(env["PKR_VAR_perf_disk_cache"], "none")
            self.assertNotIn("PKR_VAR_perf_batch_apt", env)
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
            self.assertTrue(log.startswith("SW_BENCH_ADAPTER expect accelerator=tcg\nSW_BENCH_ADAPTER command "))
            self.assertEqual(adapter.accelerator(ctx.switches), "tcg")
            self.assertEqual(adapter.parse(log).phases[-1].name, "total")
            # translate() for the next run forgets the detected accelerator.
            adapter.translate({"arch": "amd64", "accelerator": "kvm"})
            self.assertEqual(adapter.accelerator({"arch": "amd64", "accelerator": "kvm"}), "kvm")
            self.assertEqual(adapter.accelerator({"arch": "amd64"}), "unknown")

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


class ArtifactTest(unittest.TestCase):
    def test_allocated_size_not_apparent_size(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            run_dir = Path(tmp)
            adapter = pq.PackerQemuUbuntu()
            ctx = context(run_dir, {"arch": "amd64"}, adapter)
            self.assertIsNone(adapter.artifact_size(ctx))
            self.assertEqual([c.passed for c in adapter.post_run_checks(ctx)], [False])
            image = adapter.artifact_path(ctx)
            with image.open("wb") as fh:  # sparse: 64 MiB apparent, a few KiB written
                fh.write(b"x" * 4096)
                fh.truncate(64 * 2**20)
            size = adapter.artifact_size(ctx)
            self.assertEqual(size, image.stat().st_blocks * 512)
            self.assertLess(size, image.stat().st_size)
            self.assertEqual([c.passed for c in adapter.post_run_checks(ctx)], [True])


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
            ("packer", "plugins", "installed"): "/plugins/github.com/hashicorp/qemu/packer-plugin-qemu_v1.1.8_x5.0_linux_amd64\n",
        }
        versions = pq.collect_tool_versions(lambda argv: outputs.get(tuple(argv)))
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

    def test_matrix_is_plain_json(self) -> None:
        data = json.loads(BASELINE_MATRIX.read_text())
        parse_matrix(data)


if __name__ == "__main__":
    unittest.main()
