"""Test-only adapters. They simulate runs; nothing is built or booted.

They register from the test package, which proves new adapters need no core
or schema change. Each uses its own log format, which only it understands.
"""

from __future__ import annotations

import json
from collections.abc import Mapping
from typing import Any

from scripts.bench.adapter import (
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

# Obviously fake identifiers used to prove sanitization.
PLANTED_HOST = "bench-host-example"
PLANTED_USER = "exampleuser"
PLANTED_HOME = "/home/exampleuser"
PLANTED_IPV4 = "203.0.113.7"
PLANTED_IPV6 = "2001:db8::1"
PLANTED_VALUES = (PLANTED_HOST, PLANTED_USER, PLANTED_HOME, PLANTED_IPV4, PLANTED_IPV6)


@register_adapter
class FakeBuildAdapter(Adapter):
    """Simulated image build. Log lines: ``fake-phase <name> <seconds>``,
    ``fake-metric <name> <value> <unit>``, ``fake-check <name> ok|bad <detail>``.

    Switch ``behaviour``: ok (default), exit3, raise, check_fail, bad_switch, bad_return,
    bad_names (the log yields a metric and a check whose names break the schema),
    parse_crash (the log holds a line this parser crashes on; the v2 parser handles it).
    Switch ``keep``: list of run-dir files to keep besides the raw log.
    Switch ``os``: subject OS (default ``fakeos``); ``os_version`` and ``edition``
    set the subject descriptors (default ``1.0`` and ``server``).
    """

    name = "fake_build"
    study = "vm-build"

    def translate(self, switches: Mapping[str, Any]) -> Invocation:
        if switches.get("behaviour") == "bad_switch":
            raise ValueError("unsupported switch value")
        env = {f"FAKE_{k.upper()}": json.dumps(v) for k, v in sorted(switches.items())}
        return Invocation(env=env, args=("--simulate",))

    def run(self, ctx: RunContext) -> int:
        behaviour = ctx.switches.get("behaviour", "ok")
        with ctx.log_path.open("a", encoding="utf-8") as log:
            log.write(f"starting simulated build {ctx.run_id} args={list(ctx.invocation.args)}\n")
            log.write("fake-phase boot 1.5\n")
            if behaviour == "raise":
                raise RuntimeError("simulated adapter crash")
            log.write("fake-phase install 12.25\n")
            log.write("fake-metric cache_hits 3 count\n")
            if behaviour == "bad_names":
                log.write("fake-badmetric\nfake-badcheck\n")
            if behaviour == "parse_crash":
                log.write("fake-unparsable\n")
            if behaviour == "check_fail":
                log.write("fake-check marker bad marker file missing\n")
            else:
                log.write("fake-check marker ok marker present\n")
        (ctx.run_dir / "disk.img").write_bytes(b"\0" * 4096)
        (ctx.run_dir / "manifest.json").write_text("{}", encoding="utf-8")
        scratch = ctx.run_dir / "scratch" / "nested"
        scratch.mkdir(parents=True)
        (scratch / "tmp.bin").write_bytes(b"x" * 10)
        if behaviour == "bad_return":
            return "zero"  # type: ignore[return-value]
        return 3 if behaviour == "exit3" else 0

    def parse(self, log_text: str) -> ParsedLog:
        parsed = ParsedLog()
        for line in log_text.splitlines():
            if line == "fake-unparsable":
                raise ValueError("simulated parser crash")
            parts = line.split(" ", 3)
            if parts[0] == "fake-phase" and len(parts) >= 3:
                parsed.phases.append(Phase(parts[1], float(parts[2])))
            elif parts[0] == "fake-metric" and len(parts) >= 4:
                parsed.metrics.append(Metric(parts[1], float(parts[2]), parts[3]))
            elif parts[0] == "fake-check" and len(parts) >= 3:
                parsed.checks.append(Check(parts[1], parts[2] == "ok", parts[3] if len(parts) > 3 else ""))
            elif parts[0] == "fake-badmetric":
                parsed.metrics.append(Metric("cache hits per sec", 1.0, "1/s"))
            elif parts[0] == "fake-badcheck":
                parsed.checks.append(Check("bad check name", True, ""))
        if not any(c.name == "marker" for c in parsed.checks):
            parsed.checks.append(Check("marker", False, "no marker check in log"))
        return parsed

    def post_run_checks(self, ctx: RunContext) -> list[Check]:
        image = ctx.run_dir / "disk.img"
        return [Check("artifact_present", image.is_file(), f"looked for {image}")]

    def artifact_size(self, ctx: RunContext) -> int | None:
        image = ctx.run_dir / "disk.img"
        return image.stat().st_size if image.is_file() else None

    def subject(self, switches: Mapping[str, Any]) -> Subject:
        return Subject(
            os=str(switches.get("os", "fakeos")),
            os_version=str(switches.get("os_version", "1.0")),
            edition=str(switches.get("edition", "server")),
            arch="amd64",
            builder="fake-builder",
        )

    def accelerator(self, switches: Mapping[str, Any]) -> str:
        return str(switches.get("accel", "tcg"))

    def tool_versions(self) -> Mapping[str, str]:
        return {"fake-builder": "1.2.3"}

    def keep_files(self, ctx: RunContext) -> list[str]:
        return list(ctx.switches.get("keep", []))


@register_adapter
class FakeBuildV2Adapter(FakeBuildAdapter):
    """Same runs, newer parser: also reports the total phase time. Used to test reparse."""

    name = "fake_build_v2"

    def parse(self, log_text: str) -> ParsedLog:
        # The fixed parser skips the line the old one crashes on.
        parsed = super().parse("\n".join(l for l in log_text.splitlines() if l != "fake-unparsable"))
        total = sum(p.duration_s for p in parsed.phases)
        parsed.metrics.append(Metric("phases_total", total, "s"))
        return parsed


@register_adapter
class LeakyFakeAdapter(FakeBuildAdapter):
    """Plants identifying data everywhere an adapter can put strings."""

    name = "fake_leaky"

    def run(self, ctx: RunContext) -> int:
        code = super().run(ctx)
        with ctx.log_path.open("a", encoding="utf-8") as log:
            log.write(
                f"fake-check upload bad push to {PLANTED_IPV4} and [{PLANTED_IPV6}]:8080 "
                f"from {PLANTED_HOST} as {PLANTED_USER} in {PLANTED_HOME}/images "
                f"author <{PLANTED_USER}@{PLANTED_HOST}> owner <{PLANTED_USER}>\n"
            )
        return code

    def subject(self, switches: Mapping[str, Any]) -> Subject:
        # Subject descriptors get path and address redaction, not name replacement.
        return Subject(
            os="fakeos", arch="amd64", edition=f"built in {PLANTED_HOME}/x via {PLANTED_IPV4}", builder="fake-builder"
        )

    def tool_versions(self) -> Mapping[str, str]:
        return {
            "fake-builder": f"1.2.3 ({PLANTED_HOME}/bin/fake-builder, <{PLANTED_USER}@{PLANTED_HOST}>)",
            "mirror": f"{PLANTED_HOST} http://{PLANTED_IPV4}/pkgs fe80::1%eth0 {PLANTED_IPV6}",
            "cache": "C:\\Users\\exampleuser\\cache /var/tmp/sailwright 52:54:00:12:34:56",
        }


@register_adapter
class FakeRuntimeAdapter(Adapter):
    """A different study with its own phases, metrics and JSON-lines log format."""

    name = "fake_runtime"
    study = "vm-runtime"

    def run(self, ctx: RunContext) -> int:
        events = [
            {"event": "phase", "name": "pull", "seconds": 0.5},
            {"event": "phase", "name": "start", "seconds": 4.0},
            {"event": "phase", "name": "probe", "seconds": 0.25},
            {"event": "metric", "name": "requests_per_second", "value": 1234.5, "unit": "1/s", "phase": "probe"},
            {"event": "metric", "name": "boot_to_ready", "value": 4.25, "unit": "s"},
            {"event": "check", "name": "service_up", "ok": True, "detail": "http 200"},
        ]
        ctx.log_path.write_text("".join(json.dumps(e) + "\n" for e in events), encoding="utf-8")
        return 0

    def parse(self, log_text: str) -> ParsedLog:
        parsed = ParsedLog()
        for line in log_text.splitlines():
            try:
                event = json.loads(line)
            except json.JSONDecodeError:
                continue
            if event.get("event") == "phase":
                parsed.phases.append(Phase(event["name"], event["seconds"]))
            elif event.get("event") == "metric":
                parsed.metrics.append(Metric(event["name"], event["value"], event["unit"], event.get("phase")))
            elif event.get("event") == "check":
                parsed.checks.append(Check(event["name"], bool(event["ok"]), event.get("detail", "")))
        return parsed

    def subject(self, switches: Mapping[str, Any]) -> Subject:
        return Subject(os="fakeos", os_version="2.0", arch="arm64", backend="fake-hypervisor")

    def accelerator(self, switches: Mapping[str, Any]) -> str:
        return "hvf"
