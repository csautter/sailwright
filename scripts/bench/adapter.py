"""Adapter interface and registry.

An adapter connects one kind of benchmark subject (a build backend, a deploy
backend, a finished VM, ...) to the generic core. The core calls, per run:

1. ``translate(switches)``   -> ``Invocation`` (env and args for the run)
2. ``prepare_run(ctx)``      -> context for setup and teardown outside the measured run
   ``run(ctx)``              -> exit code; writes the raw log to ``ctx.log_path``
3. ``parse(log_text)``       -> ``ParsedLog`` (named phases, checks, metrics)
4. ``post_run_checks(ctx)``  -> extra checks that need the run directory
5. ``artifact_size(ctx)`` / ``artifact_apparent_size(ctx)`` -> artifact sizes, or None
   ``input_cache_sizes(ctx)`` -> allocated cache bytes by fixed metric name
6. ``subject(switches)`` / ``accelerator(switches)`` -> what was measured
7. ``keep_files(ctx)``       -> run-dir files to keep besides the raw log

``describe(ctx)`` is only used by ``run --dry-run``: it returns the command
and environment ``run`` would use, without running or creating anything.

``tool_versions()`` is called once per session. ``parse`` must depend only on
the raw log text: ``reparse`` calls it again on stored logs. All log line
formats belong to the adapter; the core never interprets log content.
"""

from __future__ import annotations

import importlib
import re
import shlex
from abc import ABC, abstractmethod
from collections.abc import Iterable, Mapping, Sequence
from contextlib import AbstractContextManager, nullcontext
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any, ClassVar

ADAPTER_NAME_RE = re.compile(r"^[a-z][a-z0-9_]*$")
ADAPTER_PACKAGE = __name__.rsplit(".", 1)[0] + ".adapters"
APT_PROXY_MODES = ("off", "cold", "warm")
# Install sources of the build; rows without the field were built from the installer.
INSTALL_SOURCES = ("installer", "cloudimg")
DEFAULT_INSTALL_SOURCE = INSTALL_SOURCES[0]
CLOUDIMG_UPGRADE_MODES = ("unattended", "batch", "off")


class AdapterError(Exception):
    """An adapter could not be resolved or violated the interface contract."""


@dataclass(frozen=True)
class Invocation:
    """Environment variables and arguments derived from a variant's switches."""

    env: Mapping[str, str] = field(default_factory=dict)
    args: Sequence[str] = ()


@dataclass(frozen=True)
class RunContext:
    """Everything an adapter needs to execute one run."""

    run_id: str
    run_dir: Path
    log_path: Path
    variant: str
    switches: Mapping[str, Any]
    repetition: int
    invocation: Invocation


@dataclass(frozen=True)
class Phase:
    """A named, adapter-specific phase and its duration in seconds."""

    name: str
    duration_s: float


@dataclass(frozen=True)
class Metric:
    name: str
    value: float
    unit: str
    phase: str | None = None


@dataclass(frozen=True)
class Check:
    """A validity check. A run is valid only if every check passed."""

    name: str
    passed: bool
    detail: str = ""


@dataclass
class ParsedLog:
    phases: list[Phase] = field(default_factory=list)
    checks: list[Check] = field(default_factory=list)
    metrics: list[Metric] = field(default_factory=list)


@dataclass(frozen=True)
class Subject:
    """What is benchmarked. Use ``builder`` for builds, ``backend`` for deploy/runtime."""

    os: str
    arch: str
    os_version: str | None = None
    edition: str | None = None
    builder: str | None = None
    backend: str | None = None


class Adapter(ABC):
    """Base class for benchmark adapters. Subclasses set ``name`` (and ``study``)."""

    name: ClassVar[str]
    study: ClassVar[str] = "vm-build"

    def translate(self, switches: Mapping[str, Any]) -> Invocation:
        """Translate a variant's switch map into env and args. Raise on invalid switches."""
        return Invocation()

    def prepare_run(self, ctx: RunContext) -> AbstractContextManager[None]:
        """Set up and tear down resources outside the measured run."""
        return nullcontext()

    @abstractmethod
    def run(self, ctx: RunContext) -> int:
        """Execute one run, writing its raw log to ``ctx.log_path``. Return the exit code."""

    @abstractmethod
    def parse(self, log_text: str) -> ParsedLog:
        """Split the raw log into named phases with timings, checks and metrics."""

    def post_run_checks(self, ctx: RunContext) -> list[Check]:
        """Checks that inspect the run directory before cleanup (not repeatable by reparse)."""
        return []

    def artifact_size(self, ctx: RunContext) -> int | None:
        """Allocated bytes of the run's artifact, measured before cleanup."""
        return None

    def artifact_apparent_size(self, ctx: RunContext) -> int | None:
        """Apparent bytes of the run's artifact, measured before cleanup."""
        return None

    def input_cache_sizes(self, ctx: RunContext) -> Mapping[str, int]:
        """Allocated bytes before cleanup; use fixed metric names independent of paths."""
        return {}

    @abstractmethod
    def subject(self, switches: Mapping[str, Any]) -> Subject:
        """Describe the benchmarked subject for a variant."""

    def accelerator(self, switches: Mapping[str, Any]) -> str:
        """Accelerator in use, e.g. kvm, hvf, tcg, whpx (open string, lower case)."""
        return "unknown"

    def tool_versions(self) -> Mapping[str, str]:
        """Versions of the host tools this adapter drives (name -> version)."""
        return {}

    def keep_files(self, ctx: RunContext) -> Iterable[str]:
        """Paths relative to the run dir to keep after cleanup. The raw log is always kept."""
        return ()

    def describe(self, ctx: RunContext) -> str:
        """What ``run(ctx)`` would execute, for ``run --dry-run``. Must not start or create anything."""
        env = " ".join(f"{k}={shlex.quote(str(v))}" for k, v in sorted(ctx.invocation.env.items()))
        return " ".join(part for part in (env, shlex.join(str(a) for a in ctx.invocation.args)) if part)


_REGISTRY: dict[str, type[Adapter]] = {}


def register_adapter(cls: type[Adapter]) -> type[Adapter]:
    """Class decorator: register an adapter under ``cls.name``."""
    name = getattr(cls, "name", None)
    if not isinstance(name, str) or not ADAPTER_NAME_RE.match(name):
        raise AdapterError(f"adapter name must match {ADAPTER_NAME_RE.pattern}: {name!r}")
    if not (isinstance(cls, type) and issubclass(cls, Adapter)):
        raise AdapterError(f"{cls!r} is not an Adapter subclass")
    existing = _REGISTRY.get(name)
    if existing is not None and existing is not cls:
        raise AdapterError(f"adapter {name!r} is already registered by {existing.__qualname__}")
    _REGISTRY[name] = cls
    return cls


def registered_adapters() -> list[str]:
    return sorted(_REGISTRY)


def resolve_adapter(spec: str) -> type[Adapter]:
    """Resolve a registered name, a module in the adapters package, or ``module:Class``."""
    if ":" in spec:
        module_name, _, class_name = spec.partition(":")
        try:
            module = importlib.import_module(module_name)
        except ImportError as exc:
            raise AdapterError(f"cannot import adapter module {module_name!r}: {exc}") from exc
        cls = getattr(module, class_name, None)
        if not (isinstance(cls, type) and issubclass(cls, Adapter)):
            raise AdapterError(f"{spec!r} does not name an Adapter subclass")
        return cls
    if not ADAPTER_NAME_RE.match(spec):
        raise AdapterError(f"invalid adapter name {spec!r}")
    if spec not in _REGISTRY:
        try:
            importlib.import_module(f"{ADAPTER_PACKAGE}.{spec}")
        except ModuleNotFoundError as exc:
            if exc.name != f"{ADAPTER_PACKAGE}.{spec}":
                raise
        if spec not in _REGISTRY:
            known = ", ".join(registered_adapters()) or "none"
            raise AdapterError(f"unknown adapter {spec!r} (registered: {known})")
    return _REGISTRY[spec]
