"""Translation pins for the checkpoint 4 matrices and the build defaults matrix.

The adapter always passes --install-source, the installer too. These tests pin
the full wrapper invocation of the recorded checkpoint 4 variants, so a change
of the adapter cannot silently change what an existing matrix runs. The Go
test TestBuildDefaultsMatrixMatchesTheResolver in pkg/build keeps the
defaults-* variants of matrix-cp4-defaults.json in step with sailwright build,
and TestDesktopInstallSourceMatricesMatchTheResolver does the same for the
desktop install source matrices.
"""

from __future__ import annotations

import json
import re
import tempfile
import unittest
from pathlib import Path

from scripts.bench import core
from scripts.bench.adapters import packer_qemu_ubuntu as pq
from scripts.bench.core import load_matrix

MATRIX_DIR = Path(__file__).resolve().parents[3] / "docs" / "benchmarks" / "qemu-linux-build"
CP4_AMD64_MATRIX = MATRIX_DIR / "matrix-cp4-amd64.json"
DEFAULTS_MATRIX = MATRIX_DIR / "matrix-cp4-defaults.json"
DESKTOP_MATRICES = {
    "amd64": MATRIX_DIR / "matrix-cp4-desktop-cloudimg.json",
    "arm64": MATRIX_DIR / "matrix-cp4-desktop-cloudimg-arm64.json",
}

AMD64_KVM_SWITCHES = {
    "perf_disk_cache",
    "perf_disk_discard",
    "perf_disk_detect_zeroes",
    "perf_fstrim",
    "perf_amd64_net_device",
    "perf_disable_dhcp6",
    "perf_mask_apt_timers",
    "perf_unsafe_dpkg_io",
    "perf_batch_apt",
    "perf_apt_proxy",
    "perf_initramfs_lz4",
    "perf_validate_strict",
}
INSTALLER_SWITCHES = {
    "perf_amd64_disk_interface",
    "perf_export_method",
    "perf_minimal_source",
    "perf_autoinstall_virtual_kernel",
    "perf_keep_installer_kernel",
    "perf_skip_optional_software",
}


def pinned_env(switches: set[str]) -> dict[str, str]:
    env = {}
    for name in switches:
        value = pq.HISTORICAL_PERF_DEFAULTS[name]
        env[f"PKR_VAR_{name}"] = json.dumps(value) if isinstance(value, bool) else str(value)
    return env


def translate(matrix: Path, name: str) -> pq.Invocation:
    variant = next(v for v in load_matrix(matrix).variants if v.name == name)
    return pq.PackerQemuUbuntu().translate(variant.switches)


class Cp4Amd64TranslationTest(unittest.TestCase):
    def test_baseline(self) -> None:
        inv = translate(CP4_AMD64_MATRIX, "baseline")
        self.assertEqual(list(inv.args), ["--arch", "amd64", "--ubuntu-type", "server", "--install-source", "installer"])
        self.assertEqual(inv.env, pinned_env(AMD64_KVM_SWITCHES | INSTALLER_SWITCHES))

    def test_c1_a_batch_apt(self) -> None:
        inv = translate(CP4_AMD64_MATRIX, "c1-a-batch-apt")
        self.assertEqual(list(inv.args), ["--arch", "amd64", "--ubuntu-type", "server", "--install-source", "cloudimg"])
        self.assertEqual(
            dict(inv.env),
            {
                **pinned_env(AMD64_KVM_SWITCHES | {"perf_disk_aio", "perf_cloudimg_upgrade"}),
                "PKR_VAR_perf_disk_cache": "unsafe",
                "PKR_VAR_perf_disk_discard": "unmap",
                "PKR_VAR_perf_disk_detect_zeroes": "unmap",
                "PKR_VAR_perf_amd64_net_device": "virtio-net-pci",
                "PKR_VAR_perf_cloudimg_upgrade": "batch",
                "PKR_VAR_perf_unsafe_dpkg_io": "true",
                "PKR_VAR_perf_batch_apt": "true",
            },
        )


class BuildDefaultsMatrixTest(unittest.TestCase):
    def test_variants(self) -> None:
        matrix = load_matrix(DEFAULTS_MATRIX)
        self.assertEqual((matrix.adapter, matrix.study), ("packer_qemu_ubuntu", "qemu-linux-build"))
        self.assertEqual([v.name for v in matrix.variants], ["defaults-server", "legacy-server", "defaults-desktop"])
        for variant in matrix.variants:
            with self.subTest(variant.name):
                self.assertEqual((variant.switches["arch"], variant.switches["accelerator"]), ("amd64", "kvm"))

    def test_translation(self) -> None:
        server = translate(DEFAULTS_MATRIX, "defaults-server")
        self.assertEqual(list(server.args), ["--arch", "amd64", "--ubuntu-type", "server", "--install-source", "cloudimg"])
        self.assertEqual(server.env["PKR_VAR_perf_cloudimg_upgrade"], "batch")
        self.assertEqual(server.env["PKR_VAR_perf_mask_apt_timers"], "true")

        legacy = translate(DEFAULTS_MATRIX, "legacy-server")
        self.assertEqual(legacy, translate(CP4_AMD64_MATRIX, "baseline"))

        desktop = translate(DEFAULTS_MATRIX, "defaults-desktop")
        self.assertEqual(list(desktop.args), ["--arch", "amd64", "--ubuntu-type", "desktop", "--install-source", "installer"])
        self.assertEqual(desktop.env["PKR_VAR_perf_fstrim"], "true")
        for name in ("perf_unsafe_dpkg_io", "perf_batch_apt", "perf_mask_apt_timers"):
            self.assertEqual(desktop.env[f"PKR_VAR_{name}"], "false")

    def test_historical_pins_match_template_defaults(self) -> None:
        # A template default change must be reviewed independently of the pins.
        # Keep the historical values so the published baselines stay reproducible.
        kinds = {"string": str, "number": int, "bool": bool}
        for path in (pq.TEMPLATE, pq.CLOUD_TEMPLATE):
            with self.subTest(template=path):
                template = (pq.REPO_ROOT / path).read_text(encoding="utf-8")
                variables = re.findall(r'variable "(perf_\w+)" \{\s*type\s*=\s*(\w+)\s*default\s*=\s*([^\n]+)', template)
                self.assertEqual(len(variables), len(re.findall(r'variable "perf_\w+"', template)))
                defaults = dict(pq.HISTORICAL_PERF_DEFAULTS)
                if path == pq.TEMPLATE:
                    del defaults["perf_cloudimg_upgrade"]
                self.assertEqual({name: json.loads(value) for name, _, value in variables}, defaults)
                self.assertEqual({name: kinds[kind] for name, kind, _ in variables},
                                 {name: type(value) for name, value in defaults.items()})

    def test_dry_run(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            lines = core.dry_run(pq.PackerQemuUbuntu, load_matrix(DEFAULTS_MATRIX), 1, Path(tmp), seed=1)
        self.assertEqual(len(lines), 3)
        legacy = next(line for line in lines if "legacy-server" in line)
        self.assertIn("PKR_VAR_perf_disk_cache= ", legacy)
        self.assertIn("PKR_VAR_perf_export_method=cp ", legacy)
        self.assertIn("PKR_VAR_perf_validate_strict=false ", legacy)


class DesktopInstallSourceMatrixTest(unittest.TestCase):
    def test_variants(self) -> None:
        for arch, accelerator in (("amd64", "kvm"), ("arm64", "tcg")):
            with self.subTest(arch=arch):
                matrix = load_matrix(DESKTOP_MATRICES[arch])
                self.assertEqual((matrix.adapter, matrix.study), ("packer_qemu_ubuntu", "qemu-linux-build"))
                self.assertEqual([v.name for v in matrix.variants], ["cloudimg-desktop", "installer-desktop"])
                for variant in matrix.variants:
                    self.assertEqual(
                        (variant.switches["arch"], variant.switches["accelerator"], variant.switches["ubuntu_type"]),
                        (arch, accelerator, "desktop"),
                    )

    def test_translation(self) -> None:
        for arch in ("amd64", "arm64"):
            with self.subTest(arch=arch):
                cloud = translate(DESKTOP_MATRICES[arch], "cloudimg-desktop")
                self.assertEqual(list(cloud.args), ["--arch", arch, "--ubuntu-type", "desktop", "--install-source", "cloudimg"])
                self.assertEqual(cloud.env["PKR_VAR_perf_cloudimg_upgrade"], "batch")
                for name in ("perf_unsafe_dpkg_io", "perf_batch_apt", "perf_mask_apt_timers"):
                    self.assertEqual(cloud.env[f"PKR_VAR_{name}"], "true")
                self.assertTrue(INSTALLER_SWITCHES.isdisjoint(n.removeprefix("PKR_VAR_") for n in cloud.env))

                installer = translate(DESKTOP_MATRICES[arch], "installer-desktop")
                self.assertEqual(list(installer.args), ["--arch", arch, "--ubuntu-type", "desktop", "--install-source", "installer"])
                self.assertEqual(installer.env["PKR_VAR_perf_fstrim"], "true")
        self.assertEqual(translate(DESKTOP_MATRICES["amd64"], "installer-desktop"), translate(DEFAULTS_MATRIX, "defaults-desktop"))


if __name__ == "__main__":
    unittest.main()
