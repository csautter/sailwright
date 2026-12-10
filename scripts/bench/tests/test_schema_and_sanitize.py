from __future__ import annotations

import json
import socket
import unittest
from pathlib import Path

from scripts.bench.sanitize import Sanitizer
from scripts.bench.schema import (
    ANNOTATIONS,
    KEYWORDS,
    SchemaError,
    check_schema,
    result_schema,
    validate,
    validate_result,
)
from scripts.bench.tests.fake_adapters import PLANTED_HOME, PLANTED_HOST, PLANTED_USER


class ValidatorTest(unittest.TestCase):
    def test_types(self) -> None:
        self.assertEqual(validate(1, {"type": "integer"}), [])
        self.assertTrue(validate(True, {"type": "integer"}))
        self.assertTrue(validate(1.5, {"type": "integer"}))
        self.assertEqual(validate(1.5, {"type": "number"}), [])
        self.assertTrue(validate(False, {"type": "number"}))
        self.assertEqual(validate(None, {"type": ["integer", "null"]}), [])
        self.assertTrue(validate("x", {"type": ["integer", "null"]}))

    def test_object_keywords(self) -> None:
        schema = {
            "type": "object",
            "required": ["a"],
            "additionalProperties": False,
            "properties": {"a": {"type": "string", "pattern": "^x+$"}, "b": {"minimum": 2}},
        }
        self.assertEqual(validate({"a": "xx", "b": 3}, schema), [])
        self.assertTrue(validate({"b": 3}, schema))
        self.assertTrue(validate({"a": "y"}, schema))
        self.assertTrue(validate({"a": "x", "b": 1}, schema))
        self.assertTrue(validate({"a": "x", "c": 1}, schema))
        typed_extra = {"type": "object", "additionalProperties": {"type": "string"}}
        self.assertEqual(validate({"k": "v"}, typed_extra), [])
        self.assertTrue(validate({"k": 1}, typed_extra))
        named = {"type": "object", "propertyNames": {"pattern": "^[a-z]+$"}}
        self.assertEqual(validate({"ok": 1}, named), [])
        self.assertTrue(validate({"Not ok": 1}, named))

    def test_items_enum_const(self) -> None:
        self.assertTrue(validate([1, "a"], {"type": "array", "items": {"type": "integer"}}))
        self.assertTrue(validate("c", {"enum": ["a", "b"]}))
        self.assertEqual(validate(1, {"const": 1}), [])
        self.assertTrue(validate(True, {"const": 1}))

    def test_result_schema_uses_only_the_supported_subset(self) -> None:
        schema = result_schema()
        check_schema(schema)
        with self.assertRaises(SchemaError):
            check_schema({"type": "object", "oneOf": []})

        def walk(node: dict) -> None:
            self.assertLessEqual(set(node), KEYWORDS | ANNOTATIONS)
            for sub in node.get("properties", {}).values():
                walk(sub)
            if isinstance(node.get("additionalProperties"), dict):
                walk(node["additionalProperties"])
            if "items" in node:
                walk(node["items"])

        walk(schema)

    def test_schema_version_and_required_fields(self) -> None:
        schema = result_schema()
        self.assertEqual(schema["properties"]["schema_version"], {"const": 1, "description": schema["properties"]["schema_version"]["description"]})
        for key in (
            "schema_version", "study", "subject", "host", "environment", "accelerator", "variant",
            "metrics", "validity", "run_id", "repetition", "git_commit", "exit_code", "raw_log",
            "n_reps", "single_sample",
        ):
            self.assertIn(key, schema["required"])
        self.assertEqual(schema["properties"]["environment"], {"enum": ["host", "container"]})

    def test_apt_proxy_mode_is_optional_and_has_a_closed_enum(self) -> None:
        path = Path(__file__).parent / "fixtures" / "results" / "results-n1.jsonl"
        row = json.loads(path.read_text().splitlines()[0])
        self.assertNotIn("apt_proxy", row)
        self.assertEqual(validate_result(row), [])
        for mode in ("off", "cold", "warm"):
            self.assertEqual(validate_result({**row, "apt_proxy": mode}), [])
        self.assertTrue(validate_result({**row, "apt_proxy": "hot"}))


class SanitizerTest(unittest.TestCase):
    def setUp(self) -> None:
        self.s = Sanitizer(hostnames=[PLANTED_HOST], usernames=[PLANTED_USER], home_dirs=[PLANTED_HOME])

    def test_scrubs_identifiers(self) -> None:
        cases = {
            "pushed to 203.0.113.7 ok": "pushed to <ip> ok",
            "listen [2001:db8::1]:8080": "listen [<ip>]:8080",
            "link fe80::1%eth0 up": "link <ip> up",
            "mapped ::ffff:203.0.113.7.": "mapped <ip>.",
            "mac 52:54:00:12:34:56": "mac <mac>",
            "built on bench-host-example today": "built on <host> today",
            "BENCH-HOST-EXAMPLE.example.lan": "<host>",
            "nas.local share": "<host> share",
            "user exampleuser@<host>": "user <user>@<host>",
            "cache in /home/exampleuser/.cache/x": "cache in <home>/.cache/x",
            "file /var/tmp/sailwright/out.img missing": "file <path> missing",
            "see ~/images/disk.qcow2": "see <path>",
            "at C:\\Users\\someone\\disk.vhdx": "at <path>",
            "share \\\\server\\images\\a.iso": "share <path>",
        }
        for raw, expected in cases.items():
            with self.subTest(raw=raw):
                self.assertEqual(self.s.text(raw), expected)

    def test_keeps_harmless_text(self) -> None:
        for text in (
            "1.11.2", "QEMU emulator version 9.2.0", "12:03:37", "2026-12-05T12:03:37Z",
            "50 MB/s", "and/or", "tcp/ip", "https://example.com/docs", "sha256:" + "a" * 64, "kvm", "10.0.22631.1",
            "std::vector", "ratio 3/4",
        ):
            with self.subTest(text=text):
                self.assertEqual(self.s.text(text), text)

    def test_dotted_quads_marked_as_versions_are_kept(self) -> None:
        for text in (
            "v1.2.3.4", "V1.2.3.4", "version 1.2.3.4", "Version: 1.2.3.4", "ver=1.2.3.4",
            "1.2.3.4-rc1", "1.2.3.4+build5", "1.2.3.4~beta", "tool v1.2.3.4-rc1",
        ):
            with self.subTest(text=text):
                self.assertEqual(self.s.text(text), text)

    def test_bare_dotted_quads_are_still_redacted(self) -> None:
        cases = {
            "1.2.3.4": "<ip>",
            "swtpm 0.10.1.4": "swtpm <ip>",
            "10.0.0.5": "<ip>",
            "ip=10.0.0.5": "ip=<ip>",
            "203.0.113.7.nip.io": "<ip>.nip.io",
            "10.0.0.5:/export": "<ip>:<path>",
            "10.0.0.5-10.0.0.9": "<ip>-<ip>",
            "dev1.2.3.4": "dev<ip>",
        }
        for raw, expected in cases.items():
            with self.subTest(raw=raw):
                self.assertEqual(self.s.text(raw), expected)

    def test_version_suffix_must_look_like_a_release_tag(self) -> None:
        for text in ("1.2.3.4-beta", "1.2.3.4-alpha2", "1.2.3.4-dev", "10.0.22631.1-1", "1.2.3.4+anything", "1.2.3.4~x", "v1.2.3.4-1"):
            with self.subTest(text=text):
                self.assertEqual(self.s.text(text), text)
        cases = {"10.0.0.5-eth0": "<ip>-eth0", "10.0.0.5-devel": "<ip>-devel", "10.0.0.5-br0 up": "<ip>-br0 up"}
        for raw, expected in cases.items():
            with self.subTest(raw=raw):
                self.assertEqual(self.s.text(raw), expected)

    def test_addresses_with_numeric_or_port_suffixes_are_redacted(self) -> None:
        cases = {
            "10.0.0.5-22": "<ip>-22",
            "192.168.1.1-2": "<ip>-2",
            "range 192.0.2.1-254": "range <ip>-254",
            "10.0.0.5:22": "<ip>:22",
            "ssh 192.0.2.7:2222 up": "ssh <ip>:2222 up",
            "10.0.0.5-22:8080": "<ip>-22:8080",
        }
        for raw, expected in cases.items():
            with self.subTest(raw=raw):
                self.assertEqual(self.s.text(raw), expected)

    def test_tool_versions_survive(self) -> None:
        for text in (
            "1.11.2-1", "8.2.2+ds-0ubuntu1", "v1.1.8", "8.2.2 (Debian 1:8.2.2+ds-0ubuntu1)", "v1.16.3",
            "qemu-img version 9.2.0", "1:8.2.2+ds-0ubuntu1.4", "2.0.1-3build1",
        ):
            with self.subTest(text=text):
                self.assertEqual(self.s.text(text), text)

    def test_names_equal_to_placeholder_words_are_stable(self) -> None:
        s = Sanitizer(hostnames=["host", "path"], usernames=["user", "home", "jdoe"], home_dirs=["/home/user"])
        cases = {
            "run by user jdoe": "run by <user> <user>",
            "built on host": "built on <host>",
            "<home>/x": "<home>/x",
            "cache in /home/user/.cache": "cache in <home>/.cache",
            "file:///var/x and path": "file://<path> and <host>",
            "at 10.0.0.5 mac 52:54:00:12:34:56": "at <ip> mac <mac>",
        }
        for raw, expected in cases.items():
            with self.subTest(raw=raw):
                once = s.text(raw)
                self.assertEqual(once, expected)
                self.assertEqual(s.text(once), once)

    def test_names_next_to_angle_brackets_are_redacted(self) -> None:
        s = Sanitizer(hostnames=["buildbox", "host"], usernames=["jdoe", "user", "home"])
        cases = {
            "Author: Jane <jdoe@buildbox>": "Author: Jane <<user>@<host>>",
            "owner <jdoe>": "owner <<user>>",
            "on <buildbox>": "on <<host>>",
            "a<jdoe": "a<<user>",
            "jdoe>": "<user>>",
            "<JDOE@BUILDBOX>": "<<user>@<host>>",
            "<user> <host> <HOME> <path> <ip> <mac>": "<user> <host> <HOME> <path> <ip> <mac>",
        }
        for raw, expected in cases.items():
            with self.subTest(raw=raw):
                once = s.text(raw)
                self.assertEqual(once, expected)
                self.assertEqual(s.text(once), once)

    def test_sanitizing_twice_changes_nothing(self) -> None:
        s = Sanitizer(hostnames=["host", PLANTED_HOST], usernames=["user", "home", PLANTED_USER], home_dirs=[PLANTED_HOME])
        for raw in (
            "user exampleuser@bench-host-example in /home/exampleuser/x", "file:///var/lib/x", "-I/usr/include",
            "C:\\Users\\Some User\\AppData", "listen [2001:db8::1]:22", "10.0.0.5-eth0", "v1.2.3.4-rc1", "nas.local",
        ):
            with self.subTest(raw=raw):
                once = s.text(raw)
                self.assertEqual(s.text(once), once)

    def test_names_false_skips_only_name_replacement(self) -> None:
        s = Sanitizer(hostnames=["ubuntu"], usernames=["ubuntu", "root"], home_dirs=["/root"])
        self.assertEqual(s.text("Ubuntu 24.04.1 LTS"), "<host> 24.04.1 LTS")
        self.assertEqual(s.text("Ubuntu 24.04.1 LTS", names=False), "Ubuntu 24.04.1 LTS")
        self.assertEqual(s.text("root at /root/x via 10.0.0.5", names=False), "root at <home>/x via <ip>")

    def test_paths_after_flags_colons_and_file_urls(self) -> None:
        cases = {
            "cc -I/usr/include x.c": "cc -I<path> x.c",
            "-o/tmp/out": "-o<path>",
            "file:///var/lib/x": "file://<path>",
            "open file:///home/otheruser/notes.txt": "open file://<path>",
            "dir:/mnt/data": "dir:<path>",
            "ip:2001:db8::1": "ip:<ip>",
        }
        for raw, expected in cases.items():
            with self.subTest(raw=raw):
                self.assertEqual(self.s.text(raw), expected)

    def test_paths_with_spaces_are_redacted_whole(self) -> None:
        cases = {
            "at C:\\Users\\Some User\\AppData now": "at <path> now",
            "in /Users/Jane Doe/x ok": "in <path> ok",
            "see ~/My Images/disk.qcow2": "see <path>",
        }
        for raw, expected in cases.items():
            with self.subTest(raw=raw):
                self.assertEqual(self.s.text(raw), expected)

    def test_home_dir_matches_whole_path_components_only(self) -> None:
        s = Sanitizer(home_dirs=["/root", PLANTED_HOME])
        self.assertEqual(s.text("/root/x and /root"), "<home>/x and <home>")
        self.assertEqual(s.text("/rootfs/x"), "<path>")
        self.assertEqual(s.text(f"{PLANTED_HOME}2/x"), "<path>")
        self.assertNotIn("<home>", s.text(f"{PLANTED_HOME}2/x"))

    def test_nested_values_and_keys(self) -> None:
        out = self.s.sanitize({"bench-host-example": ["203.0.113.7", {"p": "/home/exampleuser"}], "n": 3, "b": True})
        self.assertEqual(out, {"<host>": ["<ip>", {"p": "<home>"}], "n": 3, "b": True})

    def test_local_host_defaults_include_this_machine(self) -> None:
        hostname = socket.gethostname()
        s = Sanitizer.for_local_host()
        if len(hostname) >= 3:
            self.assertNotIn(hostname, s.text(f"running on {hostname}"))


if __name__ == "__main__":
    unittest.main()
