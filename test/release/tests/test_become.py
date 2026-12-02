"""Offline regressions for the sudo password handling of the Unix release kit.

Nothing here needs root or a real sailwright run: a fake `sailwright` mirrors the
sudo password decision (cmd/cmd/provision_sudo.go) closely enough to drive the
kit's provision-local phase, and a fake `id` makes the kit believe it runs as a
non-root user (or as root).
"""

import importlib.util
import io
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
import time
import unittest


KIT = Path(__file__).resolve().parents[1]
RT_SH = str(KIT / "lib/rt.sh")
NOTTY = str(KIT / "lib/notty.py")
PTYCTL = str(KIT / "lib/ptyctl.py")
SECRET = "s3cr3t-Pa55word"

FAKE_SAILWRIGHT = '''#!{python}
import os
import sys

args = sys.argv[1:]
with open(os.environ["STUB_LOG"], "a") as log:
    log.write(" ".join(args) + "\\n")
head, extra = (args[: args.index("--")], args[args.index("--") + 1:]) if "--" in args else (args, [])
ask = "-K" in head or "--ask-become-pass" in head or "-K" in extra
noask = "--no-ask-become-pass" in head
token_file = "--become-password-file" in extra
env_name = next((n for n in ("ANSIBLE_BECOME_PASSWORD_FILE", "ANSIBLE_BECOME_PASS", "ANSIBLE_SUDO_PASS") if os.environ.get(n)), None)


def has_tty():
    try:
        os.close(os.open("/dev/tty", os.O_RDWR))
        return os.isatty(0)
    except OSError:
        return False


def fail(message):
    print(message, file=sys.stderr)
    sys.exit(1)


def run(reason, prompt=False):
    print(reason, file=sys.stderr)
    if prompt:
        sys.stdout.write("BECOME password: ")
        sys.stdout.flush()
        typed = sys.stdin.readline().rstrip("\\n")
        with open(os.environ["STUB_PASSWORD_FILE"]) as handle:
            expected = handle.readline().rstrip("\\n")
        print("typed: " + typed)
        if typed != expected:
            fail("wrong password")
    print("Provisioning local host (check=true)")
    print("PLAY [all]")
    print("PLAY RECAP")
    print("localhost : ok=1 changed=0 unreachable=0 failed=0 skipped=0")
    sys.exit(0)


if args[:2] != ["provision", "local"]:
    fail("unexpected command")
if ask and (token_file or os.environ.get("ANSIBLE_BECOME_PASSWORD_FILE")):
    fail("-K / --ask-become-pass cannot be combined with --become-password-file or ANSIBLE_BECOME_PASSWORD_FILE")
if ask and noask:
    fail("--no-ask-become-pass cannot be combined with -K / --ask-become-pass; use one of them")
if ask:
    if not has_tty():
        fail("-K / --ask-become-pass needs an interactive terminal")
    run("sudo password: asking for it (-K / --ask-become-pass)", prompt=True)
if os.environ.get("STUB_ROOT") == "1":
    run("sudo password: not needed, running as root")
if token_file:
    run("sudo password: supplied through --become-password-file")
if env_name:
    run("sudo password: supplied through " + env_name)
if noask:
    run("sudo password: not asked (--no-ask-become-pass)")
if not has_tty():
    fail("local provisioning as a non-root user may need the sudo password, but there is no interactive terminal; "
         "pass `-- --become-password-file <path>` or set ANSIBLE_BECOME_PASSWORD_FILE, or use --no-ask-become-pass, "
         "or approve with approve-sudo")
run("sudo password: asking for it (non-root run without a supplied password; use --no-ask-become-pass to skip)", prompt=True)
'''


def resolve(setting, uid, run_dir=""):
    """Run rt_become_resolve in Bash; return (status, mode, file, args, stderr)."""
    script = '''
. "$1"
rt_become_resolve "$2" "$3" "$4"
status=$?
printf '%s\\n' "$status" "$RT_BECOME_MODE" "$RT_BECOME_FILE"
for arg in ${RT_BECOME_ARGS[@]+"${RT_BECOME_ARGS[@]}"}; do printf 'arg:%s\\n' "$arg"; done
'''
    result = subprocess.run(["bash", "-c", script, "test", RT_SH, setting, str(uid), run_dir],
                            capture_output=True, text=True, timeout=10)
    status, mode, file, *args = result.stdout.split("\n")[:-1]
    return int(status), mode, file, [arg[4:] for arg in args], result.stderr


class BecomeMappingTests(unittest.TestCase):
    def setUp(self):
        self.directory = tempfile.TemporaryDirectory()
        self.addCleanup(self.directory.cleanup)
        self.password_file = Path(self.directory.name) / "pw"
        self.password_file.write_text(SECRET + "\n")

    def test_none_maps_to_no_ask_become_pass(self):
        status, mode, file, args, _ = resolve("none", 1000)
        self.assertEqual((status, mode, file, args), (0, "none", "", ["--no-ask-become-pass"]))

    def test_file_maps_to_become_password_file_after_double_dash(self):
        status, mode, file, args, stderr = resolve(f"file:{self.password_file}", 1000)
        self.assertEqual((status, mode, file), (0, "file", str(self.password_file)))
        self.assertEqual(args, ["--", "--become-password-file", str(self.password_file)])
        self.assertNotIn(SECRET, stderr)

    def test_root_needs_no_setting(self):
        for setting in ("", "root"):
            with self.subTest(setting=setting):
                self.assertEqual(resolve(setting, 0), (0, "root", "", [], ""))

    def test_root_honors_an_explicit_mode(self):
        self.assertEqual(resolve("none", 0)[:4], (0, "none", "", ["--no-ask-become-pass"]))

    def test_unset_as_non_root_is_refused_with_instructions(self):
        status, mode, file, args, stderr = resolve("", 1000)
        self.assertEqual((status, mode, file, args), (2, "", "", []))
        self.assertIn("RT_BECOME is not set", stderr)
        self.assertIn("RT_BECOME=none", stderr)
        self.assertIn("RT_BECOME=file:", stderr)

    def test_root_setting_as_non_root_is_refused(self):
        status, _, _, _, stderr = resolve("root", 1000)
        self.assertEqual(status, 2)
        self.assertIn("not root", stderr)

    def test_invalid_values_are_refused_without_echoing_them(self):
        for setting in ("bogus-value", "NONE", "file", "files:/x"):
            with self.subTest(setting=setting):
                status, _, _, args, stderr = resolve(setting, 1000)
                self.assertEqual((status, args), (2, []))
                self.assertIn("invalid value", stderr)
                self.assertNotIn("bogus-value", stderr)

    def test_file_must_be_absolute_existing_and_readable(self):
        relative = resolve("file:pw", 1000)
        self.assertEqual(relative[0], 2)
        self.assertIn("absolute", relative[4])
        missing = resolve(f"file:{self.directory.name}/missing", 1000)
        self.assertEqual(missing[0], 2)
        self.assertIn("does not exist or is not readable", missing[4])
        directory = resolve(f"file:{self.directory.name}", 1000)
        self.assertEqual(directory[0], 2)

    def test_file_inside_the_run_directory_is_refused(self):
        status, _, _, _, stderr = resolve(f"file:{self.password_file}", 1000, self.directory.name)
        self.assertEqual(status, 2)
        self.assertIn("outside the run directory", stderr)


class ProvisionLocalPhaseTests(unittest.TestCase):
    """The provision-local phase against a fake sailwright, as a non-root user."""

    def setUp(self):
        self.directory = tempfile.TemporaryDirectory()
        self.addCleanup(self.directory.cleanup)
        root = Path(self.directory.name)
        self.bin = root / "bin"
        self.bin.mkdir()
        self.run_dir = root / "run"
        self.log = root / "calls.log"
        self.secret_dir = root / "secrets"
        self.secret_dir.mkdir()
        self.password_file = self.secret_dir / "pw"
        self.password_file.write_text(SECRET + "\n")
        self._script(self.bin / "sailwright", FAKE_SAILWRIGHT.format(python=sys.executable))
        self._script(self.bin / "sailwright-gateway", "#!/bin/sh\nexit 0\n")
        self.fake_id = root / "fakeid"
        self.fake_id.mkdir()

    @staticmethod
    def _script(path, text):
        path.write_text(text)
        path.chmod(0o755)

    def phase(self, uid=1000, **settings):
        self._script(self.fake_id / "id", f"#!/bin/sh\necho {uid}\n")
        env = {**os.environ,
               "PATH": f"{self.fake_id}:{os.environ['PATH']}",
               "RT_RUN_DIR": str(self.run_dir), "RT_BIN_DIR": str(self.bin),
               "RT_DISPOSABLE": "1", "RT_PLAYBOOK": "/nonexistent/playbook.yml",
               "RT_BECOME": "", "RT_SUDO_PASSWORD_FILE": "",
               "STUB_LOG": str(self.log), "STUB_PASSWORD_FILE": str(self.password_file),
               "STUB_ROOT": "1" if uid == 0 else "0",
               "ANSIBLE_BECOME_PASSWORD_FILE": "/stale/from/environment",
               **settings}
        result = subprocess.run(["bash", str(KIT / "unix.sh"), "provision-local"],
                                env=env, capture_output=True, text=True, timeout=120)
        return result

    def results(self):
        rows = (self.run_dir / "provision-local/results.tsv").read_text().splitlines()
        return {row.split("\t")[0]: row.split("\t")[1] for row in rows}

    def calls(self):
        return self.log.read_text().splitlines() if self.log.exists() else []

    def run_files_text(self):
        return "\n".join(path.read_text(errors="replace") for path in self.run_dir.rglob("*") if path.is_file())

    def test_unset_as_non_root_stops_before_pl_01_without_running_anything(self):
        result = self.phase()
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn("RT_BECOME=none", result.stderr)
        self.assertEqual(self.results(), {"PL-00": "FAIL"})
        self.assertEqual(self.calls(), [])
        self.assertIn("PL-00", (self.run_dir / "provision-local/summary.md").read_text())

    def test_none_has_no_failing_check(self):
        self.phase(RT_BECOME="none")
        results = self.results()
        self.assertNotIn("FAIL", results.values(), results)
        for check in ("PL-01", "PL-02", "PL-03", "PL-05", "PL-06", "PL-09", "PL-10"):
            self.assertEqual(results[check], "PASS", check)
        for check in ("PL-07", "PL-08", "PL-11"):
            self.assertEqual(results[check], "SKIP", check)
        self.assertEqual(results["PL-04"], "MANUAL")
        calls = self.calls()
        for line in calls[:3]:
            self.assertTrue(line.endswith("--no-ask-become-pass"), line)

    def test_phase_exit_status_is_zero_when_all_checks_pass(self):
        result = self.phase(RT_BECOME="none")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)

    def test_file_adds_the_password_file_cases(self):
        result = self.phase(RT_BECOME=f"file:{self.password_file}", RT_SUDO_PASSWORD_FILE=str(self.password_file))
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        results = self.results()
        for check in ("PL-01", "PL-02", "PL-03", "PL-05", "PL-06", "PL-07", "PL-08", "PL-09", "PL-10", "PL-11"):
            self.assertEqual(results[check], "PASS", (check, results))
        self.assertTrue(self.calls()[0].endswith(f"-- --become-password-file {self.password_file}"))

    def test_no_password_or_file_content_reaches_the_run_directory(self):
        self.phase(RT_BECOME=f"file:{self.password_file}", RT_SUDO_PASSWORD_FILE=str(self.password_file))
        text = self.run_files_text()
        self.assertNotIn(SECRET, text)
        self.assertIn("typed: ***", (self.run_dir / "provision-local/logs/PL-11.pty.log").read_text())
        self.assertIn("sudo password: asking for it (non-root run", text)
        self.assertFalse(list(self.run_dir.rglob("pw")), "the password file must not be copied")

    def test_password_file_inside_the_run_directory_is_refused(self):
        inside = self.run_dir / "pw"
        self.run_dir.mkdir()
        inside.write_text(SECRET)
        result = self.phase(RT_BECOME=f"file:{inside}")
        self.assertEqual(result.returncode, 1)
        self.assertEqual(self.results(), {"PL-00": "FAIL"})
        self.assertEqual(self.calls(), [])

    def test_unreadable_prompt_password_file_fails_pl_11_only(self):
        result = self.phase(RT_BECOME="none", RT_SUDO_PASSWORD_FILE=str(self.secret_dir / "missing"))
        self.assertEqual(result.returncode, 1)
        results = self.results()
        self.assertEqual(results["PL-11"], "FAIL")
        self.assertEqual(results["PL-06"], "PASS")

    def test_root_keeps_the_previous_behavior(self):
        result = self.phase(uid=0)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        results = self.results()
        self.assertEqual([results[c] for c in ("PL-01", "PL-02", "PL-03")], ["PASS"] * 3)
        for check in ("PL-05", "PL-06", "PL-07", "PL-08", "PL-09", "PL-10", "PL-11"):
            self.assertEqual(results[check], "SKIP", check)
        for line in self.calls():
            self.assertNotIn("become", line)
            self.assertNotIn("-K", line)


class NottyTests(unittest.TestCase):
    PROBE = ("import os,sys\n"
             "try:\n    os.close(os.open('/dev/tty', os.O_RDWR)); sys.stdout.write('tty')\n"
             "except OSError:\n    sys.stdout.write('notty')\n")

    def notty(self, *command, **kwargs):
        return subprocess.run([sys.executable, "-I", NOTTY, "--", *command],
                              capture_output=True, text=True, timeout=15, **kwargs)

    def test_exit_status_is_propagated(self):
        for code in (0, 3, 42):
            with self.subTest(code=code):
                self.assertEqual(self.notty(sys.executable, "-c", f"raise SystemExit({code})").returncode, code)

    def test_missing_command_and_usage_errors(self):
        self.assertEqual(self.notty("/nonexistent/command").returncode, 127)
        self.assertEqual(subprocess.run([sys.executable, "-I", NOTTY, "--"], capture_output=True).returncode, 125)

    def test_stdin_is_empty(self):
        result = self.notty(sys.executable, "-c", "import sys; sys.stdout.write(repr(sys.stdin.read()))",
                            input="typed text")
        self.assertEqual(result.stdout, "''")

    def test_child_has_no_controlling_terminal_even_when_the_caller_has_one(self):
        with tempfile.TemporaryDirectory() as directory:
            def probe(*command):
                log = Path(directory) / "pty.log"
                subprocess.run([sys.executable, "-I", PTYCTL, "--log", str(log), "--", *command],
                               capture_output=True, text=True, timeout=15, check=True)
                return log.read_text().strip()
            self.assertEqual(probe(sys.executable, "-c", self.PROBE), "tty")
            self.assertEqual(probe(sys.executable, "-I", NOTTY, "--", sys.executable, "-c", self.PROBE), "notty")

    def test_helper_becomes_the_command_when_setsid_is_possible(self):
        process = subprocess.Popen([sys.executable, "-I", NOTTY, "--", "sh", "-c", "echo $$"],
                                   stdout=subprocess.PIPE, text=True)
        out, _ = process.communicate(timeout=15)
        self.assertEqual(int(out), process.pid)

    def test_group_leader_fallback_propagates_status_and_leaves_no_orphan(self):
        # A new session makes the helper a process group leader, so setsid is refused.
        process = subprocess.run([sys.executable, "-I", NOTTY, "--", sys.executable, "-c", "raise SystemExit(7)"],
                                 start_new_session=True, timeout=15)
        self.assertEqual(process.returncode, 7)
        with tempfile.TemporaryDirectory() as directory:
            pid_file = Path(directory) / "pid"
            child = f"import os,time; open({str(pid_file)!r},'w').write(str(os.getpid())); time.sleep(60)"
            helper = subprocess.Popen([sys.executable, "-I", NOTTY, "--", sys.executable, "-c", child],
                                      start_new_session=True)
            for _ in range(100):
                if pid_file.exists() and pid_file.read_text():
                    break
                time.sleep(0.05)
            child_pid = int(pid_file.read_text())
            helper.send_signal(signal.SIGTERM)
            self.assertEqual(helper.wait(timeout=10), 128 + signal.SIGTERM)
            for _ in range(100):
                try:
                    os.kill(child_pid, 0)
                except ProcessLookupError:
                    break
                time.sleep(0.05)
            else:
                self.fail("the command outlived the helper")


class SecretStepTests(unittest.TestCase):
    ECHO_BACK = ("import sys\nsys.stdout.write('Password: '); sys.stdout.flush()\n"
                 "import os\nline = sys.stdin.readline().rstrip('\\n')\nprint('got ' + line)\n"
                 "raise SystemExit(0 if line == os.environ['EXPECTED'] else 9)\n")

    def pty(self, directory, secret_file):
        log = Path(directory) / "session.log"
        result = subprocess.run(
            [sys.executable, "-I", PTYCTL, "--log", str(log), "--step", "wait:Password:5",
             "--step", f"secret:{secret_file}", "--step", "exit:5", "--",
             sys.executable, "-c", self.ECHO_BACK],
            capture_output=True, text=True, timeout=20, env={**os.environ, "EXPECTED": SECRET})
        return result, log

    def test_secret_is_typed_without_echo_and_never_recorded(self):
        with tempfile.TemporaryDirectory() as directory:
            secret_file = Path(directory) / "pw"
            secret_file.write_text(SECRET + "\n")
            result, log = self.pty(directory, secret_file)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertEqual(json.loads(result.stdout)["exit"], 0)
            for text in (result.stdout, result.stderr, log.read_text()):
                self.assertNotIn(SECRET, text)
            self.assertIn("got ***", log.read_text())
            self.assertNotIn(str(SECRET), json.dumps(json.loads(result.stdout)))

    def test_missing_or_empty_secret_file_is_a_usage_error(self):
        with tempfile.TemporaryDirectory() as directory:
            empty = Path(directory) / "empty"
            empty.write_text("\n")
            for path in (Path(directory) / "missing", empty):
                with self.subTest(path=path.name):
                    result, _ = self.pty(directory, path)
                    self.assertEqual(result.returncode, 2)
                    self.assertNotIn(SECRET, result.stderr)

    def test_secret_split_across_reads_is_masked(self):
        spec = importlib.util.spec_from_file_location("ptyctl_under_test", PTYCTL)
        module = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(module)
        with tempfile.TemporaryDirectory() as directory:
            session = module.Session.__new__(module.Session)
            session.log = open(Path(directory) / "log", "w")
            session.buffer, session.pending, session.secrets = "", "", [SECRET]
            stderr, sys.stderr = sys.stderr, io.StringIO()
            try:
                for chunk in ("got s3cr", "3t-Pa55", "word and more", " s3cr"):
                    session.record(chunk)
                session.flush_pending()
            finally:
                sys.stderr = stderr
            session.log.close()
            written = (Path(directory) / "log").read_text()
        self.assertEqual(written, "got *** and more s3cr")
        self.assertEqual(session.buffer, written)


if __name__ == "__main__":
    unittest.main()
