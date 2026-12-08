"""Translation pins for the checkpoint 4 matrices and the build defaults matrix.

The adapter always passes --install-source, the installer too. These tests pin
the full wrapper invocation of the recorded checkpoint 4 variants, so a change
of the adapter cannot silently change what an existing matrix runs. The Go
test TestBuildDefaultsMatrixMatchesTheResolver in pkg/build keeps the
defaults-* variants of matrix-cp4-defaults.json in step with sailwright build.
"""

from __future__ import annotations

import tempfile
import unittest
from pathlib import Path

from scripts.bench import core
from scripts.bench.adapters import packer_qemu_ubuntu as pq
from scripts.bench.core import load_matrix

MATRIX_DIR = Path(__file__).resolve().parents[3] / "docs" / "benchmarks" / "qemu-linux-build"
CP4_AMD64_MATRIX = MATRIX_DIR / "matrix-cp4-amd64.json"
DEFAULTS_MATRIX = MATRIX_DIR / "matrix-cp4-defaults.json"


def translate(matrix: Path, name: str) -> pq.Invocation:
    variant = next(v for v in load_matrix(matrix).variants if v.name == name)
    return pq.PackerQemuUbuntu().translate(variant.switches)


class Cp4Amd64TranslationTest(unittest.TestCase):
    def test_baseline(self) -> None:
        inv = translate(CP4_AMD64_MATRIX, "baseline")
        self.assertEqual(list(inv.args), ["--arch", "amd64", "--ubuntu-type", "server", "--install-source", "installer"])
        self.assertEqual(dict(inv.env), {})

    def test_c1_a_batch_apt(self) -> None:
        inv = translate(CP4_AMD64_MATRIX, "c1-a-batch-apt")
        self.assertEqual(list(inv.args), ["--arch", "amd64", "--ubuntu-type", "server", "--install-source", "cloudimg"])
        self.assertEqual(
            dict(inv.env),
            {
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
        self.assertEqual(list(legacy.args), ["--arch", "amd64", "--ubuntu-type", "server", "--install-source", "installer"])
        self.assertEqual(dict(legacy.env), {})

        desktop = translate(DEFAULTS_MATRIX, "defaults-desktop")
        self.assertEqual(list(desktop.args), ["--arch", "amd64", "--ubuntu-type", "desktop", "--install-source", "installer"])
        self.assertEqual(desktop.env["PKR_VAR_perf_fstrim"], "true")
        self.assertFalse({"PKR_VAR_perf_unsafe_dpkg_io", "PKR_VAR_perf_batch_apt", "PKR_VAR_perf_mask_apt_timers"} & desktop.env.keys())

    def test_dry_run(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            lines = core.dry_run(pq.PackerQemuUbuntu, load_matrix(DEFAULTS_MATRIX), 1, Path(tmp), seed=1)
        self.assertEqual(len(lines), 3)


if __name__ == "__main__":
    unittest.main()
