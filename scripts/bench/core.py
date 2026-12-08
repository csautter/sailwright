"""Benchmark core: matrix loading, run order, run execution, results and reparse.

The core is study agnostic. It never interprets log content: phases, checks
and metrics come from the adapter. Identifier fields (ids, names, dict keys)
are validated against strict patterns; free-text fields are sanitized
centrally. Every result line is validated against
``schema/result.schema.json`` before it is written.

The core sets no time limit on a run: adapters own their timeouts.
"""

from __future__ import annotations

import hashlib
import json
import math
import os
import random
import re
import secrets
import shutil
import subprocess
import threading
import time
import traceback
from collections.abc import Callable, Iterable, Mapping, Sequence
from dataclasses import dataclass, field
from datetime import datetime, timezone
from pathlib import Path
from typing import Any, TypeVar

from .adapter import (
    APT_PROXY_MODES,
    CLOUDIMG_UPGRADE_MODES,
    DEFAULT_INSTALL_SOURCE,
    INSTALL_SOURCES,
    Adapter,
    AdapterError,
    Check,
    Invocation,
    Metric,
    ParsedLog,
    Phase,
    RunContext,
    Subject,
    resolve_adapter,
)
from .disk import allocated_tree_bytes
from .hostinfo import HostInfo, detect_environment, detect_host
from .sanitize import Sanitizer
from .schema import validate_result

SCHEMA_VERSION = 1
BENCH_DIR_ENV = "SAILWRIGHT_BENCH_DIR"
RESULTS_FILE = "results.jsonl"
SESSION_FILE = "session.json"
RUNS_DIR = "runs"
NAME_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,95}$")
TOOL_NAME_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._+-]{0,95}$")
TOKEN_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$")
RECORD_NAME_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$")
UNIT_RE = re.compile(r"^\S{1,64}$")
STUDY_RE = re.compile(r"^[a-z0-9][a-z0-9-]*$")
ACCELERATOR_RE = re.compile(r"^[a-z0-9][a-z0-9_-]*$")
REPO_ROOT = Path(__file__).resolve().parents[2]

PHASE_METRIC = "phase_duration"
WALL_METRIC = "wall_time"
ARTIFACT_METRIC = "artifact_size"
ARTIFACT_APPARENT_METRIC = "artifact_apparent_size"
RUN_DIR_PEAK_METRIC = "run_dir_peak_bytes"
RUN_DIR_SAMPLE_INTERVAL_S = 10.0
RUN_DIR_SAMPLE_JOIN_TIMEOUT_S = 1.0
EXIT_CHECK = "exit_code"

T = TypeVar("T")


class BenchError(Exception):
    """Invalid input or an unrecoverable harness problem."""


class ResultsDecodeError(BenchError):
    """A ``results.jsonl`` line is not JSON. Carries the file's line number, never any of its content."""

    def __init__(self, filename: str, lineno: int) -> None:
        super().__init__(f"{filename} line {lineno} is not JSON")
        self.lineno = lineno


@dataclass(frozen=True)
class Variant:
    name: str
    switches: Mapping[str, Any]

    @property
    def apt_proxy(self) -> str:
        mode = self.switches.get("apt_proxy", "off")
        return mode if mode in APT_PROXY_MODES else "off"

    @property
    def install_source(self) -> str:
        source = self.switches.get("install_source", DEFAULT_INSTALL_SOURCE)
        return source if source in INSTALL_SOURCES else DEFAULT_INSTALL_SOURCE


def record_install_source(record: Mapping[str, Any]) -> str:
    """The install source of a result line; older lines without the field were installer builds."""
    source = record.get("install_source", DEFAULT_INSTALL_SOURCE)
    return source if source in INSTALL_SOURCES else DEFAULT_INSTALL_SOURCE


@dataclass(frozen=True)
class Matrix:
    variants: tuple[Variant, ...]
    adapter: str | None = None
    study: str | None = None


@dataclass
class SessionSummary:
    session_id: str
    session_dir: Path
    results_path: Path
    seed: int
    total: int = 0
    invalid: int = 0
    failed_runs: list[str] = field(default_factory=list)


@dataclass
class ReparseSummary:
    results_path: Path
    backup_path: Path
    rebuilt: int = 0
    kept: int = 0
    notes: list[str] = field(default_factory=list)


# --------------------------------------------------------------------------- helpers


def utc_now() -> str:
    return datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def default_bench_dir(environ: Mapping[str, str] | None = None) -> Path:
    """$SAILWRIGHT_BENCH_DIR, else a per-user cache directory."""
    environ = os.environ if environ is None else environ
    if environ.get(BENCH_DIR_ENV):
        return Path(environ[BENCH_DIR_ENV]).expanduser()
    if os.name == "nt" and environ.get("LOCALAPPDATA"):
        return Path(environ["LOCALAPPDATA"]) / "sailwright" / "bench"
    if environ.get("XDG_CACHE_HOME"):
        return Path(environ["XDG_CACHE_HOME"]) / "sailwright" / "bench"
    return Path.home() / ".cache" / "sailwright" / "bench"


def git_commit(repo: Path = REPO_ROOT) -> str:
    try:
        out = subprocess.run(
            ["git", "-C", str(repo), "rev-parse", "HEAD"], capture_output=True, text=True, timeout=10, check=False
        ).stdout.strip()
    except (OSError, subprocess.SubprocessError):
        return "unknown"
    return out if re.fullmatch(r"[0-9a-f]{7,64}", out) else "unknown"


def canonical_json(value: Any) -> str:
    return json.dumps(value, sort_keys=True, separators=(",", ":"), ensure_ascii=False)


def variant_hash(switches: Mapping[str, Any]) -> str:
    return "sha256:" + hashlib.sha256(canonical_json(dict(switches)).encode("utf-8")).hexdigest()


def _check_finite(value: Any, where: str) -> None:
    if isinstance(value, float) and not math.isfinite(value):
        raise BenchError(f"{where}: non-finite number {value!r} is not allowed")
    if isinstance(value, dict):
        for k, v in value.items():
            _check_finite(v, f"{where}.{k}")
    elif isinstance(value, list):
        for i, v in enumerate(value):
            _check_finite(v, f"{where}[{i}]")


def _reject_constant(name: str) -> Any:
    raise BenchError(f"matrix contains the non-finite number {name}")


def parse_matrix(data: Any) -> Matrix:
    """Accept ``{"adapter"?, "study"?, "variants": [...]}`` or a bare list of variants."""
    if isinstance(data, list):
        data = {"variants": data}
    if not isinstance(data, dict):
        raise BenchError("matrix must be a JSON object or a list of variants")
    unknown = set(data) - {"adapter", "study", "variants", "description"}
    if unknown:
        raise BenchError(f"unknown matrix keys: {sorted(unknown)}")
    adapter = data.get("adapter")
    study = data.get("study")
    if adapter is not None and not isinstance(adapter, str):
        raise BenchError("matrix 'adapter' must be a string")
    if study is not None and (not isinstance(study, str) or not STUDY_RE.match(study)):
        raise BenchError(f"matrix 'study' must match {STUDY_RE.pattern}")
    raw_variants = data.get("variants")
    if not isinstance(raw_variants, list) or not raw_variants:
        raise BenchError("matrix needs a non-empty 'variants' list")
    variants: list[Variant] = []
    seen: set[str] = set()
    for i, item in enumerate(raw_variants):
        if not isinstance(item, dict):
            raise BenchError(f"variant {i} must be an object")
        name = item.get("name")
        switches = item.get("switches", {})
        if not isinstance(name, str) or not NAME_RE.match(name):
            raise BenchError(f"variant {i}: 'name' must match {NAME_RE.pattern}")
        if name in seen:
            raise BenchError(f"duplicate variant name {name!r}")
        if not isinstance(switches, dict):
            raise BenchError(f"variant {name!r}: 'switches' must be an object")
        for key in switches:
            if not isinstance(key, str) or not NAME_RE.match(key):
                raise BenchError(f"variant {name!r}: switch name {key!r} must match {NAME_RE.pattern}")
        _check_finite(switches, f"variant {name!r} switches")
        extra = set(item) - {"name", "switches", "description"}
        if extra:
            raise BenchError(f"variant {name!r}: unknown keys {sorted(extra)}")
        seen.add(name)
        variants.append(Variant(name=name, switches=switches))
    return Matrix(variants=tuple(variants), adapter=adapter, study=study)


def load_matrix(path: Path) -> Matrix:
    try:
        data = json.loads(Path(path).read_text(encoding="utf-8"), parse_constant=_reject_constant)
    except (OSError, json.JSONDecodeError) as exc:
        raise BenchError(f"cannot read matrix: {exc}") from exc
    return parse_matrix(data)


def plan_order(variants: Sequence[Variant], reps: int, seed: int) -> list[tuple[Variant, int]]:
    """Randomized, interleaved order: each round runs every variant once, shuffled.

    The same seed always yields the same order. A round never starts with the
    variant that ended the previous round, so no variant runs twice in a row.
    """
    if reps < 1:
        raise BenchError("--reps must be at least 1")
    rng = random.Random(seed)
    order: list[tuple[Variant, int]] = []
    for rep in range(1, reps + 1):
        batch = list(variants)
        rng.shuffle(batch)
        if order and len(batch) > 1 and batch[0].name == order[-1][0].name:
            j = rng.randrange(1, len(batch))
            batch[0], batch[j] = batch[j], batch[0]
        order.extend((v, rep) for v in batch)
    return order


def cleanup_run_dir(run_dir: Path, keep: Iterable[str]) -> list[str]:
    """Delete everything in ``run_dir`` except the given relative paths.

    Symlinks are removed, never followed. A kept directory is kept whole.
    Returns the relative paths that were removed. A keep path that escapes the
    run directory (or lies on another drive) is ignored, and a kept path that
    is a symlink is removed like any other file; everything else is still
    cleaned up, then ``AdapterError`` names the rejected paths.
    """
    root = os.path.abspath(run_dir)
    keep_abs: set[str] = set()
    rejected: list[str] = []
    for rel in keep:
        candidate = os.path.normpath(os.path.join(root, rel))
        try:
            inside = os.path.commonpath([root, candidate]) == root and candidate != root
        except ValueError:  # another drive on Windows, or mixed absolute/relative
            inside = False
        if not inside or os.path.islink(candidate):
            rejected.append(str(rel))
            continue
        keep_abs.add(candidate)
    removed: list[str] = []

    def prune(path: str) -> bool:
        if path in keep_abs:
            return True
        if os.path.isdir(path) and not os.path.islink(path):
            kept = False
            for name in sorted(os.listdir(path)):
                kept = prune(os.path.join(path, name)) or kept
            if not kept:
                os.rmdir(path)
                removed.append(os.path.relpath(path, root))
            return kept
        os.unlink(path)
        removed.append(os.path.relpath(path, root))
        return False

    for name in sorted(os.listdir(root)):
        prune(os.path.join(root, name))
    if rejected:
        raise AdapterError(f"keep paths escape the run directory or are symlinks and were not kept: {rejected!r}")
    return removed


def _identifier(value: Any, pattern: re.Pattern[str], what: str) -> str:
    if not isinstance(value, str) or not pattern.match(value):
        raise AdapterError(f"{what} must match {pattern.pattern}, got {value!r}")
    return value


def _metric(m: Any, source: str) -> dict[str, Any]:
    if not isinstance(m, Metric):
        raise AdapterError(f"expected Metric, got {type(m).__name__}")
    name = _identifier(m.name, RECORD_NAME_RE, "metric name")
    if isinstance(m.value, bool) or not isinstance(m.value, (int, float)) or not math.isfinite(m.value):
        raise AdapterError(f"metric {name!r} needs a finite number, got {m.value!r}")
    out: dict[str, Any] = {"name": name, "value": m.value, "unit": _identifier(m.unit, UNIT_RE, f"metric {name!r} unit")}
    if m.phase is not None:
        out["phase"] = _identifier(m.phase, RECORD_NAME_RE, f"metric {name!r} phase")
    out["source"] = source
    return out


def _check(c: Any, source: str) -> dict[str, Any]:
    if not isinstance(c, Check) or not isinstance(c.passed, bool):
        raise AdapterError(f"expected Check with a boolean 'passed', got {c!r}")
    name = _identifier(c.name, RECORD_NAME_RE, "check name")
    return {"name": name, "passed": c.passed, "detail": str(c.detail), "source": source}


def _convert_each(
    items: Iterable[Any], convert: Callable[[Any], dict[str, Any]], error_check: str, source: str
) -> tuple[list[dict[str, Any]], list[dict[str, Any]]]:
    """Convert items one by one; a malformed item becomes a failed check, the rest survive."""
    good: list[dict[str, Any]] = []
    errors: list[dict[str, Any]] = []
    for item in items:
        try:
            good.append(convert(item))
        except Exception as exc:  # noqa: BLE001 - one bad item costs that item only
            errors.append({"name": error_check, "passed": False, "detail": _exc_detail(exc), "source": source})
    return good, errors


def _phase_metric(phase: Any) -> dict[str, Any]:
    if not isinstance(phase, Phase):
        raise AdapterError(f"expected Phase, got {type(phase).__name__}")
    return _metric(Metric(PHASE_METRIC, phase.duration_s, "s", phase=phase.name), "log")


def parsed_to_records(parsed: Any) -> tuple[list[dict[str, Any]], list[dict[str, Any]]]:
    """Convert an adapter's ParsedLog into result metrics and checks (source ``log``).

    A malformed phase, metric or check is dropped and reported as a failed
    ``adapter_error.parse`` check; the other records are kept.
    """
    if not isinstance(parsed, ParsedLog):
        raise AdapterError(f"parse() must return ParsedLog, got {type(parsed).__name__}")
    stage = "adapter_error.parse"
    phases, phase_errors = _convert_each(parsed.phases, _phase_metric, stage, "log")
    metrics, metric_errors = _convert_each(parsed.metrics, lambda m: _metric(m, "log"), stage, "log")
    checks, check_errors = _convert_each(parsed.checks, lambda c: _check(c, "log"), stage, "log")
    return phases + metrics, checks + phase_errors + metric_errors + check_errors


def _subject(s: Any) -> dict[str, str]:
    if not isinstance(s, Subject):
        raise AdapterError(f"subject() must return Subject, got {type(s).__name__}")
    out = {
        "os": _identifier(s.os, TOKEN_RE, "subject os"),
        "arch": _identifier(s.arch, TOKEN_RE, "subject arch"),
    }
    for key in ("os_version", "edition"):
        value = getattr(s, key)
        if value is not None:
            out[key] = str(value)
    for key in ("builder", "backend"):
        value = getattr(s, key)
        if value is not None:
            out[key] = _identifier(value, TOKEN_RE, f"subject {key}")
    return out


SUBJECT_FREE_TEXT = ("os_version", "edition")
HOST_FREE_TEXT = ("cpu_model", "os", "os_release")
# The fixed detail shapes of the cloudimg.upgrade check. Mode words that are
# all in CLOUDIMG_UPGRADE_MODES are identifiers, not log text: a user or host
# named ``batch`` must not turn ``mode=batch`` into ``mode=<user>``.
_UPGRADE_CHECK = "cloudimg.upgrade"
_UPGRADE_DETAIL = re.compile(r"mode=([a-z]+)(?: \(no guest marker\)| expected, guest reported ([a-z]+))?")


def _is_upgrade_mode_detail(check: Mapping[str, Any]) -> bool:
    """True for a cloudimg.upgrade detail in its fixed shape whose mode words are all supported modes."""
    if check.get("name") != _UPGRADE_CHECK or not isinstance(check.get("detail"), str):
        return False
    m = _UPGRADE_DETAIL.fullmatch(check["detail"])
    return m is not None and all(w in CLOUDIMG_UPGRADE_MODES for w in m.groups() if w is not None)


def _sanitize_check(check: dict[str, Any], sanitizer: Sanitizer) -> dict[str, Any]:
    if _is_upgrade_mode_detail(check):
        return dict(check)
    return {**check, "detail": sanitizer.sanitize(check["detail"])}


def sanitize_record(record: dict[str, Any], sanitizer: Sanitizer) -> dict[str, Any]:
    """Return a copy with every free-text field sanitized and identifiers left as they are.

    Free text: subject ``os_version``/``edition``, host CPU model, OS and
    release, tool version values, switch values and check details. A
    ``cloudimg.upgrade`` detail in its fixed ``mode=<mode>`` shape with only
    supported mode words is kept as it is. Ids,
    names, units and dict keys are identifiers: the schema validates them.
    The subject descriptors come from the adapter, not from log content, so
    they get path/address redaction but no host/user name replacement: a user
    named ``debian`` must not turn ``Debian 12`` into ``<user> 12``.
    """
    out = dict(record)
    out["subject"] = {
        k: sanitizer.sanitize(v, names=False) if k in SUBJECT_FREE_TEXT else v for k, v in record["subject"].items()
    }
    host = dict(record["host"])
    for key in HOST_FREE_TEXT:
        host[key] = sanitizer.sanitize(host[key])
    host["tool_versions"] = {k: sanitizer.sanitize(v) for k, v in record["host"]["tool_versions"].items()}
    out["host"] = host
    variant = dict(record["variant"])
    variant["switches"] = {
        k: v
        if (
            (k == "apt_proxy" and v in APT_PROXY_MODES)
            or (k == "install_source" and v in INSTALL_SOURCES)
            or (k == "perf_cloudimg_upgrade" and v in CLOUDIMG_UPGRADE_MODES)
        )
        else sanitizer.sanitize(v)
        for k, v in record["variant"]["switches"].items()
    }
    out["variant"] = variant
    validity_ = dict(record["validity"])
    validity_["checks"] = [_sanitize_check(c, sanitizer) for c in record["validity"]["checks"]]
    out["validity"] = validity_
    return out


def validity(checks: list[dict[str, Any]]) -> dict[str, Any]:
    failed = [c["name"] for c in checks if not c["passed"]]
    return {"valid": not failed, "failed_checks": failed, "checks": checks}


def _read_log(path: Path) -> str:
    return path.read_text(encoding="utf-8", errors="replace")


def _append_log(path: Path, text: str) -> None:
    try:
        with path.open("a", encoding="utf-8") as fh:
            fh.write(text if text.endswith("\n") else text + "\n")
    except OSError:
        pass


# --------------------------------------------------------------------------- runner


class _RunDirSampler:
    """Sample once before the build, periodically during it, and again on exit."""

    def __init__(self, path: Path, interval_s: float) -> None:
        self.path = path
        self.interval_s = interval_s
        self.peak = 0
        self._stop = threading.Event()
        self._thread = threading.Thread(target=self._sample_until_stopped, name="bench-disk-sampler", daemon=True)

    def _sample(self) -> None:
        self.peak = max(self.peak, allocated_tree_bytes(self.path) or 0)

    def _sample_until_stopped(self) -> None:
        while not self._stop.wait(self.interval_s):
            self._sample()
        self._sample()

    def __enter__(self) -> None:
        self._sample()
        self._thread.start()

    def __exit__(self, *exc: object) -> None:
        self._stop.set()
        self._thread.join(timeout=RUN_DIR_SAMPLE_JOIN_TIMEOUT_S)


class Runner:
    """Executes a matrix with one adapter and appends sanitized, validated result lines."""

    def __init__(
        self,
        adapter_cls: type[Adapter],
        bench_dir: Path,
        *,
        sanitizer: Sanitizer | None = None,
        host: HostInfo | None = None,
        environment: str | None = None,
        commit: str | None = None,
        cleanup: bool = True,
        log: Callable[[str], None] | None = None,
        disk_sample_interval_s: float = RUN_DIR_SAMPLE_INTERVAL_S,
    ) -> None:
        if not math.isfinite(disk_sample_interval_s) or not 0 < disk_sample_interval_s <= threading.TIMEOUT_MAX:
            raise BenchError("disk sample interval must be a positive finite duration supported by threading")
        self.adapter_cls = adapter_cls
        self.adapter = adapter_cls()
        self.bench_dir = Path(bench_dir)
        self.sanitizer = sanitizer or Sanitizer.for_local_host()
        self.host = host or detect_host()
        self.environment = environment or detect_environment()
        self.commit = commit or git_commit()
        self.cleanup = cleanup
        self.log = log or (lambda _msg: None)
        self.disk_sample_interval_s = disk_sample_interval_s

    def run(self, matrix: Matrix, reps: int, seed: int | None = None, study: str | None = None) -> SessionSummary:
        if seed is None:
            seed = secrets.randbelow(2**32)
        if seed < 0:
            raise BenchError("--seed must be non-negative")
        study = study or matrix.study or self.adapter_cls.study
        if not STUDY_RE.match(study):
            raise BenchError(f"study must match {STUDY_RE.pattern}: {study!r}")
        order = plan_order(matrix.variants, reps, seed)

        session_id = datetime.now(timezone.utc).strftime("%Y%m%dT%H%M%SZ") + "-" + secrets.token_hex(3)
        session_dir = self.bench_dir / session_id
        (session_dir / RUNS_DIR).mkdir(parents=True, exist_ok=False)
        results_path = session_dir / RESULTS_FILE
        results_path.touch()
        session_meta = {
            "schema_version": SCHEMA_VERSION,
            "session_id": session_id,
            "created": utc_now(),
            "adapter": self.adapter_cls.name,
            "study": study,
            "seed": seed,
            "reps": reps,
            "variants": [{"name": v.name, "switches": v.switches} for v in matrix.variants],
            "order": [[v.name, rep] for v, rep in order],
        }
        (session_dir / SESSION_FILE).write_text(json.dumps(session_meta, indent=2) + "\n", encoding="utf-8")

        session_checks: list[dict[str, Any]] = []
        tool_versions: dict[str, str] = {}
        try:
            raw_versions = dict(self.adapter.tool_versions())
        except Exception as exc:  # noqa: BLE001 - adapter failures must not abort the session
            raw_versions = {}
            session_checks.append(
                {"name": "adapter_error.tool_versions", "passed": False, "detail": _exc_detail(exc), "source": "core"}
            )
        for key, value in raw_versions.items():
            if isinstance(key, str) and TOOL_NAME_RE.match(key):
                tool_versions[key] = str(value)
            else:
                session_checks.append(
                    {
                        "name": "adapter_error.tool_versions",
                        "passed": False,
                        "detail": f"tool name must match {TOOL_NAME_RE.pattern}; entry dropped",
                        "source": "core",
                    }
                )

        summary = SessionSummary(session_id=session_id, session_dir=session_dir, results_path=results_path, seed=seed)
        common = {
            "session_id": session_id,
            "study": study,
            "seed": seed,
            "n_reps": reps,
            "tool_versions": tool_versions,
            "session_checks": session_checks,
        }
        for index, (variant, rep) in enumerate(order):
            run_id = f"{index + 1:04d}-{variant.name}-r{rep}"
            try:
                record = self._execute(session_dir, run_id, index, variant, rep, common)
            except Exception as exc:  # noqa: BLE001 - one broken run never aborts the matrix
                record = self._safe_fallback(run_id, index, variant, rep, common, exc)
            if record is not None:
                with results_path.open("a", encoding="utf-8") as fh:
                    fh.write(json.dumps(record, sort_keys=False, ensure_ascii=False) + "\n")
            summary.total += 1
            valid = record is not None and record["validity"]["valid"]
            if not valid:
                summary.invalid += 1
                summary.failed_runs.append(run_id)
            if record is None:
                state = "INVALID, no result line written"
            else:
                state = "valid" if valid else "INVALID " + ",".join(record["validity"]["failed_checks"])
            self.log(f"[{index + 1}/{len(order)}] {variant.name} rep {rep}: {state}")
        return summary

    def _execute(
        self, session_dir: Path, run_id: str, index: int, variant: Variant, rep: int, common: dict[str, Any]
    ) -> dict[str, Any]:
        adapter = self.adapter
        run_dir = session_dir / RUNS_DIR / run_id
        run_dir.mkdir(parents=True, exist_ok=False)
        log_name = f"{run_id}.log"
        log_path = run_dir / log_name
        log_path.touch()
        checks: list[dict[str, Any]] = list(common["session_checks"])
        metrics: list[dict[str, Any]] = []

        def guard(stage: str, fn: Callable[[], T], default: T, source: str = "core") -> T:
            try:
                return fn()
            except Exception as exc:  # noqa: BLE001 - recorded as a failed check
                checks.append(
                    {"name": f"adapter_error.{stage}", "passed": False, "detail": _exc_detail(exc), "source": source}
                )
                _append_log(log_path, f"bench core: adapter error in {stage}:\n{traceback.format_exc()}")
                return default

        timestamp = utc_now()
        invocation = guard("translate", lambda: _invocation(adapter.translate(variant.switches)), None)
        ctx = RunContext(
            run_id=run_id,
            run_dir=run_dir,
            log_path=log_path,
            variant=variant.name,
            switches=variant.switches,
            repetition=rep,
            invocation=invocation or Invocation(),
        )
        exit_code: int | None = None
        if invocation is not None:
            def execute() -> int:
                nonlocal timestamp
                with adapter.prepare_run(ctx):
                    sampler = _RunDirSampler(run_dir, self.disk_sample_interval_s)
                    try:
                        with sampler:
                            timestamp = utc_now()
                            started = time.monotonic()
                            try:
                                return _exit_code(adapter.run(ctx))
                            finally:
                                elapsed = round(time.monotonic() - started, 6)
                                metrics.append(_metric(Metric(WALL_METRIC, elapsed, "s"), "core"))
                    finally:
                        metrics.append(_metric(Metric(RUN_DIR_PEAK_METRIC, sampler.peak, "bytes"), "core"))

            exit_code = guard("run", execute, None)
        checks.append(
            {
                "name": EXIT_CHECK,
                "passed": exit_code == 0,
                "detail": "no exit code" if exit_code is None else f"exit code {exit_code}",
                "source": "core",
            }
        )

        # A parser crash is log-derived (source "log"): reparse with a fixed parser replaces it.
        log_metrics, log_checks = guard(
            "parse", lambda: parsed_to_records(adapter.parse(_read_log(log_path))), ([], []), source="log"
        )
        metrics.extend(log_metrics)
        checks.extend(log_checks)
        run_checks, run_check_errors = guard(
            "post_run_checks",
            lambda: _convert_each(adapter.post_run_checks(ctx), lambda c: _check(c, "run"), "adapter_error.post_run_checks", "core"),
            ([], []),
        )
        checks.extend(run_checks)
        checks.extend(run_check_errors)
        for name, measure in (
            (ARTIFACT_METRIC, adapter.artifact_size),
            (ARTIFACT_APPARENT_METRIC, adapter.artifact_apparent_size),
        ):
            size = guard(name, lambda: measure(ctx), None)
            if size is not None:
                metric = guard(name, lambda: _metric(Metric(name, size, "bytes"), "run"), None)
                if metric is not None:
                    metrics.append(metric)
        cache_metrics, cache_errors = guard(
            "input_cache_sizes",
            lambda: _convert_each(
                adapter.input_cache_sizes(ctx).items(),
                lambda item: _metric(Metric(item[0], item[1], "bytes"), "run"),
                "adapter_error.input_cache_sizes",
                "core",
            ),
            ([], []),
        )
        metrics.extend(cache_metrics)
        checks.extend(cache_errors)
        subject = guard("subject", lambda: _subject(adapter.subject(variant.switches)), {"os": "unknown", "arch": "unknown"})
        accelerator = guard("accelerator", lambda: _accelerator(adapter.accelerator(variant.switches)), "unknown")

        # Cleanup runs after every validity check: keep the raw log plus declared files.
        if self.cleanup:
            keep = guard("keep_files", lambda: [str(p) for p in adapter.keep_files(ctx)], [])
            guard("cleanup", lambda: cleanup_run_dir(run_dir, [log_name, *keep]), [])

        record = self._record(
            run_id=run_id,
            timestamp=timestamp,
            index=index,
            variant=variant,
            rep=rep,
            common=common,
            subject=subject,
            accelerator=accelerator,
            exit_code=exit_code,
            raw_log=log_name,
            metrics=metrics,
            checks=checks,
        )
        return self._finish(record)

    def _record(self, *, run_id, timestamp, index, variant, rep, common, subject, accelerator, exit_code, raw_log, metrics, checks):
        host = self.host
        return {
            "schema_version": SCHEMA_VERSION,
            "run_id": run_id,
            "session_id": common["session_id"],
            "timestamp": timestamp,
            "adapter": self.adapter_cls.name,
            "study": common["study"],
            "subject": subject,
            "host": {
                "label": host.label,
                "cpu_model": host.cpu_model,
                "cpu_cores": host.cpu_cores,
                "ram_bytes": host.ram_bytes,
                "os": host.os,
                "os_release": host.os_release,
                "tool_versions": dict(common["tool_versions"]),
            },
            "environment": self.environment,
            "accelerator": accelerator,
            "apt_proxy": variant.apt_proxy,
            "install_source": variant.install_source,
            "variant": {"name": variant.name, "switches": dict(variant.switches), "hash": variant_hash(variant.switches)},
            "repetition": rep,
            "n_reps": common["n_reps"],
            "single_sample": common["n_reps"] == 1,
            "order_index": index,
            "seed": common["seed"],
            "git_commit": self.commit,
            "exit_code": exit_code,
            "raw_log": raw_log,
            "metrics": metrics,
            "validity": validity(checks),
        }

    def _finish(self, record: dict[str, Any]) -> dict[str, Any]:
        clean = sanitize_record(record, self.sanitizer)
        errors = validate_result(clean)
        if errors:
            raise BenchError("result line does not match the schema: " + "; ".join(errors[:5]))
        return clean

    def _fallback_record(self, run_id, index, variant, rep, common, exc) -> dict[str, Any]:
        checks = [
            {"name": "core_error", "passed": False, "detail": _exc_detail(exc), "source": "core"},
            {"name": EXIT_CHECK, "passed": False, "detail": "no exit code", "source": "core"},
        ]
        record = self._record(
            run_id=run_id,
            timestamp=utc_now(),
            index=index,
            variant=variant,
            rep=rep,
            common={**common, "tool_versions": {}},
            subject={"os": "unknown", "arch": "unknown"},
            accelerator="unknown",
            exit_code=None,
            raw_log=f"{run_id}.log",
            metrics=[],
            checks=checks,
        )
        return self._finish(record)

    def _safe_fallback(self, run_id, index, variant, rep, common, exc) -> dict[str, Any] | None:
        """Fallback line for a failed run; never raises. None only if no valid line can be built."""
        try:
            return self._fallback_record(run_id, index, variant, rep, common, exc)
        except Exception as fallback_exc:  # noqa: BLE001 - the matrix must go on
            try:
                return self._minimal_record(run_id, index, variant, rep, common, exc, fallback_exc)
            except Exception as minimal_exc:  # noqa: BLE001 - log and continue with the next run
                self.log(f"bench core: no result line for {run_id}: {_exc_detail(minimal_exc)}")
                return None

    def _minimal_record(self, run_id, index, variant, rep, common, exc, fallback_exc) -> dict[str, Any] | None:
        """A line with only harness-controlled values, for when even the fallback line was invalid."""

        def detail(e: BaseException) -> str:
            try:
                return self.sanitizer.text(_exc_detail(e))
            except Exception:  # noqa: BLE001
                return type(e).__name__

        record = {
            "schema_version": SCHEMA_VERSION,
            "run_id": run_id,
            "session_id": common["session_id"],
            "timestamp": utc_now(),
            "adapter": self.adapter_cls.name,
            "study": common["study"],
            "subject": {"os": "unknown", "arch": "unknown"},
            "host": {
                "label": "unknown-unknown-unknown",
                "cpu_model": "unknown",
                "cpu_cores": None,
                "ram_bytes": None,
                "os": "unknown",
                "os_release": "unknown",
                "tool_versions": {},
            },
            "environment": self.environment,
            "accelerator": "unknown",
            "apt_proxy": variant.apt_proxy,
            "install_source": variant.install_source,
            "variant": {"name": variant.name, "switches": {}, "hash": variant_hash({})},
            "repetition": rep,
            "n_reps": common["n_reps"],
            "single_sample": common["n_reps"] == 1,
            "order_index": index,
            "seed": common["seed"],
            "git_commit": self.commit if re.fullmatch(r"[0-9a-f]{7,64}", str(self.commit)) else "unknown",
            "exit_code": None,
            "raw_log": f"{run_id}.log",
            "metrics": [],
            "validity": validity(
                [
                    {"name": "core_error", "passed": False, "detail": detail(exc), "source": "core"},
                    {"name": "core_error.fallback", "passed": False, "detail": detail(fallback_exc), "source": "core"},
                    {"name": EXIT_CHECK, "passed": False, "detail": "no exit code", "source": "core"},
                ]
            ),
        }
        errors = validate_result(record)
        if errors:
            self.log(f"bench core: no result line for {run_id}: {errors[0]}")
            return None
        return record


def _exc_detail(exc: BaseException) -> str:
    return f"{type(exc).__name__}: {exc}"[:2000]


def _invocation(value: Any) -> Invocation:
    if not isinstance(value, Invocation):
        raise AdapterError(f"translate() must return Invocation, got {type(value).__name__}")
    return value


def _exit_code(value: Any) -> int:
    if isinstance(value, bool) or not isinstance(value, int):
        raise AdapterError(f"run() must return an int exit code, got {value!r}")
    return value


def _accelerator(value: Any) -> str:
    if not isinstance(value, str) or not ACCELERATOR_RE.match(value):
        raise AdapterError(f"accelerator() must return a lower-case token, got {value!r}")
    return value


def dry_run(adapter_cls: type[Adapter], matrix: Matrix, reps: int, bench_dir: Path, seed: int) -> list[str]:
    """Describe every planned run of ``run`` without executing or creating anything.

    Uses the same order, run ids and run directory layout as ``Runner.run``;
    the session id is the placeholder ``dry-run``.
    """
    if seed < 0:
        raise BenchError("--seed must be non-negative")
    adapter = adapter_cls()
    session_dir = Path(bench_dir) / "dry-run"
    lines = []
    for index, (variant, rep) in enumerate(plan_order(matrix.variants, reps, seed)):
        run_id = f"{index + 1:04d}-{variant.name}-r{rep}"
        run_dir = session_dir / RUNS_DIR / run_id
        ctx = RunContext(
            run_id=run_id,
            run_dir=run_dir,
            log_path=run_dir / f"{run_id}.log",
            variant=variant.name,
            switches=variant.switches,
            repetition=rep,
            invocation=_invocation(adapter.translate(variant.switches)),
        )
        lines.append(f"[{index + 1}] {run_id}: {adapter.describe(ctx)}")
    return lines


# --------------------------------------------------------------------------- reparse


def resolve_session(session: str | Path, bench_dir: Path) -> Path:
    path = Path(session).expanduser()
    if not path.is_absolute() and not path.exists():
        path = bench_dir / session
    if not (path / RESULTS_FILE).is_file():
        raise BenchError(f"no {RESULTS_FILE} in session directory {path}")
    return path


def reparse_session(
    session_dir: Path, adapter_override: str | None = None, sanitizer: Sanitizer | None = None
) -> ReparseSummary:
    """Rebuild log-derived metrics and checks of every line from the stored raw logs.

    Writes a fresh ``results.jsonl`` and keeps the previous file as
    ``results.jsonl.bak-<UTC stamp>``. Lines that cannot be rebuilt (raw log
    missing, unreadable JSON, schema mismatch) are copied unchanged and counted.
    Metrics and checks with source ``core`` or ``run`` are kept as recorded;
    those with source ``log`` are replaced by the current parser's output.
    """
    sanitizer = sanitizer or Sanitizer.for_local_host()
    results_path = session_dir / RESULTS_FILE
    stamp = datetime.now(timezone.utc).strftime("%Y%m%dT%H%M%SZ")
    backup = session_dir / f"{RESULTS_FILE}.bak-{stamp}"
    n = 1
    while backup.exists():
        n += 1
        backup = session_dir / f"{RESULTS_FILE}.bak-{stamp}-{n}"
    summary = ReparseSummary(results_path=results_path, backup_path=backup)
    adapters: dict[str, Adapter] = {}
    now = utc_now()
    out_lines: list[str] = []

    for lineno, line in enumerate(_read_log(results_path).splitlines(), start=1):
        if not line.strip():
            continue
        rebuilt = _reparse_line(line, lineno, session_dir, adapter_override, adapters, sanitizer, now, summary)
        if rebuilt is None:
            out_lines.append(line)
            summary.kept += 1
        else:
            out_lines.append(json.dumps(rebuilt, ensure_ascii=False))
            summary.rebuilt += 1

    tmp = session_dir / f"{RESULTS_FILE}.tmp-{stamp}"
    tmp.write_text("".join(f"{l}\n" for l in out_lines), encoding="utf-8")
    # Copy, then replace atomically: results.jsonl exists at every moment.
    shutil.copy2(results_path, backup)
    os.replace(tmp, results_path)
    return summary


def _reparse_line(line, lineno, session_dir, adapter_override, adapters, sanitizer, now, summary):
    try:
        record = json.loads(line)
    except json.JSONDecodeError:
        summary.notes.append(f"line {lineno}: not JSON, kept unchanged")
        return None
    if not isinstance(record, dict) or validate_result(record):
        summary.notes.append(f"line {lineno}: does not match the schema, kept unchanged")
        return None
    name = adapter_override or record["adapter"]
    if name not in adapters:
        adapters[name] = resolve_adapter(name)()
    adapter = adapters[name]
    log_path = session_dir / RUNS_DIR / record["run_id"] / record["raw_log"]
    if log_path.is_symlink() or not log_path.is_file():
        summary.notes.append(f"line {lineno}: raw log {record['raw_log']} missing, kept unchanged")
        return None
    try:
        log_metrics, log_checks = parsed_to_records(adapter.parse(_read_log(log_path)))
    except Exception as exc:  # noqa: BLE001 - a broken parser marks the run invalid
        log_metrics = []
        log_checks = [{"name": "adapter_error.parse", "passed": False, "detail": _exc_detail(exc), "source": "log"}]
    record["adapter"] = type(adapter).name
    record["metrics"] = [m for m in record["metrics"] if m["source"] != "log"] + log_metrics
    checks = [c for c in record["validity"]["checks"] if c["source"] != "log"] + log_checks
    record["validity"] = validity(checks)
    record["reparsed_at"] = now
    clean = sanitize_record(record, sanitizer)
    errors = validate_result(clean)
    if errors:
        summary.notes.append(f"line {lineno}: rebuilt line does not match the schema ({errors[0]}), kept unchanged")
        return None
    return clean


def load_results(path: Path) -> list[dict[str, Any]]:
    """Read and validate ``results.jsonl``. The extension point for plotting and reports."""
    records = []
    # JSON Lines records end at LF (CRLF accepted). splitlines() would also break at U+2028, vertical tab
    # and other characters that may sit inside a JSON string, and so misreport the file's line numbers.
    with path.open(encoding="utf-8", errors="replace", newline="") as fh:
        text = fh.read()
    for lineno, line in enumerate(text.split("\n"), start=1):
        line = line.removesuffix("\r")
        if not line.strip():
            continue
        try:
            record = json.loads(line)
        except json.JSONDecodeError as exc:
            # exc.lineno counts within this one line (always 1); report the file's line.
            raise ResultsDecodeError(path.name, lineno) from exc
        errors = validate_result(record)
        if errors:
            raise BenchError(f"{path.name} line {lineno}: {errors[0]}")
        records.append(record)
    return records
