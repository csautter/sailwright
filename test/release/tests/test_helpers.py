"""Offline regressions for the supervised Unix release kit."""

import json
import os
from pathlib import Path
import shutil
import signal
import subprocess
import sys
import tempfile
import time
import unittest


KIT = Path(__file__).resolve().parents[1]


class HelperTests(unittest.TestCase):
    def test_ctrl_c_works_when_launcher_inherited_ignored_signals(self):
        def ignore_terminal_signals():
            signal.signal(signal.SIGINT, signal.SIG_IGN)
            signal.signal(signal.SIGQUIT, signal.SIG_IGN)

        with tempfile.TemporaryDirectory() as directory:
            result = subprocess.run(
                [sys.executable, "-I", str(KIT / "lib/ptyctl.py"),
                 "--log", str(Path(directory) / "session.log"),
                 "--step", "wait:Ready:5", "--step", "intr", "--step", "exit:2",
                 "--", sys.executable, "-u", "-c",
                 "import time; print('Ready', flush=True); time.sleep(60)"],
                preexec_fn=ignore_terminal_signals,
                capture_output=True, text=True, timeout=10,
            )
            self.assertEqual(result.returncode, 130, result.stdout + result.stderr)
            self.assertLess(json.loads(result.stdout)["seconds_after_last_intr"], 2)

    def test_pty_has_renderable_terminal_dimensions(self):
        with tempfile.TemporaryDirectory() as directory:
            transcript = Path(directory) / "terminal.log"
            result = subprocess.run(
                [sys.executable, "-I", str(KIT / "lib/ptyctl.py"),
                 "--log", str(transcript), "--", sys.executable, "-c",
                 "import json,os; print(json.dumps(list(os.get_terminal_size())))"],
                capture_output=True, text=True, timeout=10, check=True,
            )
            self.assertEqual(json.loads(transcript.read_text()), [120, 24])
            self.assertEqual(json.loads(result.stdout)["exit"], 0)

    def test_sampler_shutdown_does_not_contaminate_following_check(self):
        with tempfile.TemporaryDirectory() as directory:
            result = subprocess.run(
                ["bash", "-c", '''
. "$1"
rt_init fixture
( while :; do : "Screen Sharing"; done ) &
sampler=$!
trap 'kill "$sampler" 2>/dev/null || true; wait "$sampler" 2>/dev/null || true' EXIT
sleep 0.05
rt_stop_sampler "$sampler" || exit $?
rt_check NEXT "clean output" --nomatch 'Screen Sharing' -- printf '%s\\n' qemu-system-aarch64
''', "test", str(KIT / "lib/rt.sh")],
                env={**os.environ, "RT_RUN_DIR": directory},
                capture_output=True, text=True, timeout=10,
            )
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertNotIn("Screen Sharing", result.stderr)
            self.assertNotIn("Screen Sharing", (Path(directory) / "fixture/logs/NEXT.log").read_text())

    def test_invocation_settings_override_file_including_empty_values(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            kit = root / "test/release"
            (kit / "lib").mkdir(parents=True)
            shutil.copyfile(KIT / "unix.sh", kit / "unix.sh")
            shutil.copyfile(KIT / "lib/rt.sh", kit / "lib/rt.sh")
            (kit / "release.env").write_text(
                "RT_TARGET=ubuntu/server/arm64\nRT_RUN_DIR=/wrong\n"
                "RT_ALLOW_INSECURE_CREDENTIALS=1\nRT_PULL_REF=utm-image\n"
            )
            binary = root / "sailwright"
            binary.write_text(
                '#!/bin/sh\nprintf "%s\\n" "$RT_TARGET" "$RT_RUN_DIR" '
                '"risk=$RT_ALLOW_INSECURE_CREDENTIALS" "pull=$RT_PULL_REF"\n'
            )
            binary.chmod(0o755)
            result = subprocess.run(
                ["bash", str(kit / "unix.sh"), "__sw"],
                env={**os.environ, "RT_BIN_DIR": directory,
                     "RT_TARGET": "macos//arm64", "RT_RUN_DIR": str(root / "out"),
                     "RT_ALLOW_INSECURE_CREDENTIALS": "", "RT_PULL_REF": ""},
                capture_output=True, text=True, timeout=10, check=True,
            )
            self.assertEqual(result.stdout.splitlines(),
                             ["macos//arm64", str(root / "out"), "risk=", "pull="])

    def test_ctrl_c_transcript_is_assertable_separately_from_json(self):
        with tempfile.TemporaryDirectory() as directory:
            transcript = Path(directory) / "session.log"
            child = (
                "import signal,time,sys; "
                "signal.signal(signal.SIGINT, lambda *_: "
                "(print('Received interrupt', flush=True), sys.exit(3))); "
                "print('Ready', flush=True); time.sleep(60)"
            )
            result = subprocess.run(
                [sys.executable, "-I", str(KIT / "lib/ptyctl.py"),
                 "--log", str(transcript), "--step", "wait:Ready:5",
                 "--step", "intr", "--step", "exit:5", "--",
                 sys.executable, "-u", "-c", child],
                capture_output=True, text=True, timeout=15,
            )
            self.assertEqual(result.returncode, 3, result.stderr)
            report = json.loads(result.stdout)
            self.assertEqual(report["exit"], 3)
            self.assertLess(report["seconds_after_last_intr"], 5)
            self.assertIn("Received interrupt", result.stderr)
            self.assertEqual(transcript.read_text(), result.stderr)

    def test_process_filter_keeps_build_orphans_but_excludes_filesystem_probes(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            fake_ps = root / "ps"
            fake_ps.write_text('#!/bin/sh\nprintf "%s\\n" "$TEST_PROCESS_LIST"\n')
            fake_ps.chmod(0o755)
            processes = [
                "101 100 S /opt/bin/packer build -var cache_dir=/release/run/appdata",
                "102 100 R /opt/bin/qemu-system-aarch64 -drive file=/release/run/disk",
                "103 103 S /opt/bin/limactl shell --instance colima stat /release/run/file",
                "104 103 S limactl shell --instance colima sudo chmod 644 /release/run/file",
                "105 105 S bash /repo/test/release/unix.sh interrupt /release/run",
                "106 106 S python3 /repo/test/release/lib/ptyctl.py --log /release/run/log",
                "107 107 S packer build -var cache_dir=/unrelated/run",
                "108 108 S sailwright-gateway --state-dir /release/run/gateway",
                # macOS ps prints only the first line of awk's multiline program.
                "109 109 S awk -v pattern /release/run",
                "110 109 S /usr/bin/awk -v pattern /release/run",
            ]
            result = subprocess.run(
                ["bash", "-c", '. "$1"; rt_processes_matching "$2"',
                 "test", str(KIT / "lib/rt.sh"), "/release/run"],
                env={**os.environ, "PATH": f"{root}:{os.environ['PATH']}",
                     "TEST_PROCESS_LIST": "\n".join(processes)},
                capture_output=True, text=True, timeout=5, check=True,
            )
            self.assertEqual(result.stdout.splitlines(),
                             [processes[0], processes[1], processes[7]])

    def _wait_lock_holder(self, locks, script):
        # The watched process runs SCRIPT (with the locks dir as $1; its own pid is $$,
        # as macOS Bash 3.2 has no BASHPID) and then lingers briefly.
        return subprocess.run(
            ["bash", "-c", '''
. "$1"
sh -c "$3
sleep 1" sh "$2" &
watched=$!
rt_wait_lock_holder "$2" "$watched" 100
status=$?
wait "$watched"
exit "$status"
''', "test", str(KIT / "lib/rt.sh"), str(locks), script],
            capture_output=True, text=True, timeout=15,
        )

    def test_lock_wait_ignores_stale_holder_of_another_process(self):
        with tempfile.TemporaryDirectory() as directory:
            locks = Path(directory) / "locks"
            locks.mkdir()
            # A stop that was killed never truncates its record.
            (locks / "stale.lock").write_text(
                '{"pid":999999,"program":"sailwright","operation":"stop","target":"t"}')
            result = self._wait_lock_holder(locks, ":")
            self.assertEqual(result.returncode, 1, result.stdout + result.stderr)

    def test_lock_wait_sees_holder_record_of_watched_process(self):
        with tempfile.TemporaryDirectory() as directory:
            locks = Path(directory) / "locks"
            locks.mkdir()
            (locks / "other.lock").write_text(
                '{"pid":1,"program":"sailwright","operation":"stop"}')
            result = self._wait_lock_holder(locks, '''
printf '{"pid":%s,"program":"sailwright","operation":"stop"}' "$$" >"$1/t.lock"
''')
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)


class GatewayWaitReadyTests(unittest.TestCase):
    """rt_wait_gateway_ready polls `connect --check --ready` by one deadline (SW-061)."""

    SCRIPT = r'''
. "$1"
sleep 60 & pid=$!
[ "$GW_DEAD" = 1 ] && { kill "$pid"; wait "$pid" 2>/dev/null; }
trap 'kill "$pid" 2>/dev/null' EXIT
rt_wait_gateway_ready "$pid" "$2" "$3"
'''

    def wait_ready(self, fake_gateway, timeout_s, dead=False):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            gateway = root / "gw"
            gateway.write_text(fake_gateway)
            gateway.chmod(0o755)
            env = {**os.environ, "RT_GATEWAY_START_TIMEOUT": str(timeout_s),
                   "COUNT": str(root / "count"), "GW_DEAD": "1" if dead else "0"}
            result = subprocess.run(
                ["bash", "-c", self.SCRIPT, "test", str(KIT / "lib/rt.sh"), str(gateway), str(root / "agent")],
                env=env, capture_output=True, text=True, timeout=60,
            )
            calls = int((root / "count").read_text()) if (root / "count").exists() else 0
            return result.returncode, calls, result.stderr

    # Counts its calls; fails until the given call like a gateway still loading targets.
    @staticmethod
    def gateway_ready_at(call):
        return (
            '#!/bin/sh\n'
            '[ "$*" = "connect --check --ready" ] || exit 9\n'
            '[ "$SAILWRIGHT_GATEWAY_DIR" = "${COUNT%/count}/agent" ] || exit 8\n'
            'n=$(( $(cat "$COUNT" 2>/dev/null || echo 0) + 1 )); echo "$n" >"$COUNT"\n'
            f'[ "$n" -ge {call} ]\n'
        )

    def test_waits_until_ready(self):
        self.assertEqual(self.wait_ready(self.gateway_ready_at(3), 30)[:2], (0, 3))

    def test_not_ready_fails_at_the_deadline(self):
        started = time.monotonic()
        rc, calls, _ = self.wait_ready(self.gateway_ready_at(1000), 3)
        self.assertEqual(rc, 1)
        self.assertGreaterEqual(calls, 1)
        self.assertLess(time.monotonic() - started, 15)

    def test_hanging_probe_is_bounded_by_the_deadline(self):
        hanging = '#!/bin/sh\necho 1 >"$COUNT"\nexec sleep 60\n'
        started = time.monotonic()
        rc, calls, _ = self.wait_ready(hanging, 2)
        self.assertEqual((rc, calls), (1, 1))
        self.assertLess(time.monotonic() - started, 20)

    def test_exited_gateway_fails_without_probing(self):
        self.assertEqual(self.wait_ready(self.gateway_ready_at(1), 30, dead=True)[:2], (1, 0))

    def test_zero_padded_timeout_is_decimal(self):
        self.assertEqual(self.wait_ready(self.gateway_ready_at(1), "08")[:2], (0, 1))

    def test_invalid_timeout_is_refused(self):
        rc, calls, stderr = self.wait_ready(self.gateway_ready_at(1), "5s")
        self.assertEqual((rc, calls), (1, 0))
        self.assertIn("RT_GATEWAY_START_TIMEOUT must be whole seconds", stderr)


if __name__ == "__main__":
    unittest.main()
