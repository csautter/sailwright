"""Benchmark adapter for the Ubuntu QEMU Packer build on Linux hosts.

One run executes ``build/packer/linux/ubuntu/linux-ubuntu-qemu.sh`` with the
variant's switches, ``packer build -machine-readable`` output and validation
enabled, and writes everything the wrapper prints (stdout and stderr) to the
raw log. ``parse`` derives phases, checks and metrics from that log only, so
``bench.py reparse`` can rebuild them later.

Switch mapping (``translate``):

=====================  =========================================================
Switch                 Effect
=====================  =========================================================
``arch``               wrapper ``--arch`` (``amd64`` or ``arm64``; required)
``ubuntu_type``        wrapper ``--ubuntu-type`` (``server`` or ``desktop``;
                       default ``server``)
``accelerator``        expected accelerator: ``kvm`` (no change, the run is
                       invalid if the wrapper falls back to TCG), ``tcg``
                       (``DEV_ALCHEMY_QEMU_FORCE_SOFTWARE_EMULATION=1``) or
                       ``auto`` (default: whatever the wrapper decides)
``cpus``, ``memory``   wrapper ``--cpus`` / ``--memory`` (whole numbers)
``apt_proxy``           managed apt-cacher-ng mode (``off``, ``cold`` or ``warm``)
``install_source``     ``installer`` (default) or ``cloudimg``: always passed
                       as wrapper ``--install-source <source>``, the installer
                       too; ``cloudimg`` builds both types and rejects the
                       installer-only ``perf_*`` switches
``perf_cloudimg_upgrade``  Cloud image only: ``batch`` (default),
                          ``unattended`` or ``off``; always passed to the
                          wrapper explicitly
``perf_<name>``        ``PKR_VAR_perf_<name>``; booleans become ``true`` /
                       ``false``. Only the template's ``perf_*`` variables are
                       accepted. The adapter sets ``perf_validate`` and
                       ``perf_apt_proxy`` itself.
=====================  =========================================================

Every run also gets ``--headless``, ``--build-output-dir <run dir>/packer-output``,
``--artifact-output-path <run dir>/<image>.qcow2``,
``DEV_ALCHEMY_PACKER_MACHINE_READABLE=1`` and ``PKR_VAR_perf_validate=true``.
Inherited ``PKR_VAR_perf_*`` and ``DEV_ALCHEMY_QEMU_FORCE_SOFTWARE_EMULATION``
variables cannot change a variant. The adapter passes the historical template
defaults for every omitted performance switch that applies to the variant's
install source, architecture and accelerator. The dry-run preview shows these
assignments and unsets unused variables (``env -u``) so replaying it in any
shell runs the same variant. Paths are made absolute in the caller's working
directory before the wrapper starts in the repository root.

Phase boundaries (machine-readable timestamps, whole seconds). Each boundary
is the first matching line unless noted; a phase without both boundaries, or
whose end precedes its start, is not reported:

=============  ===========================================  ==============================================
Phase          Start                                        End
=============  ===========================================  ==============================================
``boot``       ``Starting VM, booting from CD-ROM``         ``Typing the boot commands over VNC...``
``install``    ``Typing the boot commands over VNC...``     ``Connected to SSH!``
``cloud_boot`` ``Starting VM, booting disk image``          ``Connected to SSH!``
``cloudinit``  first ``SW_BENCH_PHASE cloudinit start``     last ``SW_BENCH_PHASE cloudinit end``
``apt_base``   first ``SW_BENCH_PHASE apt_base start``      last ``SW_BENCH_PHASE apt_base end``
``apt_desktop`` first ``SW_BENCH_PHASE apt_desktop start``  last ``SW_BENCH_PHASE apt_desktop end``
``finalize``   first ``SW_BENCH_PHASE finalize start``      last ``SW_BENCH_PHASE finalize end``
``shutdown``   ``Gracefully halting virtual machine...``    ``Running post-processor: (type shell-local)``;
                                                            cloud image: ``Build '<name>' finished after ...``
``export``     ``Running post-processor: (type shell-local)`` ``Build '<name>' finished after ...``
``total``      first machine-readable line                  ``Build '<name>' finished after ...``
=============  ===========================================  ==============================================

Marker phases span every attempt of a retried provisioner (first start to
last end) when an end follows the final start in log order. ``phase_attempts``
counts the starts. ``ui_error_lines`` counts
``ui,error`` lines; Packer also prints guest stderr that way, so they do not
make a run invalid: ``packer.build`` fails only on ``Build '<name>' errored
after``, a non-zero ``error-count`` or a missing ``finished after`` line. Time between phases
(provisioner ``pause_before``, the validation provisioner) only counts in
``total``. Servers emit an ``apt_desktop`` pair around the skip message;
``apt_desktop`` is optional for servers and required for desktops, every other
phase is always required by the ``phases.complete`` check, which also fails a
``total`` that is not positive. The edition comes from the raw log: the
wrapper's ``-var ubuntu_type=`` in its ``packer build`` trace, else the
adapter's ``SW_BENCH_ADAPTER expect ubuntu_type=`` header line.

The install source comes from the raw log as well: the template named in the
wrapper's ``packer build`` trace, else the ``SW_BENCH_ADAPTER expect
install_source=`` header, else ``installer``. A cloud image build boots the
disk directly and writes the artifact without a post-processor, so it reports
``cloud_boot`` instead of ``boot`` and ``install`` and has no ``export`` phase;
those installer-only phases are optional there and ``cloud_boot`` is required.
For installer builds ``cloud_boot`` is optional. A cloud image desktop also
requires ``apt_desktop``, every guest validator result and the finalizer's
NetworkManager state check.

A cloud image run records its effective upgrade mode in the ``cloudimg.upgrade``
check: the ``SW_BENCH_ADAPTER expect cloudimg_upgrade=`` header (the
``perf_cloudimg_upgrade`` switch, else ``batch``) compared with the guest's
``SW_BENCH_CLOUDIMG_UPGRADE`` marker. It fails only when both are present and
disagree. Logs from before the header record the marker's mode, or no check when
neither is present (those builds used the former default ``unattended``).

The ``accelerator`` of a record is the wrapper's decision found in the log
(``unknown`` without one); the requested accelerator stays in the variant's
switches and in the ``accelerator`` check.
"""

from __future__ import annotations

import os
import re
import shlex
import shutil
import signal
import socket
import stat
import subprocess
import time
from collections.abc import Callable, Iterator, Mapping, Sequence
from contextlib import AbstractContextManager, contextmanager
from dataclasses import dataclass, replace
from pathlib import Path
from typing import Any

from ..adapter import (
    APT_PROXY_MODES,
    CLOUDIMG_UPGRADE_MODES,
    DEFAULT_INSTALL_SOURCE,
    INSTALL_SOURCES,
    Adapter,
    Check,
    Invocation,
    Metric,
    ParsedLog,
    Phase,
    RunContext,
    Subject,
    register_adapter,
)
from ..disk import (
    INPUT_CACHE_APT_METRIC,
    INPUT_CACHE_CLOUDIMG_METRIC,
    INPUT_CACHE_ISO_METRIC,
    allocated_bytes,
    allocated_tree_bytes,
)

REPO_ROOT = Path(__file__).resolve().parents[3]
WRAPPER = "build/packer/linux/ubuntu/linux-ubuntu-qemu.sh"
TEMPLATE = "build/packer/linux/ubuntu/linux-ubuntu-qemu.pkr.hcl"
CLOUD_TEMPLATE = "build/packer/linux/ubuntu/linux-ubuntu-qemu-cloudimg.pkr.hcl"
OUTPUT_SUBDIR = "packer-output"
MACHINE_READABLE_ENV = "DEV_ALCHEMY_PACKER_MACHINE_READABLE"
FORCE_TCG_ENV = "DEV_ALCHEMY_QEMU_FORCE_SOFTWARE_EMULATION"
TIMEOUT_ENV = "SAILWRIGHT_BENCH_PACKER_TIMEOUT_S"
DEFAULT_TIMEOUT_S = 8 * 3600
STOP_GRACE_S = 60
HEADER_PREFIX = "SW_BENCH_ADAPTER"
APT_PROXY_ENV = "PKR_VAR_perf_apt_proxy"
# The historical cloud image upgrade default used for invocations and log headers.
DEFAULT_CLOUDIMG_UPGRADE = "batch"
APT_PROXY_PORT = 3142
APT_PROXY_URL = f"http://10.0.2.2:{APT_PROXY_PORT}"
APT_CACHE_BIND_ADDRESS = "127.0.0.1"
APT_CACHE_START_TIMEOUT_S = 10
APT_CACHE_LOG = "apt-cacher-ng.log"
APT_CACHE_DIR = "apt-cacher-ng"
APT_CACHE_SUBDIR = "cache"
# apt-cacher-ng's transfer log in its LogDir, and our marker for the measured build's start.
APT_CACHE_TRANSFER_LOG = "apt-cacher.log"
APT_CACHE_MEASURED_START = "measured-start"
WARMUP_LOG = "warm-up.log"

ARCHES = ("amd64", "arm64")
UBUNTU_TYPES = ("server", "desktop")
ACCELERATORS = ("kvm", "tcg", "auto")
# Phases of an installer build in log order. A cloud image build reports
# cloud_boot in place of boot and install (CLOUD_PHASE_ORDER for a server,
# CLOUD_DESKTOP_PHASE_ORDER for a desktop).
PHASE_ORDER = ("boot", "install", "cloudinit", "apt_base", "apt_desktop", "finalize", "shutdown", "export", "total")
ALL_PHASES = (*PHASE_ORDER[:2], "cloud_boot", *PHASE_ORDER[2:])
CLOUD_PHASE_ORDER = tuple(n for n in ALL_PHASES if n not in ("boot", "install", "apt_desktop", "export"))
CLOUD_DESKTOP_PHASE_ORDER = tuple(n for n in ALL_PHASES if n not in ("boot", "install", "export"))
MARKER_PHASES = ("cloudinit", "apt_base", "apt_desktop", "finalize")
OPTIONAL_PHASES = frozenset({"apt_desktop"})
# Phases that only one install source produces; the other source may lack them.
INSTALLER_ONLY_PHASES = frozenset({"boot", "install", "export"})
CLOUD_ONLY_PHASES = frozenset({"cloud_boot"})
# Check names emitted by the cloud image section of the guest validator.
CLOUD_REQUIRED_GUEST_CHECKS = (
    "cloud_init",
    "cloud_init_disabled",
    "rootfs",
    "ssh_host_key_unit",
    "ssh_host_keys",
    "ssh_password_auth",
)
# For cloud image desktops, require the validator's common and desktop checks
# alongside the cloud-image checks and the finalizer's NetworkManager state check.
CLOUD_DESKTOP_REQUIRED_GUEST_CHECKS = (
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
# Match the installer-only environment settings rejected by the cloud wrappers.
INSTALLER_ONLY_SWITCHES = frozenset(
    {
        "perf_amd64_disk_interface",
        "perf_export_method",
        "perf_minimal_source",
        "perf_autoinstall_virtual_kernel",
        "perf_keep_installer_kernel",
        "perf_skip_optional_software",
    }
)

# Historical defaults shared by the installer and cloud image templates,
# except for perf_cloudimg_upgrade, which the installer does not declare.
# Keep these values when changing template defaults so old matrices still
# reproduce their original configuration. Empty strings and zero are
# meaningful template defaults, including for architecture-dependent options.
HISTORICAL_PERF_DEFAULTS: dict[str, str | bool | int] = {
    "perf_amd64_disk_interface": "ide",
    "perf_disk_cache": "",
    "perf_disk_discard": "",
    "perf_disk_detect_zeroes": "",
    "perf_fstrim": False,
    "perf_disk_aio": "",
    "perf_amd64_net_device": "e1000",
    "perf_amd64_tcg_cpu_model": "Skylake-Client",
    "perf_arm64_tcg_cpu_model": "max,sve=off,sme=off,pauth-impdef=on",
    "perf_tcg_thread": "multi",
    "perf_tcg_tb_size": 0,
    "perf_tcg_cpus": 0,
    "perf_arm64_machine_options": "",
    "perf_arm64_efi_code": "",
    "perf_arm64_efi_vars": "",
    "perf_export_method": "cp",
    "perf_minimal_source": False,
    "perf_autoinstall_virtual_kernel": False,
    "perf_keep_installer_kernel": False,
    "perf_skip_optional_software": False,
    "perf_disable_dhcp6": False,
    "perf_mask_apt_timers": False,
    "perf_unsafe_dpkg_io": False,
    "perf_batch_apt": False,
    "perf_cloudimg_upgrade": DEFAULT_CLOUDIMG_UPGRADE,
    "perf_apt_proxy": "",
    "perf_initramfs_lz4": False,
    "perf_validate": False,
    "perf_validate_strict": False,
}
AMD64_ONLY_SWITCHES = frozenset({
    "perf_amd64_disk_interface", "perf_amd64_net_device", "perf_amd64_tcg_cpu_model", "perf_export_method",
})
ARM64_ONLY_SWITCHES = frozenset({
    "perf_arm64_tcg_cpu_model", "perf_arm64_machine_options", "perf_arm64_efi_code", "perf_arm64_efi_vars",
})
TCG_ONLY_SWITCHES = frozenset({
    "perf_amd64_tcg_cpu_model", "perf_arm64_tcg_cpu_model", "perf_tcg_thread", "perf_tcg_tb_size", "perf_tcg_cpus",
})
FORCED_ENV = {"PKR_VAR_perf_validate": "true", MACHINE_READABLE_ENV: "1"}

# ----------------------------------------------------------------- log parsing

_MACHINE_LINE = re.compile(r"^(\d{9,}),([^,]*),([^,]+),(.*)$")
_BOOT_START = re.compile(r"Starting VM, booting from CD-ROM")
_CLOUD_BOOT_START = re.compile(r"Starting VM, booting disk image")
_BOOT_TYPING = re.compile(r"Typing the boot commands over VNC\.\.\.")
_SSH_CONNECTED = re.compile(r"Connected to SSH!")
_HALTING = re.compile(r"Gracefully halting virtual machine\.\.\.")
_POST_PROCESSOR = re.compile(r"Running post-processor:\s+\(type shell-local\)")
_BUILD_FINISHED = re.compile(r"Build '[^']+' finished after")
_BUILD_ERRORED = re.compile(r"Build '[^']+' errored after")
_MARKER = re.compile(r"(?:^|\s)SW_BENCH_PHASE ([a-z_]+) (start|end)\s*$")
_CHECK = re.compile(r"(?:^|\s)SW_BENCH_CHECK ([A-Za-z0-9_.-]+) (pass|fail)(?: (.*))?$")
_HEADER_EXPECT = re.compile(r"^" + HEADER_PREFIX + r" expect accelerator=([a-z]+)\s*$", re.MULTILINE)
_HEADER_EDITION = re.compile(r"^" + HEADER_PREFIX + r" expect ubuntu_type=([a-z]+)\s*$", re.MULTILINE)
_HEADER_APT_PROXY = re.compile(r"^" + HEADER_PREFIX + r" expect apt_proxy=(off|cold|warm)$", re.MULTILINE)
_HEADER_INSTALL_SOURCE = re.compile(r"^" + HEADER_PREFIX + r" expect install_source=([a-z]+)\s*$", re.MULTILINE)
_HEADER_CLOUDIMG_UPGRADE = re.compile(r"^" + HEADER_PREFIX + r" expect cloudimg_upgrade=([a-z]+)\s*$", re.MULTILINE)
_CLOUDIMG_UPGRADE = re.compile(r"(?:^|\s)SW_BENCH_CLOUDIMG_UPGRADE ([a-z]+)\s*$")
_TRACE_BUILD = re.compile(r"^\++ packer build\b.*$", re.MULTILINE)
_FORCE_MSG = re.compile(r"forcing software emulation|falling back to software emulation")
_KVM_MSG = re.compile(r"KVM acceleration probe succeeded")
_DETAIL_MAX = 300


@dataclass(frozen=True)
class UiEvent:
    """One decoded line of a machine-readable ``ui`` message."""

    ts: int
    kind: str  # say, message, error
    text: str


def unescape(data: str) -> str:
    """Decode Packer's machine-readable escaping of commas, newlines and carriage returns."""
    return data.replace("%!(PACKER_COMMA)", ",").replace("\\n", "\n").replace("\\r", "\r")


def machine_readable_lines(log_text: str) -> list[tuple[int, str, str, list[str]]]:
    """``(timestamp, target, type, data fields)`` of every machine-readable line; other lines are skipped."""
    out = []
    for line in log_text.splitlines():
        m = _MACHINE_LINE.match(line)
        if m:
            out.append((int(m.group(1)), m.group(2), m.group(3), m.group(4).split(",")))
    return out


def ui_events(lines: Sequence[tuple[int, str, str, list[str]]]) -> list[UiEvent]:
    events = []
    for ts, _target, kind, data in lines:
        if kind != "ui" or len(data) < 2:
            continue
        text = unescape(",".join(data[1:]))
        for part in text.split("\n"):
            events.append(UiEvent(ts, data[0], part.rstrip("\r")))
    return events


def _first(events: Sequence[UiEvent], pattern: re.Pattern[str], after: int | None = None) -> int | None:
    for e in events:
        if (after is None or e.ts >= after) and pattern.search(e.text):
            return e.ts
    return None


def _span(name: str, start: int | None, end: int | None) -> Phase | None:
    if start is None or end is None or end < start:
        return None
    return Phase(name, float(end - start))


def detect_accelerator(log_text: str) -> str | None:
    """kvm or tcg as the wrapper decided, from its ``set -x`` trace of ``packer build`` or its messages.

    The template uses KVM exactly when ``host_os`` is linux, ``host_arch``
    equals ``arch`` and ``use_hardware_acceleration`` is true.
    """
    for trace in reversed(_TRACE_BUILD.findall(log_text)):
        values = dict(re.findall(r"(?:^|\s)'?(host_os|host_arch|arch|use_hardware_acceleration)=([A-Za-z0-9_]+)", trace))
        if {"host_os", "host_arch", "arch", "use_hardware_acceleration"} <= values.keys():
            native = (
                values["host_os"] == "linux"
                and values["host_arch"] == values["arch"]
                and values["use_hardware_acceleration"] == "true"
            )
            return "kvm" if native else "tcg"
    if _FORCE_MSG.search(log_text):
        return "tcg"
    if _KVM_MSG.search(log_text):
        return "kvm"
    return None


def detect_edition(log_text: str) -> str | None:
    """server or desktop: the wrapper's ``-var ubuntu_type=`` in its ``packer build`` trace, else the adapter header."""
    for trace in reversed(_TRACE_BUILD.findall(log_text)):
        m = re.search(r"(?:^|\s)'?ubuntu_type=([a-z]+)", trace)
        if m and m.group(1) in UBUNTU_TYPES:
            return m.group(1)
    expected = _HEADER_EDITION.findall(log_text)
    return expected[-1] if expected and expected[-1] in UBUNTU_TYPES else None


def detect_install_source(log_text: str) -> str:
    """installer or cloudimg: the template in the wrapper's ``packer build`` trace, else the adapter header."""
    for trace in reversed(_TRACE_BUILD.findall(log_text)):
        if CLOUD_TEMPLATE in trace:
            return "cloudimg"
        if TEMPLATE in trace:
            return "installer"
    expected = _HEADER_INSTALL_SOURCE.findall(log_text)
    return expected[-1] if expected and expected[-1] in INSTALL_SOURCES else DEFAULT_INSTALL_SOURCE


def cloudimg_upgrade_mode(switches: Mapping[str, Any]) -> str | None:
    """The effective upgrade mode of a cloud image variant; None for installer variants."""
    if switches.get("install_source", DEFAULT_INSTALL_SOURCE) != "cloudimg":
        return None
    return switches.get("perf_cloudimg_upgrade", DEFAULT_CLOUDIMG_UPGRADE)


def _cloudimg_upgrade_check(log_text: str, events: Sequence[UiEvent]) -> Check | None:
    """The cloud image upgrade mode the adapter expected and the guest reported."""
    expected = _HEADER_CLOUDIMG_UPGRADE.findall(log_text)
    want = expected[-1] if expected else None
    seen = [m.group(1) for e in events if (m := _CLOUDIMG_UPGRADE.search(e.text))]
    got = seen[-1] if seen else None
    if want is None and got is None:
        return None
    if want is not None and got is not None and want != got:
        return Check("cloudimg.upgrade", False, f"mode={want} expected, guest reported {got}")
    if got is None:
        return Check("cloudimg.upgrade", True, f"mode={want} (no guest marker)")
    return Check("cloudimg.upgrade", True, f"mode={got}")


def _input_media_path(log_text: str) -> Path | None:
    """The local dependency passed as ``iso_url`` by either wrapper build path."""
    traces = _TRACE_BUILD.findall(log_text)
    if not traces:
        return None
    try:
        args = shlex.split(traces[-1])
    except ValueError:
        return None
    for flag, value in zip(args, args[1:]):
        if flag == "-var" and value.startswith("iso_url="):
            return REPO_ROOT / value.removeprefix("iso_url=")
    return None


def parse_log(log_text: str) -> ParsedLog:
    """Phases, checks and metrics of one raw log. Pure function of the text."""
    parsed = ParsedLog()
    lines = machine_readable_lines(log_text)
    if not lines:
        parsed.checks.append(Check("log.machine_readable", False, "no packer -machine-readable lines in the log"))
    events = ui_events(lines)

    phases: dict[str, Phase] = {}

    def add(phase: Phase | None) -> None:
        if phase is not None:
            phases[phase.name] = phase

    boot_start = _first(events, _BOOT_START)
    typing = _first(events, _BOOT_TYPING)
    ssh = _first(events, _SSH_CONNECTED, after=typing)
    add(_span("boot", boot_start, typing))
    add(_span("install", typing, ssh))
    cloud_start = _first(events, _CLOUD_BOOT_START)
    if cloud_start is not None:
        add(_span("cloud_boot", cloud_start, _first(events, _SSH_CONNECTED, after=cloud_start)))

    starts: dict[str, list[int]] = {}
    ends: dict[str, int] = {}
    checks: list[Check] = []
    for e in events:
        m = _MARKER.search(e.text)
        if m and m.group(1) in MARKER_PHASES:
            name, boundary = m.groups()
            if boundary == "start":
                starts.setdefault(name, []).append(e.ts)
                ends.pop(name, None)
            elif name in starts:
                ends[name] = e.ts
            continue
        m = _CHECK.search(e.text)
        if m:
            detail = (m.group(3) or "").strip()[:_DETAIL_MAX]
            checks.append(Check(f"guest.{m.group(1)}", m.group(2) == "pass", detail))
    for name in MARKER_PHASES:
        if name in starts:
            add(_span(name, starts[name][0], ends.get(name)))
            parsed.metrics.append(Metric("phase_attempts", len(starts[name]), "count", phase=name))

    cloud = detect_install_source(log_text) == "cloudimg"
    halting = _first(events, _HALTING)
    if cloud:
        # The guest writes the artifact disk directly; no post-processor runs.
        add(_span("shutdown", halting, _first(events, _BUILD_FINISHED, after=halting)))
    else:
        post = _first(events, _POST_PROCESSOR, after=halting)
        finished = _first(events, _BUILD_FINISHED, after=post)
        add(_span("shutdown", halting, post))
        add(_span("export", post, finished))
    add(_span("total", lines[0][0] if lines else None, _first(events, _BUILD_FINISHED)))

    problems = []
    if "total" in phases and phases["total"].duration_s <= 0:
        problems.append(f"total not positive ({phases.pop('total').duration_s:.0f} s)")
    parsed.phases = [phases[n] for n in ALL_PHASES if n in phases]

    desktop = detect_edition(log_text) == "desktop"
    optional = OPTIONAL_PHASES if not desktop else frozenset()
    optional |= INSTALLER_ONLY_PHASES if cloud else CLOUD_ONLY_PHASES
    # A non-positive total is reported once, as such, not also as missing.
    missing = [n for n in ALL_PHASES if n not in phases and n not in optional and not (n == "total" and problems)]
    if missing:
        problems.insert(0, "missing: " + ", ".join(missing))
    parsed.checks.append(Check("phases.complete", not problems, "; ".join(problems) if problems else "all required phases found"))

    # Guest stderr also arrives as ui,error (apt warnings, a retried attempt), so
    # only Packer's own build result decides: "errored after", or no "finished after".
    errored = [e.text.strip() for e in events if _BUILD_ERRORED.search(e.text)]
    error_count = sum(int(d[0]) for _ts, _t, kind, d in lines if kind == "error-count" and d and d[0].isdigit())
    if errored or error_count or _first(events, _BUILD_FINISHED) is None:
        detail = errored[0] if errored else (f"error count {error_count}" if error_count else "build did not finish")
        parsed.checks.append(Check("packer.build", False, detail[:_DETAIL_MAX]))
    else:
        parsed.checks.append(Check("packer.build", True, "build finished"))
    parsed.metrics.append(Metric("ui_error_lines", sum(1 for e in events if e.kind == "error" and e.text.strip()), "count"))

    if cloud:
        upgrade = _cloudimg_upgrade_check(log_text, events)
        if upgrade is not None:
            parsed.checks.append(upgrade)

    if checks:
        parsed.checks.extend(checks)
    else:
        parsed.checks.append(Check("guest.validate", False, "the validation provisioner reported no SW_BENCH_CHECK lines"))

    required_checks = ()
    if cloud:
        required_checks = CLOUD_REQUIRED_GUEST_CHECKS
        if desktop:
            required_checks += CLOUD_DESKTOP_REQUIRED_GUEST_CHECKS
    if checks and _HEADER_APT_PROXY.search(log_text) and "apt_proxy" not in required_checks:
        required_checks = ("apt_proxy", *required_checks)

    reported_checks = {check.name for check in checks}
    for name in required_checks:
        guest_check = f"guest.{name}"
        if guest_check not in reported_checks:
            provisioner = "finalize" if name == "nm_build_state" else "validation"
            parsed.checks.append(Check(guest_check, False, f"the {provisioner} provisioner did not report {name}"))

    expected = _HEADER_EXPECT.findall(log_text)
    if expected and expected[-1] in ("kvm", "tcg"):
        detected = detect_accelerator(log_text)
        parsed.checks.append(
            Check(
                "accelerator",
                detected == expected[-1],
                f"expected {expected[-1]}, wrapper chose {detected or 'unknown'}",
            )
        )
    return parsed


# ----------------------------------------------------------------- tool versions

Runner = Callable[[Sequence[str]], str | None]


def _run_version_command(argv: Sequence[str]) -> str | None:
    try:
        proc = subprocess.run(list(argv), capture_output=True, text=True, timeout=30, check=False)
    except (OSError, subprocess.SubprocessError):
        return None
    return proc.stdout if proc.returncode == 0 else None


def _after_version(output: str | None) -> str | None:
    if not output:
        return None
    m = re.search(r"version\s+(\S.*)$", output.splitlines()[0], re.IGNORECASE)
    return m.group(1).strip() if m else None


def collect_tool_versions(run: Runner = _run_version_command, template: str | Path | None = None) -> dict[str, str]:
    """QEMU, qemu-img, Packer and the Packer QEMU plugin versions from cheap version commands.

    The plugin version is the one Packer selects for the template:
    ``packer plugins required <template>`` lists the installed binaries that
    satisfy the template's constraint, the selected one first. Nothing is
    reported when the plugin cache holds no matching binary yet (run
    ``packer init`` on the template once before a session).
    """
    versions: dict[str, str] = {}
    for tool in ("qemu-system-x86_64", "qemu-system-aarch64", "qemu-img"):
        value = _after_version(run([tool, "--version"]))
        if value:
            versions[tool] = value
    packer = run(["packer", "version"])
    m = re.search(r"\bv?(\d+\.\d+\.\d+\S*)", packer.splitlines()[0]) if packer else None
    if m:
        versions["packer"] = "v" + m.group(1)
    template = str(template if template is not None else REPO_ROOT / TEMPLATE)
    plugins = run(["packer", "plugins", "required", template])
    found = re.findall(r"packer-plugin-qemu_(v\d+\.\d+\.\d+[^_\s]*)", plugins or "")
    if found:
        versions["packer-plugin-qemu"] = found[0]
    return versions


# ----------------------------------------------------------------- adapter


def _ubuntu_version(arch: str, install_source: str = DEFAULT_INSTALL_SOURCE) -> str | None:
    try:
        text = (REPO_ROOT / WRAPPER).read_text(encoding="utf-8")
    except OSError:
        return None
    m = re.search(rf'^UBUNTU_LIVE_SERVER_{arch.upper()}_VERSION="([^"]+)"', text, re.MULTILINE)
    if install_source != "cloudimg":
        return m.group(1) if m else None
    serial = re.search(rf'^UBUNTU_CLOUDIMG_{arch.upper()}_SERIAL="([^"]+)"', text, re.MULTILINE)
    release = ".".join(m.group(1).split(".")[:2]) if m else "unknown"
    return f"{release} cloud image {serial.group(1)}" if serial else None


def _perf_value(name: str, value: Any) -> str:
    kind = type(HISTORICAL_PERF_DEFAULTS[name])
    if kind is bool:
        if not isinstance(value, bool):
            raise ValueError(f"switch {name} must be true or false, got {value!r}")
        return "true" if value else "false"
    if kind is int:
        if isinstance(value, bool) or not isinstance(value, int) or value < 0:
            raise ValueError(f"switch {name} must be a non-negative whole number, got {value!r}")
        return str(value)
    if not isinstance(value, str):
        raise ValueError(f"switch {name} must be a string, got {value!r}")
    return value


def _whole(name: str, value: Any) -> str:
    if isinstance(value, bool) or not isinstance(value, int) or value < 1:
        raise ValueError(f"switch {name} must be a positive whole number, got {value!r}")
    return str(value)


@register_adapter
class PackerQemuUbuntu(Adapter):
    """Ubuntu QEMU image build through the Linux Packer wrapper."""

    name = "packer_qemu_ubuntu"
    study = "qemu-linux-build"

    def __init__(
        self,
        run_command: Runner | None = None,
        *,
        apt_cache: Callable[[Path], AbstractContextManager[Callable[[], None]]] | None = None,
    ) -> None:
        self._run_command = run_command or _run_version_command
        self._apt_cache = apt_cache or _apt_cache
        self._detected: str | None = None

    # ---- switches

    def translate(self, switches: Mapping[str, Any]) -> Invocation:
        self._detected = None
        arch = switches.get("arch")
        if arch not in ARCHES:
            raise ValueError(f"switch arch must be one of {', '.join(ARCHES)}, got {arch!r}")
        ubuntu_type = switches.get("ubuntu_type", "server")
        if ubuntu_type not in UBUNTU_TYPES:
            raise ValueError(f"switch ubuntu_type must be one of {', '.join(UBUNTU_TYPES)}, got {ubuntu_type!r}")
        accelerator = switches.get("accelerator", "auto")
        if accelerator not in ACCELERATORS:
            raise ValueError(f"switch accelerator must be one of {', '.join(ACCELERATORS)}, got {accelerator!r}")
        proxy_mode = switches.get("apt_proxy", "off")
        if proxy_mode not in APT_PROXY_MODES:
            raise ValueError("switch apt_proxy must be off, cold or warm")
        install_source = switches.get("install_source", DEFAULT_INSTALL_SOURCE)
        if install_source not in INSTALL_SOURCES:
            raise ValueError(f"switch install_source must be one of {', '.join(INSTALL_SOURCES)}, got {install_source!r}")
        args = ["--arch", arch, "--ubuntu-type", ubuntu_type]
        if install_source == "cloudimg":
            unsupported = sorted(INSTALLER_ONLY_SWITCHES & switches.keys())
            if unsupported:
                raise ValueError(f"switches {', '.join(unsupported)} do not apply to install_source=cloudimg")
        # Always pass the install source, the installer too (the wrapper default):
        # the build command chooses a host-dependent default, so a run names its
        # source explicitly instead of relying on any default.
        args += ["--install-source", install_source]
        if "perf_cloudimg_upgrade" in switches:
            if install_source != "cloudimg":
                raise ValueError("switch perf_cloudimg_upgrade requires install_source=cloudimg")
            mode = switches["perf_cloudimg_upgrade"]
            if mode not in CLOUDIMG_UPGRADE_MODES:
                raise ValueError(f"switch perf_cloudimg_upgrade must be one of {', '.join(CLOUDIMG_UPGRADE_MODES)}, got {mode!r}")
        env: dict[str, str] = {}
        if accelerator == "tcg":
            env[FORCE_TCG_ENV] = "1"
        for key in ("cpus", "memory"):
            if key in switches:
                args += [f"--{key}", _whole(key, switches[key])]
        perf = HISTORICAL_PERF_DEFAULTS.copy()
        if proxy_mode != "off":
            perf["perf_apt_proxy"] = APT_PROXY_URL
        for key, value in switches.items():
            if key in ("arch", "ubuntu_type", "accelerator", "cpus", "memory", "apt_proxy", "install_source"):
                continue
            if key == "perf_validate":
                raise ValueError("switch perf_validate is not allowed: benchmark runs always validate")
            if key == "perf_apt_proxy":
                raise ValueError("use the apt_proxy switch to select a benchmark proxy mode")
            if key not in HISTORICAL_PERF_DEFAULTS:
                raise ValueError(f"unknown switch {key!r}")
            perf[key] = value
        # A requested KVM run is invalid if it falls back to TCG. With auto,
        # TCG is a supported outcome and its switches must be pinned.
        omit = (ARM64_ONLY_SWITCHES if arch == "amd64" else AMD64_ONLY_SWITCHES) | {"perf_validate"}
        if accelerator == "kvm":
            omit |= TCG_ONLY_SWITCHES
        if install_source == "cloudimg":
            omit |= INSTALLER_ONLY_SWITCHES
        else:
            omit |= {"perf_cloudimg_upgrade"}
            if arch == "amd64":
                omit |= {"perf_disk_aio"}
        for key, value in perf.items():
            assignment = _perf_value(key, value)
            if key not in omit:
                env[f"PKR_VAR_{key}"] = assignment
        return Invocation(env=env, args=args)

    # ---- running

    @staticmethod
    def run_dir(ctx: RunContext) -> Path:
        """The run directory made absolute in the caller's working directory.

        The wrapper runs in the repository root, so a relative bench root would
        otherwise point it somewhere else than the core's checks and cleanup.
        """
        return Path(os.path.abspath(ctx.run_dir))

    @classmethod
    def artifact_path(cls, ctx: RunContext) -> Path:
        args = list(ctx.invocation.args)
        arch = args[args.index("--arch") + 1] if "--arch" in args else "unknown"
        ubuntu_type = args[args.index("--ubuntu-type") + 1] if "--ubuntu-type" in args else "server"
        return cls.run_dir(ctx) / f"qemu-ubuntu-{ubuntu_type}-packer-{arch}.qcow2"

    def command(self, ctx: RunContext) -> list[str]:
        run_dir = self.run_dir(ctx)
        # The amd64 shell-local export interpolates these paths inside double
        # quotes. Reject characters that the generated shell script interprets.
        if ctx.switches.get("arch") == "amd64" and any(char in str(run_dir) for char in '$`"\\'):
            raise ValueError('amd64 Packer export requires a benchmark path without $, `, " or \\')
        return [
            "bash",
            WRAPPER,
            *ctx.invocation.args,
            "--headless",
            "--build-output-dir",
            str(run_dir / OUTPUT_SUBDIR),
            "--artifact-output-path",
            str(self.artifact_path(ctx)),
        ]

    @staticmethod
    def env_changes(ctx: RunContext, base: Mapping[str, str] | None = None) -> tuple[list[str], dict[str, str]]:
        """``(removed names, assignments)`` that turn the caller's environment into the run's.

        Removed are every template ``perf_*`` variable, the force-TCG flag and
        any other inherited ``PKR_VAR_perf_*`` name, unless the run assigns it.
        Only names are taken from ``base``, never values.
        """
        base = os.environ if base is None else base
        assigned = {**FORCED_ENV, **ctx.invocation.env}
        names = {f"PKR_VAR_{n}" for n in HISTORICAL_PERF_DEFAULTS} | {FORCE_TCG_ENV}
        names |= {k for k in base if k.startswith("PKR_VAR_perf_")}
        return sorted(names - assigned.keys()), dict(sorted(assigned.items()))

    def run_env(self, ctx: RunContext, base: Mapping[str, str] | None = None) -> dict[str, str]:
        base = os.environ if base is None else base
        removed, assigned = self.env_changes(ctx, base)
        env = {k: v for k, v in base.items() if k not in removed}
        env.update(assigned)
        return env

    def _describe_build(self, ctx: RunContext, base: Mapping[str, str] | None = None) -> str:
        removed, assigned = self.env_changes(ctx, base)
        words = ["env", *(w for name in removed for w in ("-u", name)), *(f"{k}={v}" for k, v in assigned.items())]
        return f"(cd {shlex.quote(str(REPO_ROOT))} && {shlex.join(words)} {shlex.join(self.command(ctx))})"

    @staticmethod
    def _warmup_context(ctx: RunContext) -> RunContext:
        return replace(ctx, run_dir=ctx.run_dir / "warm-up", log_path=ctx.run_dir / WARMUP_LOG)

    def describe(self, ctx: RunContext, base: Mapping[str, str] | None = None) -> str:
        mode = ctx.switches.get("apt_proxy", "off")
        source = ctx.switches.get("install_source", DEFAULT_INSTALL_SOURCE)
        measured = self._describe_build(ctx, base)
        if mode == "off":
            return f"{measured} # apt_proxy=off install_source={source}"
        lines = [f"apt_proxy={mode} install_source={source}: start apt-cacher-ng with an empty cache"]
        if mode == "warm":
            lines.append(f"  warm-up (unmeasured): {self._describe_build(self._warmup_context(ctx), base)}")
        lines.extend([f"  measured: {measured}", "  stop apt-cacher-ng"])
        return "\n".join(lines)

    @contextmanager
    def prepare_run(self, ctx: RunContext) -> Iterator[None]:
        mode = ctx.switches.get("apt_proxy", "off")
        if mode == "off":
            yield
            return
        with self._apt_cache(self.run_dir(ctx)) as require_running:
            if mode == "warm":
                warmup = self._warmup_context(ctx)
                warmup.run_dir.mkdir()
                try:
                    status = self._run_build(warmup)
                    if status != 0:
                        raise RuntimeError(f"APT cache warm-up failed with exit code {status}. See {WARMUP_LOG}")
                finally:
                    shutil.rmtree(warmup.run_dir)
                require_running()
            marker = self.run_dir(ctx) / APT_CACHE_DIR / APT_CACHE_MEASURED_START
            marker.parent.mkdir(parents=True, exist_ok=True)
            marker.write_text(f"{time.time():.6f}\n", encoding="ascii")
            yield

    @staticmethod
    def _expected(ctx: RunContext) -> str:
        if ctx.invocation.env.get(FORCE_TCG_ENV) == "1":
            return "tcg"
        accelerator = ctx.switches.get("accelerator", "auto")
        return accelerator if accelerator in ("kvm", "tcg") else "auto"

    def run(self, ctx: RunContext) -> int:
        self._detected = None
        code = self._run_build(ctx)
        try:
            self._detected = detect_accelerator(ctx.log_path.read_text(encoding="utf-8", errors="replace"))
        except OSError:
            self._detected = None
        return code

    def _run_build(self, ctx: RunContext) -> int:
        timeout = int(os.environ.get(TIMEOUT_ENV) or DEFAULT_TIMEOUT_S)
        with ctx.log_path.open("a", encoding="utf-8") as fh:
            fh.write(f"{HEADER_PREFIX} expect accelerator={self._expected(ctx)}\n")
            fh.write(f"{HEADER_PREFIX} expect ubuntu_type={ctx.switches.get('ubuntu_type', 'server')}\n")
            fh.write(f"{HEADER_PREFIX} command {self._describe_build(ctx)}\n")
            fh.write(f"{HEADER_PREFIX} expect apt_proxy={ctx.switches.get('apt_proxy', 'off')}\n")
            fh.write(f"{HEADER_PREFIX} expect install_source={ctx.switches.get('install_source', DEFAULT_INSTALL_SOURCE)}\n")
            if (upgrade := cloudimg_upgrade_mode(ctx.switches)) is not None:
                fh.write(f"{HEADER_PREFIX} expect cloudimg_upgrade={upgrade}\n")
            fh.flush()
            proc = subprocess.Popen(
                self.command(ctx),
                cwd=REPO_ROOT,
                env=self.run_env(ctx),
                stdin=subprocess.DEVNULL,
                stdout=fh,
                stderr=subprocess.STDOUT,
                start_new_session=True,
            )
            try:
                code = proc.wait(timeout=timeout)
            except subprocess.TimeoutExpired:
                code = _stop(proc)
                fh.write(f"{HEADER_PREFIX} timeout after {timeout} s, process group stopped\n")
            except BaseException as exc:
                # Ctrl-C or any other unwinding: the wrapper runs in its own
                # session, so it would outlive the benchmark otherwise.
                _stop(proc)
                fh.write(f"{HEADER_PREFIX} interrupted ({type(exc).__name__}), process group stopped\n")
                raise
        return code

    def parse(self, log_text: str) -> ParsedLog:
        return parse_log(log_text)

    def post_run_checks(self, ctx: RunContext) -> list[Check]:
        path = self.artifact_path(ctx)
        ok = path.is_file() and not path.is_symlink()
        checks = [Check("artifact.exists", ok, "qcow2 image present" if ok else "qcow2 image missing")]
        if ctx.switches.get("apt_proxy", "off") in ("cold", "warm"):
            checks.append(_apt_proxy_used(self.run_dir(ctx) / APT_CACHE_DIR))
        return checks

    def artifact_size(self, ctx: RunContext) -> int | None:
        info = self._artifact_stat(ctx)
        return allocated_bytes(info) if info is not None else None

    def artifact_apparent_size(self, ctx: RunContext) -> int | None:
        info = self._artifact_stat(ctx)
        return info.st_size if info is not None else None

    def _artifact_stat(self, ctx: RunContext) -> os.stat_result | None:
        try:
            info = self.artifact_path(ctx).lstat()
        except FileNotFoundError:
            return None
        return info if stat.S_ISREG(info.st_mode) else None

    def input_cache_sizes(self, ctx: RunContext) -> dict[str, int]:
        sizes = {}
        try:
            media = _input_media_path(ctx.log_path.read_text(encoding="utf-8", errors="replace"))
            info = media.stat() if media is not None else None
        except OSError:
            info = None
        if info is not None and stat.S_ISREG(info.st_mode):
            source = ctx.switches.get("install_source", DEFAULT_INSTALL_SOURCE)
            name = INPUT_CACHE_CLOUDIMG_METRIC if source == "cloudimg" else INPUT_CACHE_ISO_METRIC
            sizes[name] = allocated_bytes(info)
        if ctx.switches.get("apt_proxy") in ("cold", "warm"):
            size = allocated_tree_bytes(self.run_dir(ctx) / APT_CACHE_DIR / APT_CACHE_SUBDIR)
            if size is not None:
                sizes[INPUT_CACHE_APT_METRIC] = size
        return sizes

    def keep_files(self, ctx: RunContext) -> tuple[str, ...]:
        mode = ctx.switches.get("apt_proxy", "off")
        if mode == "warm":
            return APT_CACHE_LOG, WARMUP_LOG
        return (APT_CACHE_LOG,) if mode == "cold" else ()

    # ---- description

    def subject(self, switches: Mapping[str, Any]) -> Subject:
        arch = switches.get("arch") if switches.get("arch") in ARCHES else "unknown"
        source = switches.get("install_source", DEFAULT_INSTALL_SOURCE)
        return Subject(
            os="ubuntu",
            arch=arch,
            os_version=_ubuntu_version(arch, source) if arch in ARCHES else None,
            edition=switches.get("ubuntu_type", "server") if switches.get("ubuntu_type", "server") in UBUNTU_TYPES else None,
            builder="packer-qemu",
        )

    def accelerator(self, switches: Mapping[str, Any]) -> str:
        """The wrapper's decision from the run's log; ``unknown`` without one (the request stays in the variant)."""
        return self._detected or "unknown"

    def tool_versions(self) -> Mapping[str, str]:
        return collect_tool_versions(self._run_command)


def _stop(proc: subprocess.Popen) -> int:
    """Give the wrapper's process group time to stop, then reap the wrapper."""
    try:
        os.killpg(proc.pid, signal.SIGTERM)
        deadline = time.monotonic() + STOP_GRACE_S
        while True:
            # Reap the wrapper as soon as possible. Its descendants can keep
            # the group alive after it exits.
            proc.poll()
            os.killpg(proc.pid, 0)
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                os.killpg(proc.pid, signal.SIGKILL)
                break
            time.sleep(min(remaining, 0.1))
    except ProcessLookupError:
        pass  # The process group has exited.
    proc.wait()
    return 124


def _apt_proxy_used(directory: Path) -> Check:
    """Did the guest fetch anything through our apt-cacher-ng during the measured build?

    Assumes the transfer log format ``<unix seconds>|<I or O>|<bytes>|<client>|<path>``:
    only the leading integer timestamp is read, every other field is ignored.
    apt-cacher-ng buffers this log; the daemon is stopped (SIGTERM, so it
    flushes) before post-run checks run. Requests before the measured build's
    start marker, such as the warm-up's, do not count. Timestamps have one-second
    resolution, which cannot mix up a warm-up that ends with shutdown and export.
    """
    name = "apt_proxy.used"
    try:
        started = int(float((directory / APT_CACHE_MEASURED_START).read_text(encoding="ascii")))
    except (OSError, ValueError):
        return Check(name, False, "no start marker for the measured build")
    try:
        text = (directory / APT_CACHE_TRANSFER_LOG).read_text(encoding="utf-8", errors="replace")
    except OSError:
        return Check(name, False, "apt-cacher-ng transfer log missing")
    count = 0
    for line in text.splitlines():
        stamp = line.split("|", 1)[0].strip()
        if stamp.isdigit() and int(stamp) >= started:
            count += 1
    if count == 0:
        return Check(name, False, "no apt-cacher-ng requests during the measured build")
    return Check(name, True, f"{count} apt-cacher-ng requests during the measured build")


@contextmanager
def _apt_cache(run_dir: Path) -> Iterator[Callable[[], None]]:
    directory = run_dir / APT_CACHE_DIR
    cache_dir = directory / APT_CACHE_SUBDIR
    cache_dir.mkdir(parents=True)
    pid_file = directory / "pid"
    command = [
        "/usr/sbin/apt-cacher-ng", "-c", "/etc/apt-cacher-ng",
        "ForeGround=1", f"BindAddress={APT_CACHE_BIND_ADDRESS}", f"Port={APT_PROXY_PORT}", "SocketPath=",
        f"CacheDir={cache_dir}", f"LogDir={directory}", f"PidFile={pid_file}",
    ]
    with (run_dir / APT_CACHE_LOG).open("w", encoding="utf-8") as log:
        proc = subprocess.Popen(
            command, stdin=subprocess.DEVNULL, stdout=log, stderr=subprocess.STDOUT, start_new_session=True,
        )

        def require_running() -> None:
            status = proc.poll()
            if status is not None:
                raise RuntimeError(f"apt-cacher-ng exited during the run with status {status}. See {APT_CACHE_LOG}")

        try:
            # Wait for our foreground daemon's PID file and a listening socket.
            deadline = time.monotonic() + APT_CACHE_START_TIMEOUT_S
            while proc.poll() is None:
                try:
                    if pid_file.read_text(encoding="ascii").strip() == str(proc.pid):
                        with socket.create_connection((APT_CACHE_BIND_ADDRESS, APT_PROXY_PORT), timeout=0.1):
                            pass
                        break
                except (FileNotFoundError, ConnectionError, TimeoutError):
                    pass
                if time.monotonic() >= deadline:
                    raise RuntimeError(f"apt-cacher-ng did not start in time. See {APT_CACHE_LOG}")
                time.sleep(0.05)
            status = proc.poll()
            if status is not None:
                raise RuntimeError(f"apt-cacher-ng exited at startup with status {status}. See {APT_CACHE_LOG}")
            yield require_running
            require_running()
        finally:
            _stop(proc)
