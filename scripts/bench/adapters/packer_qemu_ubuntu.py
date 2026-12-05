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
``perf_<name>``        ``PKR_VAR_perf_<name>``; booleans become ``true`` /
                       ``false``. Only the template's ``perf_*`` variables are
                       accepted; ``perf_validate`` is always ``true``
=====================  =========================================================

Every run also gets ``--headless``, ``--build-output-dir <run dir>/packer-output``,
``--artifact-output-path <run dir>/<image>.qcow2``,
``DEV_ALCHEMY_PACKER_MACHINE_READABLE=1`` and ``PKR_VAR_perf_validate=true``.
Inherited ``PKR_VAR_perf_*`` and ``DEV_ALCHEMY_QEMU_FORCE_SOFTWARE_EMULATION``
variables are removed so the shell environment cannot change a variant.

Phase boundaries (machine-readable timestamps, whole seconds). Each boundary
is the first matching line unless noted; a phase without both boundaries, or
whose end precedes its start, is not reported:

=============  ===========================================  ==============================================
Phase          Start                                        End
=============  ===========================================  ==============================================
``boot``       ``Starting VM, booting from CD-ROM``         ``Typing the boot commands over VNC...``
``install``    ``Typing the boot commands over VNC...``     ``Connected to SSH!``
``cloudinit``  first ``SW_BENCH_PHASE cloudinit start``     last ``SW_BENCH_PHASE cloudinit end``
``apt_base``   first ``SW_BENCH_PHASE apt_base start``      last ``SW_BENCH_PHASE apt_base end``
``apt_desktop`` first ``SW_BENCH_PHASE apt_desktop start``  last ``SW_BENCH_PHASE apt_desktop end``
``finalize``   first ``SW_BENCH_PHASE finalize start``      last ``SW_BENCH_PHASE finalize end``
``shutdown``   ``Gracefully halting virtual machine...``    ``Running post-processor: (type shell-local)``
``export``     ``Running post-processor: (type shell-local)`` ``Build '<name>' finished after ...``
``total``      first machine-readable line                  ``Build '<name>' finished after ...``
=============  ===========================================  ==============================================

Marker phases span every attempt of a retried provisioner (first start to
last end); ``phase_attempts`` counts the starts. ``ui_error_lines`` counts
``ui,error`` lines; Packer also prints guest stderr that way, so they do not
make a run invalid: ``packer.build`` fails only on ``Build '<name>' errored
after``, a non-zero ``error-count`` or a missing ``finished after`` line. Time between phases
(provisioner ``pause_before``, the validation provisioner) only counts in
``total``. Servers emit an ``apt_desktop`` pair around the skip message;
``apt_desktop`` is optional, every other phase is required by the
``phases.complete`` check.
"""

from __future__ import annotations

import os
import re
import shlex
import signal
import subprocess
from collections.abc import Callable, Mapping, Sequence
from dataclasses import dataclass
from pathlib import Path
from typing import Any

from ..adapter import Adapter, Check, Invocation, Metric, ParsedLog, Phase, RunContext, Subject, register_adapter

REPO_ROOT = Path(__file__).resolve().parents[3]
WRAPPER = "build/packer/linux/ubuntu/linux-ubuntu-qemu.sh"
TEMPLATE = "build/packer/linux/ubuntu/linux-ubuntu-qemu.pkr.hcl"
OUTPUT_SUBDIR = "packer-output"
MACHINE_READABLE_ENV = "DEV_ALCHEMY_PACKER_MACHINE_READABLE"
FORCE_TCG_ENV = "DEV_ALCHEMY_QEMU_FORCE_SOFTWARE_EMULATION"
TIMEOUT_ENV = "SAILWRIGHT_BENCH_PACKER_TIMEOUT_S"
DEFAULT_TIMEOUT_S = 8 * 3600
HEADER_PREFIX = "SW_BENCH_ADAPTER"

ARCHES = ("amd64", "arm64")
UBUNTU_TYPES = ("server", "desktop")
ACCELERATORS = ("kvm", "tcg", "auto")
PHASE_ORDER = ("boot", "install", "cloudinit", "apt_base", "apt_desktop", "finalize", "shutdown", "export", "total")
MARKER_PHASES = ("cloudinit", "apt_base", "apt_desktop", "finalize")
OPTIONAL_PHASES = frozenset({"apt_desktop"})

# The template's perf_* variables and their value kinds. A test keeps this in
# step with the template. perf_validate is forced on and not a switch.
PERF_SWITCHES: dict[str, type] = {
    "perf_amd64_disk_interface": str,
    "perf_disk_cache": str,
    "perf_disk_discard": str,
    "perf_disk_detect_zeroes": str,
    "perf_disk_aio": str,
    "perf_amd64_net_device": str,
    "perf_amd64_tcg_cpu_model": str,
    "perf_arm64_tcg_cpu_model": str,
    "perf_tcg_thread": str,
    "perf_tcg_tb_size": int,
    "perf_tcg_cpus": int,
    "perf_arm64_machine_options": str,
    "perf_arm64_efi_code": str,
    "perf_arm64_efi_vars": str,
    "perf_export_method": str,
    "perf_minimal_source": bool,
    "perf_autoinstall_virtual_kernel": bool,
    "perf_keep_installer_kernel": bool,
    "perf_skip_optional_software": bool,
    "perf_disable_dhcp6": bool,
    "perf_mask_apt_timers": bool,
    "perf_unsafe_dpkg_io": bool,
    "perf_batch_apt": bool,
    "perf_initramfs_lz4": bool,
    "perf_validate_strict": bool,
}
FORCED_ENV = {"PKR_VAR_perf_validate": "true", MACHINE_READABLE_ENV: "1"}

# ----------------------------------------------------------------- log parsing

_MACHINE_LINE = re.compile(r"^(\d{9,}),([^,]*),([^,]+),(.*)$")
_BOOT_START = re.compile(r"Starting VM, booting from CD-ROM")
_BOOT_TYPING = re.compile(r"Typing the boot commands over VNC\.\.\.")
_SSH_CONNECTED = re.compile(r"Connected to SSH!")
_HALTING = re.compile(r"Gracefully halting virtual machine\.\.\.")
_POST_PROCESSOR = re.compile(r"Running post-processor:\s+\(type shell-local\)")
_BUILD_FINISHED = re.compile(r"Build '[^']+' finished after")
_BUILD_ERRORED = re.compile(r"Build '[^']+' errored after")
_MARKER = re.compile(r"(?:^|\s)SW_BENCH_PHASE ([a-z_]+) (start|end)\s*$")
_CHECK = re.compile(r"(?:^|\s)SW_BENCH_CHECK ([A-Za-z0-9_.-]+) (pass|fail)(?: (.*))?$")
_HEADER_EXPECT = re.compile(r"^" + HEADER_PREFIX + r" expect accelerator=([a-z]+)\s*$", re.MULTILINE)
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

    starts: dict[str, list[int]] = {}
    ends: dict[str, list[int]] = {}
    checks: list[Check] = []
    for e in events:
        m = _MARKER.search(e.text)
        if m and m.group(1) in MARKER_PHASES:
            (starts if m.group(2) == "start" else ends).setdefault(m.group(1), []).append(e.ts)
            continue
        m = _CHECK.search(e.text)
        if m:
            detail = (m.group(3) or "").strip()[:_DETAIL_MAX]
            checks.append(Check(f"guest.{m.group(1)}", m.group(2) == "pass", detail))
    for name in MARKER_PHASES:
        if name in starts:
            add(_span(name, starts[name][0], ends.get(name, [None])[-1]))
            parsed.metrics.append(Metric("phase_attempts", len(starts[name]), "count", phase=name))

    halting = _first(events, _HALTING)
    post = _first(events, _POST_PROCESSOR, after=halting)
    finished = _first(events, _BUILD_FINISHED, after=post)
    add(_span("shutdown", halting, post))
    add(_span("export", post, finished))
    add(_span("total", lines[0][0] if lines else None, _first(events, _BUILD_FINISHED)))

    parsed.phases = [phases[n] for n in PHASE_ORDER if n in phases]

    missing = [n for n in PHASE_ORDER if n not in phases and n not in OPTIONAL_PHASES]
    parsed.checks.append(
        Check("phases.complete", not missing, "missing: " + ", ".join(missing) if missing else "all required phases found")
    )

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

    if checks:
        parsed.checks.extend(checks)
    else:
        parsed.checks.append(Check("guest.validate", False, "the validation provisioner reported no SW_BENCH_CHECK lines"))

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


def collect_tool_versions(run: Runner = _run_version_command) -> dict[str, str]:
    """QEMU, qemu-img, Packer and the Packer QEMU plugin versions from cheap version commands."""
    versions: dict[str, str] = {}
    for tool in ("qemu-system-x86_64", "qemu-system-aarch64", "qemu-img"):
        value = _after_version(run([tool, "--version"]))
        if value:
            versions[tool] = value
    packer = run(["packer", "version"])
    m = re.search(r"\bv?(\d+\.\d+\.\d+\S*)", packer.splitlines()[0]) if packer else None
    if m:
        versions["packer"] = "v" + m.group(1)
    plugins = run(["packer", "plugins", "installed"])
    found = sorted(set(re.findall(r"packer-plugin-qemu_(v\d+\.\d+\.\d+[^_\s]*)", plugins or "")))
    if found:
        versions["packer-plugin-qemu"] = ", ".join(found)
    return versions


# ----------------------------------------------------------------- adapter


def _ubuntu_version(arch: str) -> str | None:
    try:
        text = (REPO_ROOT / WRAPPER).read_text(encoding="utf-8")
    except OSError:
        return None
    m = re.search(rf'^UBUNTU_LIVE_SERVER_{arch.upper()}_VERSION="([^"]+)"', text, re.MULTILINE)
    return m.group(1) if m else None


def _perf_value(name: str, value: Any) -> str:
    kind = PERF_SWITCHES[name]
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

    def __init__(self, run_command: Runner | None = None) -> None:
        self._run_command = run_command or _run_version_command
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
        args = ["--arch", arch, "--ubuntu-type", ubuntu_type]
        env: dict[str, str] = {}
        if accelerator == "tcg":
            env[FORCE_TCG_ENV] = "1"
        for key in ("cpus", "memory"):
            if key in switches:
                args += [f"--{key}", _whole(key, switches[key])]
        for key, value in switches.items():
            if key in ("arch", "ubuntu_type", "accelerator", "cpus", "memory"):
                continue
            if key == "perf_validate":
                raise ValueError("switch perf_validate is not allowed: benchmark runs always validate")
            if key not in PERF_SWITCHES:
                raise ValueError(f"unknown switch {key!r}")
            env[f"PKR_VAR_{key}"] = _perf_value(key, value)
        return Invocation(env=env, args=args)

    # ---- running

    @staticmethod
    def artifact_path(ctx: RunContext) -> Path:
        args = list(ctx.invocation.args)
        arch = args[args.index("--arch") + 1] if "--arch" in args else "unknown"
        ubuntu_type = args[args.index("--ubuntu-type") + 1] if "--ubuntu-type" in args else "server"
        return ctx.run_dir / f"qemu-ubuntu-{ubuntu_type}-packer-{arch}.qcow2"

    def command(self, ctx: RunContext) -> list[str]:
        return [
            "bash",
            WRAPPER,
            *ctx.invocation.args,
            "--headless",
            "--build-output-dir",
            str(ctx.run_dir / OUTPUT_SUBDIR),
            "--artifact-output-path",
            str(self.artifact_path(ctx)),
        ]

    def run_env(self, ctx: RunContext, base: Mapping[str, str] | None = None) -> dict[str, str]:
        base = os.environ if base is None else base
        env = {k: v for k, v in base.items() if not k.startswith("PKR_VAR_perf_") and k != FORCE_TCG_ENV}
        env.update(FORCED_ENV)
        env.update(ctx.invocation.env)
        return env

    def describe(self, ctx: RunContext) -> str:
        added = {**FORCED_ENV, **ctx.invocation.env}
        env = " ".join(f"{k}={shlex.quote(v)}" for k, v in sorted(added.items()))
        return f"(cd {shlex.quote(str(REPO_ROOT))} && {env} {shlex.join(self.command(ctx))})"

    @staticmethod
    def _expected(ctx: RunContext) -> str:
        if ctx.invocation.env.get(FORCE_TCG_ENV) == "1":
            return "tcg"
        accelerator = ctx.switches.get("accelerator", "auto")
        return accelerator if accelerator in ("kvm", "tcg") else "auto"

    def run(self, ctx: RunContext) -> int:
        self._detected = None
        timeout = int(os.environ.get(TIMEOUT_ENV) or DEFAULT_TIMEOUT_S)
        with ctx.log_path.open("a", encoding="utf-8") as fh:
            fh.write(f"{HEADER_PREFIX} expect accelerator={self._expected(ctx)}\n")
            fh.write(f"{HEADER_PREFIX} command {self.describe(ctx)}\n")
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
        try:
            self._detected = detect_accelerator(ctx.log_path.read_text(encoding="utf-8", errors="replace"))
        except OSError:
            self._detected = None
        return code

    def parse(self, log_text: str) -> ParsedLog:
        return parse_log(log_text)

    def post_run_checks(self, ctx: RunContext) -> list[Check]:
        path = self.artifact_path(ctx)
        ok = path.is_file() and not path.is_symlink()
        return [Check("artifact.exists", ok, "qcow2 image present" if ok else "qcow2 image missing")]

    def artifact_size(self, ctx: RunContext) -> int | None:
        """Allocated size (``st_blocks * 512``, like ``du``), not the apparent qcow2 size."""
        path = self.artifact_path(ctx)
        if not path.is_file() or path.is_symlink():
            return None
        st = path.stat()
        blocks = getattr(st, "st_blocks", None)
        return blocks * 512 if blocks is not None else st.st_size

    # ---- description

    def subject(self, switches: Mapping[str, Any]) -> Subject:
        arch = switches.get("arch") if switches.get("arch") in ARCHES else "unknown"
        return Subject(
            os="ubuntu",
            arch=arch,
            os_version=_ubuntu_version(arch) if arch in ARCHES else None,
            edition=switches.get("ubuntu_type", "server") if switches.get("ubuntu_type", "server") in UBUNTU_TYPES else None,
            builder="packer-qemu",
        )

    def accelerator(self, switches: Mapping[str, Any]) -> str:
        if self._detected:
            return self._detected
        requested = switches.get("accelerator")
        return requested if requested in ("kvm", "tcg") else "unknown"

    def tool_versions(self) -> Mapping[str, str]:
        return collect_tool_versions(self._run_command)


def _stop(proc: subprocess.Popen) -> int:
    """Terminate the wrapper's process group, then kill it if it does not exit within a minute."""
    for sig, wait in ((signal.SIGTERM, 60), (signal.SIGKILL, 30)):
        try:
            os.killpg(proc.pid, sig)
        except (ProcessLookupError, PermissionError):
            break
        try:
            proc.wait(timeout=wait)
            break
        except subprocess.TimeoutExpired:
            continue
    return 124
