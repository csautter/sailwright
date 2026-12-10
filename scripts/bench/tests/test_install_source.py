"""Install source selection: the cloud image path through the adapter, parser and result rows."""

from __future__ import annotations

import json
import tempfile
import unittest
from pathlib import Path
from unittest import mock

from scripts.bench import core
from scripts.bench.adapter import RunContext
from scripts.bench.adapters import packer_qemu_ubuntu as pq
from scripts.bench.core import Matrix, Variant, parse_matrix, record_install_source
from scripts.bench.sanitize import Sanitizer
from scripts.bench.schema import validate_result
from scripts.bench.tests.fake_adapters import FakeBuildAdapter
from scripts.bench.tests.test_core import make_runner, read_lines
from scripts.bench.tests.test_packer_qemu_ubuntu import checks, context, failed, fixture, phases

CLOUD_FIXTURE = "amd64-kvm-server-cloudimg.txt"
CLOUD_CHECK_NAMES = ("cloud_init", "cloud_init_disabled", "rootfs", "ssh_host_key_unit", "ssh_host_keys", "ssh_password_auth")
COMMON_CHECK_NAMES = (
    "kernel",
    "systemd",
    "network",
    "dns",
    "guest_agent",
    "hyperv_tools",
    "apt_timers",
    "apt_proxy",
    "dpkg_io",
    "man_db",
    "initramfs",
)
CLOUD_DESKTOP_CHECK_NAMES = (
    "gdm3",
    "renderer",
    "display_manager",
    "default_target",
    "network_manager",
    "nm_connection",
    "networkd_disabled",
    "cloud_init_netplan",
    "nm_build_state",
)
RESULT_ROW = Path(__file__).parent / "fixtures" / "results" / "results-n1.jsonl"


def _with_upgrade_marker(text: str, mode: str) -> str:
    """The cloud fixture with the guest's upgrade mode marker at the start of apt_base."""
    start = "qemu.ubuntu: SW_BENCH_PHASE apt_base start\n"
    marker_line = next(line for line in text.splitlines(keepends=True) if line.endswith(start))
    ts = marker_line.split(",", 1)[0]
    return text.replace(marker_line, marker_line + f"{ts},,ui,message,    qemu.ubuntu: SW_BENCH_CLOUDIMG_UPGRADE {mode}\n", 1)


def cloud_desktop_log() -> str:
    """The cloud server fixture with the desktop phase and all current guest checks."""
    text = fixture(CLOUD_FIXTURE).replace("ubuntu_type=server", "ubuntu_type=desktop")
    text = text.replace("--ubuntu-type server", "--ubuntu-type desktop").replace("qemu-ubuntu-server-packer", "qemu-ubuntu-desktop-packer")
    base_end = "1764930300,,ui,message,    qemu.ubuntu: SW_BENCH_PHASE apt_base end\n"
    desktop = (
        "1764930302,,ui,message,    qemu.ubuntu: SW_BENCH_PHASE apt_desktop start\n"
        "1764930306,,ui,message,    qemu.ubuntu: SW_BENCH_PHASE apt_desktop end\n"
    )
    finalize_end = "1764930325,,ui,message,    qemu.ubuntu: SW_BENCH_PHASE finalize end\n"
    seal = "1764930325,,ui,message,    qemu.ubuntu: SW_BENCH_CHECK nm_build_state pass persistent state is empty\n"
    last_check = "1764930328,,ui,message,    qemu.ubuntu: SW_BENCH_CHECK ssh_password_auth pass PasswordAuthentication yes\n"
    checks_text = "".join(
        f"1764930328,,ui,message,    qemu.ubuntu: SW_BENCH_CHECK {name} pass ok\n"
        for name in ("hyperv_tools", *CLOUD_DESKTOP_CHECK_NAMES)
        if name != "nm_build_state"
    )
    for old, new in ((base_end, base_end + desktop), (finalize_end, seal + finalize_end), (last_check, last_check + checks_text)):
        assert text.count(old) == 1, old
        text = text.replace(old, new)
    return text


def upgrade_check(row: dict) -> dict | None:
    return next((c for c in row["validity"]["checks"] if c["name"] == "cloudimg.upgrade"), None)


class CloudImageParserTest(unittest.TestCase):
    def test_cloud_fixture_reports_boot_to_ssh_as_cloud_boot(self) -> None:
        text = fixture(CLOUD_FIXTURE)
        parsed = pq.parse_log(text)
        self.assertEqual(pq.detect_install_source(text), "cloudimg")
        self.assertEqual(
            phases(parsed),
            {
                "cloud_boot": 47.0,
                "cloudinit": 28.0,
                "apt_base": 190.0,
                "finalize": 15.0,
                "shutdown": 12.0,
                "total": 341.0,
            },
        )
        self.assertEqual([p.name for p in parsed.phases], list(pq.CLOUD_PHASE_ORDER))
        self.assertEqual(failed(parsed), [])
        self.assertEqual(checks(parsed)["phases.complete"], (True, "all required phases found"))
        for name in CLOUD_CHECK_NAMES:
            self.assertTrue(checks(parsed)[f"guest.{name}"][0], name)

    def test_cloud_run_requires_each_cloud_guest_check(self) -> None:
        lines = fixture(CLOUD_FIXTURE).splitlines()
        missing_cases = [(name,) for name in CLOUD_CHECK_NAMES]
        for missing in (*missing_cases, CLOUD_CHECK_NAMES):
            with self.subTest(missing=missing):
                text = "\n".join(
                    line for line in lines if not any(f"SW_BENCH_CHECK {name} pass" in line for name in missing)
                )
                self.assertCountEqual(failed(pq.parse_log(text)), [f"guest.{name}" for name in missing])

    def test_cloud_run_requires_cloud_boot_and_its_own_phases(self) -> None:
        text = fixture(CLOUD_FIXTURE)
        no_boot = "\n".join(line for line in text.splitlines() if "booting disk image" not in line)
        self.assertEqual(checks(pq.parse_log(no_boot))["phases.complete"], (False, "missing: cloud_boot"))
        no_finalize = "\n".join(line for line in text.splitlines() if "SW_BENCH_PHASE finalize" not in line)
        self.assertEqual(checks(pq.parse_log(no_finalize))["phases.complete"], (False, "missing: finalize"))
        not_sealed = text.replace("cloud_init_disabled pass", "cloud_init_disabled fail")
        self.assertEqual(failed(pq.parse_log(not_sealed)), ["guest.cloud_init_disabled"])

    def test_cloud_desktop_reports_apt_desktop_and_its_checks(self) -> None:
        text = cloud_desktop_log()
        parsed = pq.parse_log(text)
        self.assertEqual((pq.detect_install_source(text), pq.detect_edition(text)), ("cloudimg", "desktop"))
        self.assertEqual([p.name for p in parsed.phases], list(pq.CLOUD_DESKTOP_PHASE_ORDER))
        self.assertEqual(phases(parsed)["apt_desktop"], 4.0)
        self.assertEqual(failed(parsed), [])
        reported = {name for name in checks(parsed) if name.startswith("guest.")}
        self.assertEqual(reported, {f"guest.{name}" for name in (*COMMON_CHECK_NAMES, *CLOUD_CHECK_NAMES, *CLOUD_DESKTOP_CHECK_NAMES)})

    def test_cloud_desktop_requires_apt_desktop(self) -> None:
        cut = "\n".join(line for line in cloud_desktop_log().splitlines() if "SW_BENCH_PHASE apt_desktop" not in line)
        self.assertEqual(checks(pq.parse_log(cut))["phases.complete"], (False, "missing: apt_desktop"))

    def test_cloud_desktop_requires_each_guest_check(self) -> None:
        lines = cloud_desktop_log().splitlines()
        for name in (*COMMON_CHECK_NAMES, *CLOUD_CHECK_NAMES, *CLOUD_DESKTOP_CHECK_NAMES):
            with self.subTest(missing=name):
                marker = f"SW_BENCH_CHECK {name} pass "
                self.assertEqual(sum(marker in line for line in lines), 1)
                text = "\n".join(line for line in lines if marker not in line)
                self.assertEqual(failed(pq.parse_log(text)), [f"guest.{name}"])

    def test_older_server_and_installer_logs_accept_missing_network_checks(self) -> None:
        for name in (CLOUD_FIXTURE, "amd64-kvm-server.txt", "amd64-kvm-desktop.txt"):
            with self.subTest(fixture=name):
                text = "\n".join(
                    line for line in fixture(name).splitlines()
                    if "SW_BENCH_CHECK dns " not in line and "SW_BENCH_CHECK network " not in line
                )
                self.assertEqual(failed(pq.parse_log(text)), [])

    def test_cloud_desktop_rejects_failed_network_manager_seal(self) -> None:
        text = cloud_desktop_log().replace("nm_build_state pass", "nm_build_state fail")
        self.assertEqual(failed(pq.parse_log(text)), ["guest.nm_build_state"])
        self.assertNotIn("guest.nm_build_state", checks(pq.parse_log(fixture("amd64-kvm-desktop.txt"))))

    def test_installer_fixtures_keep_their_phases(self) -> None:
        for name in ("amd64-kvm-server.txt", "arm64-tcg-server.txt", "amd64-kvm-desktop.txt"):
            with self.subTest(fixture=name):
                text = fixture(name)
                parsed = pq.parse_log(text)
                self.assertEqual(pq.detect_install_source(text), "installer")
                self.assertNotIn("cloud_boot", phases(parsed))
                self.assertIn("install", phases(parsed))
                self.assertEqual(checks(parsed)["phases.complete"][0], True)

    def test_install_source_falls_back_to_the_adapter_header(self) -> None:
        text = fixture(CLOUD_FIXTURE)
        headers_only = "\n".join(line for line in text.splitlines() if not line.startswith("+ packer build"))
        self.assertEqual(pq.detect_install_source(headers_only), "cloudimg")
        bare = "\n".join(line for line in headers_only.splitlines() if "expect install_source" not in line)
        self.assertEqual(pq.detect_install_source(bare), "installer")


class CloudImageSwitchTest(unittest.TestCase):
    def setUp(self) -> None:
        self.adapter = pq.PackerQemuUbuntu()

    def test_cloud_image_uses_cloud_specific_pins(self) -> None:
        installer = self.adapter.translate({"arch": "arm64", "perf_disk_cache": "none"})
        default = self.adapter.translate({"arch": "arm64", "install_source": "installer", "perf_disk_cache": "none"})
        cloud = self.adapter.translate({"arch": "arm64", "install_source": "cloudimg", "perf_disk_cache": "none"})
        self.assertEqual(installer, default)
        # The installer is passed explicitly too: sailwright build picks a
        # host-dependent default, so a run never relies on one.
        self.assertEqual(list(installer.args), ["--arch", "arm64", "--ubuntu-type", "server", "--install-source", "installer"])
        self.assertEqual(list(cloud.args), [*installer.args[:-1], "cloudimg"])
        cloud_defaults = {
            key: value for key, value in installer.env.items()
            if key.removeprefix("PKR_VAR_") not in pq.INSTALLER_ONLY_SWITCHES
        }
        self.assertEqual(cloud.env, {**cloud_defaults, "PKR_VAR_perf_cloudimg_upgrade": "batch"})

    def test_cloud_image_rejects_unsupported_switches(self) -> None:
        for switches, message in (
            ({"install_source": "netboot"}, "install_source must be one of"),
            ({"install_source": "cloudimg", "perf_minimal_source": True}, "perf_minimal_source do not apply"),
            ({"install_source": "cloudimg", "perf_export_method": "mv"}, "perf_export_method do not apply"),
            ({"install_source": "cloudimg", "perf_amd64_disk_interface": "ide"}, "perf_amd64_disk_interface do not apply"),
            ({"install_source": "cloudimg", "perf_export_method": "cp"}, "perf_export_method do not apply"),
            ({"install_source": "cloudimg", "perf_minimal_source": False}, "perf_minimal_source do not apply"),
        ):
            with self.subTest(switches=switches):
                with self.assertRaisesRegex(ValueError, message):
                    self.adapter.translate({"arch": "amd64", **switches})

    def test_cloud_image_builds_the_desktop(self) -> None:
        server = self.adapter.translate({"arch": "amd64", "install_source": "cloudimg"})
        desktop = self.adapter.translate({"arch": "amd64", "install_source": "cloudimg", "ubuntu_type": "desktop"})
        self.assertEqual(list(desktop.args), ["--arch", "amd64", "--ubuntu-type", "desktop", "--install-source", "cloudimg"])
        self.assertEqual(desktop.env, server.env)
        with self.assertRaisesRegex(ValueError, "perf_minimal_source do not apply"):
            self.adapter.translate({"arch": "amd64", "install_source": "cloudimg", "ubuntu_type": "desktop", "perf_minimal_source": True})

    def test_apt_proxy_works_on_the_cloud_path(self) -> None:
        cloud = self.adapter.translate({"arch": "amd64", "install_source": "cloudimg", "apt_proxy": "cold"})
        self.assertEqual(cloud.env[pq.APT_PROXY_ENV], pq.APT_PROXY_URL)

    def test_cloud_upgrade_mode_validation(self) -> None:
        for source in ({}, {"install_source": "installer"}):
            with self.subTest(source=source):
                with self.assertRaisesRegex(ValueError, "perf_cloudimg_upgrade requires install_source=cloudimg"):
                    self.adapter.translate({"arch": "amd64", "perf_cloudimg_upgrade": "unattended", **source})

        for mode in ("", "security", True, None):
            with self.subTest(mode=mode):
                with self.assertRaisesRegex(ValueError, "perf_cloudimg_upgrade must be one of unattended, batch, off"):
                    self.adapter.translate({"arch": "amd64", "install_source": "cloudimg", "perf_cloudimg_upgrade": mode})

    def test_cloud_upgrade_modes_pass_through_and_are_recorded(self) -> None:
        modes = ("unattended", "batch", "off")
        base_switches = {"arch": "amd64", "install_source": "cloudimg"}
        matrix = parse_matrix([
            {"name": "default", "switches": base_switches},
            *(
                {"name": mode, "switches": {**base_switches, "perf_cloudimg_upgrade": mode}}
                for mode in modes
            ),
        ])
        # Mode names double as user or host names: the switch values and the
        # recorded effective mode must survive sanitizing.
        for sanitizer in (Sanitizer(usernames=modes), Sanitizer(hostnames=modes)):
            with self.subTest(sanitizer=sanitizer):
                rows = self._run_cloud_matrix(matrix, sanitizer)
                self.assertEqual(rows["default"]["variant"]["switches"], base_switches)
                self.assertEqual(
                    upgrade_check(rows["default"]),
                    {"name": "cloudimg.upgrade", "passed": True, "detail": "mode=batch", "source": "log"},
                )
                for mode in modes:
                    with self.subTest(mode=mode):
                        self.assertEqual(rows[mode]["variant"]["switches"]["perf_cloudimg_upgrade"], mode)
                        self.assertEqual(
                            upgrade_check(rows[mode]),
                            {"name": "cloudimg.upgrade", "passed": True, "detail": f"mode={mode}", "source": "log"},
                        )

    def test_only_fixed_upgrade_details_skip_name_redaction(self) -> None:
        sanitizer = Sanitizer(usernames=("batch", "guest"), hostnames=("off", "builder"))
        kept = (
            "mode=batch",
            "mode=off (no guest marker)",
            "mode=unattended expected, guest reported off",
        )
        for detail in kept:
            with self.subTest(detail=detail):
                check = {"name": "cloudimg.upgrade", "passed": True, "detail": detail, "source": "log"}
                self.assertEqual(core._sanitize_check(check, sanitizer), check)
        redacted = (
            ("cloudimg.upgrade", "mode=builder", "mode=<host>"),
            ("cloudimg.upgrade", "mode=batch on builder", "mode=<user> on <host>"),
            ("cloudimg.upgrade", "mode=batch expected, guest reported builder", "mode=<user> expected, <user> reported <host>"),
            ("other.check", "mode=batch", "mode=<user>"),
        )
        for name, detail, want in redacted:
            with self.subTest(name=name, detail=detail):
                check = {"name": name, "passed": True, "detail": detail, "source": "log"}
                self.assertEqual(core._sanitize_check(check, sanitizer)["detail"], want)

    def test_rows_record_the_effective_upgrade_mode(self) -> None:
        base_switches = {"arch": "amd64", "install_source": "cloudimg"}
        matrix = parse_matrix([
            {"name": "default", "switches": base_switches},
            {"name": "unattended", "switches": {**base_switches, "perf_cloudimg_upgrade": "unattended"}},
        ])
        rows = self._run_cloud_matrix(matrix, Sanitizer())
        self.assertEqual(
            upgrade_check(rows["default"]), {"name": "cloudimg.upgrade", "passed": True, "detail": "mode=batch", "source": "log"}
        )
        self.assertEqual(upgrade_check(rows["unattended"])["detail"], "mode=unattended")

    def _run_cloud_matrix(self, matrix: Matrix, sanitizer: Sanitizer) -> dict[str, dict]:
        """Run a cloud image matrix with a fake build that logs like the template does."""
        upgrade_env = "PKR_VAR_perf_cloudimg_upgrade"

        def fake_build(adapter: pq.PackerQemuUbuntu, ctx: RunContext) -> int:
            env = adapter.run_env(ctx, {upgrade_env: "inherited"})
            mode = ctx.switches.get("perf_cloudimg_upgrade", "batch")
            self.assertEqual(env.get(upgrade_env), mode)
            adapter.artifact_path(ctx).write_bytes(b"image")
            header = f"SW_BENCH_ADAPTER expect cloudimg_upgrade={pq.cloudimg_upgrade_mode(ctx.switches)}\n"
            ctx.log_path.write_text(header + _with_upgrade_marker(fixture(CLOUD_FIXTURE), mode))
            return 0

        with (
            tempfile.TemporaryDirectory() as tmp,
            mock.patch.object(pq.PackerQemuUbuntu, "_run_build", fake_build),
            mock.patch.object(pq.PackerQemuUbuntu, "tool_versions", return_value={}),
        ):
            runner = core.Runner(pq.PackerQemuUbuntu, Path(tmp), sanitizer=sanitizer)
            summary = runner.run(matrix, reps=1, seed=1)
            self.assertEqual((summary.total, summary.invalid), (len(matrix.variants), 0))
            return {row["variant"]["name"]: row for row in core.load_results(summary.results_path)}

    def test_cloud_translation_passes_the_effective_upgrade_mode(self) -> None:
        base = {"arch": "amd64", "install_source": "cloudimg"}
        self.assertEqual(self.adapter.translate(base).env["PKR_VAR_perf_cloudimg_upgrade"], "batch")
        for mode in ("unattended", "batch", "off"):
            with self.subTest(mode=mode):
                env = self.adapter.translate({**base, "perf_cloudimg_upgrade": mode}).env
                self.assertEqual(env["PKR_VAR_perf_cloudimg_upgrade"], mode)
        self.assertNotIn("PKR_VAR_perf_cloudimg_upgrade", self.adapter.translate({"arch": "amd64"}).env)
        self.assertEqual(pq.cloudimg_upgrade_mode(base), "batch")
        self.assertIsNone(pq.cloudimg_upgrade_mode({"arch": "amd64"}))

    def test_cloud_upgrade_check_compares_header_and_guest_marker(self) -> None:
        text = fixture(CLOUD_FIXTURE)
        header = "SW_BENCH_ADAPTER expect cloudimg_upgrade={}\n"
        for name, log, want in (
            ("published log without header or marker", text, None),
            ("header only", header.format("batch") + text, (True, "mode=batch (no guest marker)")),
            ("marker only", _with_upgrade_marker(text, "off"), (True, "mode=off")),
            ("header and marker agree", header.format("batch") + _with_upgrade_marker(text, "batch"), (True, "mode=batch")),
            ("header and marker disagree", header.format("batch") + _with_upgrade_marker(text, "unattended"),
             (False, "mode=batch expected, guest reported unattended")),
        ):
            with self.subTest(name):
                self.assertEqual(checks(pq.parse_log(log)).get("cloudimg.upgrade"), want)
        installer = fixture("amd64-kvm-server.txt")
        self.assertNotIn("cloudimg.upgrade", checks(pq.parse_log(header.format("batch") + installer)))

    def test_dry_run_shows_the_install_source(self) -> None:
        matrix = Matrix(
            variants=(
                Variant("installer", {"arch": "amd64"}),
                Variant("cloud", {"arch": "amd64", "install_source": "cloudimg"}),
                Variant("cloud-proxy", {"arch": "amd64", "install_source": "cloudimg", "apt_proxy": "warm"}),
            )
        )
        with tempfile.TemporaryDirectory() as tmp:
            lines = core.dry_run(pq.PackerQemuUbuntu, matrix, 1, Path(tmp), seed=1)
        shown = {line.split(": ", 1)[0].split("-", 1)[1].rsplit("-r", 1)[0]: line for line in lines}
        self.assertTrue(shown["installer"].endswith("# apt_proxy=off install_source=installer"))
        self.assertIn("--install-source installer", shown["installer"])
        self.assertTrue(shown["cloud"].endswith("# apt_proxy=off install_source=cloudimg"))
        self.assertIn("--install-source cloudimg", shown["cloud"])
        self.assertIn("apt_proxy=warm install_source=cloudimg: start apt-cacher-ng", shown["cloud-proxy"])

    def test_cloud_run_writes_the_header_the_parser_reads(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            ctx = context(Path(tmp), {"arch": "amd64", "install_source": "cloudimg"}, self.adapter)
            ctx.log_path.touch()
            with mock.patch.object(self.adapter, "command", return_value=["true"]):
                self.adapter.run(ctx)
            text = ctx.log_path.read_text()
        self.assertIn("SW_BENCH_ADAPTER expect install_source=cloudimg\n", text)
        self.assertIn("SW_BENCH_ADAPTER expect cloudimg_upgrade=batch\n", text)
        self.assertEqual(pq.detect_install_source(text), "cloudimg")

    def test_subject_names_the_cloud_image_serial(self) -> None:
        subject = self.adapter.subject({"arch": "amd64", "install_source": "cloudimg"})
        self.assertRegex(subject.os_version or "", r"^\d+\.\d+ cloud image \d{8}(\.\d+)?$")
        self.assertNotIn("cloud image", self.adapter.subject({"arch": "amd64"}).os_version or "")


class InstallSourceRowTest(unittest.TestCase):
    def test_rows_record_the_install_source(self) -> None:
        matrix = Matrix(variants=(Variant("a", {}), Variant("b", {"install_source": "cloudimg"})))
        with tempfile.TemporaryDirectory() as tmp:
            summary = make_runner(FakeBuildAdapter, Path(tmp)).run(matrix, reps=1, seed=1)
            rows = {row["variant"]["name"]: row for row in read_lines(summary.results_path)}
        self.assertEqual(rows["a"]["install_source"], "installer")
        self.assertEqual(rows["b"]["install_source"], "cloudimg")
        self.assertEqual(rows["b"]["variant"]["switches"]["install_source"], "cloudimg")

    def test_field_is_optional_and_has_a_closed_enum(self) -> None:
        row = json.loads(RESULT_ROW.read_text().splitlines()[0])
        self.assertNotIn("install_source", row)
        self.assertEqual(validate_result(row), [])
        self.assertEqual(record_install_source(row), "installer")
        for source in ("installer", "cloudimg"):
            self.assertEqual(validate_result({**row, "install_source": source}), [])
            self.assertEqual(record_install_source({**row, "install_source": source}), source)
        self.assertTrue(validate_result({**row, "install_source": "netboot"}))


if __name__ == "__main__":
    unittest.main()
