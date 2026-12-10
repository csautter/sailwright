"""Neutral host description: OS, architecture, CPU, cores, RAM and environment."""

from __future__ import annotations

import os
import platform
import re
import subprocess
from dataclasses import dataclass
from pathlib import Path

ENVIRONMENTS = ("host", "container")
ENVIRONMENT_OVERRIDE = "SAILWRIGHT_BENCH_ENVIRONMENT"

_ARCH_ALIASES = {
    "x86_64": "amd64",
    "amd64": "amd64",
    "x64": "amd64",
    "aarch64": "arm64",
    "arm64": "arm64",
    "armv8": "arm64",
}
_CPU_NOISE = re.compile(r"\((?:r|tm)\)|\b(?:cpu|processor|with radeon graphics)\b|@.*$", re.IGNORECASE)


@dataclass(frozen=True)
class HostInfo:
    label: str
    cpu_model: str
    cpu_cores: int | None
    ram_bytes: int | None
    os: str
    os_release: str
    arch: str


def normalize_arch(machine: str) -> str:
    machine = machine.strip().lower()
    return _ARCH_ALIASES.get(machine, re.sub(r"[^a-z0-9_]+", "_", machine) or "unknown")


def cpu_slug(model: str) -> str:
    slug = _CPU_NOISE.sub(" ", model).lower()
    slug = re.sub(r"[^a-z0-9]+", "-", slug).strip("-")
    return slug[:48].strip("-") or "unknown"


def host_label(os_name: str, arch: str, cpu_model: str) -> str:
    os_part = re.sub(r"[^a-z0-9]+", "", os_name.lower()) or "unknown"
    return f"{os_part}-{arch}-{cpu_slug(cpu_model)}"


def _run(cmd: list[str]) -> str:
    try:
        return subprocess.run(cmd, capture_output=True, text=True, timeout=5, check=False).stdout.strip()
    except (OSError, subprocess.SubprocessError):
        return ""


def _cpu_model(system: str) -> str:
    if system == "linux":
        try:
            for line in Path("/proc/cpuinfo").read_text(encoding="utf-8", errors="replace").splitlines():
                key, _, value = line.partition(":")
                if key.strip() in ("model name", "Model", "Hardware", "cpu model") and value.strip():
                    return value.strip()
        except OSError:
            pass
    elif system == "darwin":
        model = _run(["sysctl", "-n", "machdep.cpu.brand_string"])
        if model:
            return model
    return platform.processor() or "unknown"


def _ram_bytes(system: str) -> int | None:
    if system == "linux":
        try:
            for line in Path("/proc/meminfo").read_text(encoding="utf-8").splitlines():
                if line.startswith("MemTotal:"):
                    return int(line.split()[1]) * 1024
        except (OSError, ValueError, IndexError):
            pass
    if system == "darwin":
        value = _run(["sysctl", "-n", "hw.memsize"])
        if value.isdigit():
            return int(value)
    try:
        return os.sysconf("SC_PAGE_SIZE") * os.sysconf("SC_PHYS_PAGES")
    except (AttributeError, ValueError, OSError):
        return None


def detect_host() -> HostInfo:
    system = platform.system().lower() or "unknown"
    arch = normalize_arch(platform.machine())
    model = _cpu_model(system)
    return HostInfo(
        label=host_label(system, arch, model),
        cpu_model=model,
        cpu_cores=os.cpu_count(),
        ram_bytes=_ram_bytes(system),
        os=system,
        os_release=platform.release(),
        arch=arch,
    )


def detect_environment(environ: dict[str, str] | None = None) -> str:
    """Return ``container`` or ``host``. Override with SAILWRIGHT_BENCH_ENVIRONMENT."""
    environ = os.environ if environ is None else environ
    override = environ.get(ENVIRONMENT_OVERRIDE, "").strip().lower()
    if override:
        if override not in ENVIRONMENTS:
            raise ValueError(f"{ENVIRONMENT_OVERRIDE} must be one of {ENVIRONMENTS}, got {override!r}")
        return override
    if Path("/.dockerenv").exists() or Path("/run/.containerenv").exists():
        return "container"
    try:
        cgroup = Path("/proc/1/cgroup").read_text(encoding="utf-8", errors="replace")
    except OSError:
        cgroup = ""
    if re.search(r"docker|containerd|kubepods|libpod|lxc", cgroup):
        return "container"
    return "host"
