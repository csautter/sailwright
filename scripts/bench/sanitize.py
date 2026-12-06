"""Central sanitization of the free-text fields of a result line.

Removes host names, user names, home directories, absolute paths, IPv4/IPv6
and MAC addresses from strings. The core applies it to every free-text field
of a result line (check details, subject descriptions, host CPU model and OS
release, tool versions, switch values) before the line is written.
Identifier fields (ids, names, dict keys) are not rewritten: the core
validates them against strict patterns instead.

A dotted quad such as ``1.2.3.4`` is redacted as an IPv4 address unless its
context marks it as a version: a ``v``/``V`` prefix, a preceding ``version``
or ``ver`` word (optionally followed by ``=``, ``:`` or spaces), or a
pre-release/build suffix: ``-rc1``, ``-alpha``, ``-beta2``, ``-pre``,
``-dev``, ``-snapshot``, ``-build3``, ``+anything`` or ``~anything``.
``10.0.0.5-eth0``, ``10.0.0.5-22`` (an address with a port range or a
Debian-style revision) and ``10.0.0.5:22`` are redacted. Versions with three
parts or fewer (``1.11.2-1``, ``8.2.2+ds-0ubuntu1``) are never addresses.

Sanitizing is idempotent: a name never matches inside a placeholder, so a
user called ``user`` or a host called ``host`` leaves ``<user>`` and
``<host>`` intact, and ``text(text(x)) == text(x)``. Only the placeholders
themselves are skipped: a real name next to an angle bracket, as in
``<jdoe@buildbox>``, is still redacted.
"""

from __future__ import annotations

import getpass
import ipaddress
import os
import platform
import re
import socket
from collections.abc import Iterable
from pathlib import Path
from typing import Any

HOST = "<host>"
USER = "<user>"
HOME = "<home>"
PATH = "<path>"
IP = "<ip>"
MAC = "<mac>"

_PATH_CHARS = r"[^\s'\"<>|;,()\[\]{}=]"
_WORD_CHARS = r"[^\s'\"<>|;,()\[\]{}=/\\]"
# A path continues over a space when the next word is itself followed by a
# separator ("/Users/Jane Doe/x", "C:\\Users\\Some User\\AppData").
_POSIX_TAIL = r"(?: " + _WORD_CHARS + r"+/" + _PATH_CHARS + r"*)*"
_WINDOWS_TAIL = r"(?: " + _WORD_CHARS + r"+[\\/]" + _PATH_CHARS + r"*)*"
_IPV6_CANDIDATE = re.compile(r"(?<![\w.])(?=[0-9A-Fa-f:.]*:[0-9A-Fa-f:.]*:)[0-9A-Fa-f:.]+(?:%[\w.-]+)?")
_IPV4 = re.compile(r"(?<![\d.])(?:\d{1,3}\.){3}\d{1,3}(?!\d)(?!\.\d)")
_VERSION_PREFIX = re.compile(r"(?:(?<![A-Za-z0-9])[vV]|(?<![A-Za-z0-9])(?:version|ver)(?:\s*[=:]\s*|\s+))$", re.IGNORECASE)
_VERSION_SUFFIX = re.compile(
    r"(?:-(?:rc|alpha|beta|pre|dev|snapshot|build)\d*(?![A-Za-z])|[+~](?!\d+\.\d)[A-Za-z0-9])",
    re.IGNORECASE,
)
_MAC = re.compile(r"(?<![0-9A-Fa-f:-])(?:[0-9A-Fa-f]{2}[:-]){5}[0-9A-Fa-f]{2}(?![0-9A-Fa-f:-])")
_FILE_URL = re.compile(r"(?i)\bfile://" + _PATH_CHARS + "+")
_WINDOWS_PATH = re.compile(r"(?<![\w])[A-Za-z]:[\\/]" + _PATH_CHARS + "*" + _WINDOWS_TAIL)
_UNC_PATH = re.compile(r"(?<![\w\\])\\\\[^\s\\]+\\" + _PATH_CHARS + "*" + _WINDOWS_TAIL)
_TILDE_PATH = re.compile(r"(?<![\w/])~[\w.-]*/" + _PATH_CHARS + "*" + _POSIX_TAIL)
_FLAG_PATH = re.compile(r"(?<![\w-])(-[A-Za-z])/" + _PATH_CHARS + "+" + _POSIX_TAIL)
_COLON_PATH = re.compile(r"(?<=:)/(?!/)" + _PATH_CHARS + "+" + _POSIX_TAIL)
_POSIX_PATH = re.compile(r"(?<![\w.:/~<>-])/" + _PATH_CHARS + "+" + _POSIX_TAIL)
_LOCAL_DOMAIN = re.compile(
    r"(?<![\w.-])[\w-]+(?:\.[\w-]+)*\.(?:local|lan|internal|localdomain|home\.arpa|corp|intranet)(?![\w-])",
    re.IGNORECASE,
)
_MIN_NAME_LEN = 3


# Existing placeholders are matched as their own alternative and kept as they
# are, so a user named "user" never turns "<user>" into "<<user>>", while a
# real name next to an angle bracket ("<jdoe@buildbox>") is still redacted.
_PLACEHOLDER = r"<(?:user|host|home|path|ip|mac)>"


def _word_pattern(words: Iterable[str]) -> re.Pattern[str] | None:
    unique = sorted({w for w in words if w and len(w) >= _MIN_NAME_LEN}, key=len, reverse=True)
    if not unique:
        return None
    alternation = "|".join(re.escape(w) for w in unique)
    return re.compile(
        rf"(?P<placeholder>{_PLACEHOLDER})|(?<![A-Za-z0-9])(?:{alternation})(?![A-Za-z0-9])", re.IGNORECASE
    )


def _replace_words(pattern: re.Pattern[str], placeholder: str, value: str) -> str:
    return pattern.sub(lambda m: m.group(0) if m.group("placeholder") else placeholder, value)


def _replace_ipv6(match: re.Match[str]) -> str:
    token = match.group(0)
    candidate = token
    while candidate:
        try:
            ipaddress.IPv6Address(candidate)
        except ValueError:
            if candidate[-1] in ".:":
                candidate = candidate[:-1]
                continue
            return token
        return IP + token[len(candidate):]
    return token


def _replace_ipv4(match: re.Match[str]) -> str:
    token = match.group(0)
    try:
        ipaddress.IPv4Address(token)
    except ValueError:
        return token
    text = match.string
    if _VERSION_PREFIX.search(text, 0, match.start()) or _VERSION_SUFFIX.match(text, match.end()):
        return token
    return IP


def _safe(fn) -> str:
    try:
        return fn() or ""
    except Exception:  # noqa: BLE001 - best effort discovery of local identifiers
        return ""


def local_hostnames() -> list[str]:
    names = {
        _safe(socket.gethostname),
        _safe(platform.node),
        os.environ.get("HOSTNAME", ""),
        os.environ.get("COMPUTERNAME", ""),
    }
    names |= {n.split(".", 1)[0] for n in names}
    return sorted(n for n in names if n)


def local_usernames() -> list[str]:
    names = {
        _safe(getpass.getuser),
        os.environ.get("USER", ""),
        os.environ.get("LOGNAME", ""),
        os.environ.get("USERNAME", ""),
        _safe(lambda: Path.home().name),
    }
    return sorted(n for n in names if n)


def local_home_dirs() -> list[str]:
    homes = {
        _safe(lambda: str(Path.home())),
        os.environ.get("HOME", ""),
        os.environ.get("USERPROFILE", ""),
    }
    return sorted(h.rstrip("/\\") for h in homes if h and h.rstrip("/\\"))


class Sanitizer:
    """Scrubs identifying data from strings and nested JSON-like values."""

    def __init__(
        self,
        hostnames: Iterable[str] = (),
        usernames: Iterable[str] = (),
        home_dirs: Iterable[str] = (),
    ) -> None:
        self.home_dirs = sorted({h for h in home_dirs if h}, key=len, reverse=True)
        # A home directory only matches as a whole path component: /root must not hit /rootfs.
        self._homes = (
            re.compile("(?:" + "|".join(re.escape(h) for h in self.home_dirs) + r")(?![A-Za-z0-9._-])")
            if self.home_dirs
            else None
        )
        self._hosts = _word_pattern(hostnames)
        self._users = _word_pattern(usernames)

    @classmethod
    def for_local_host(
        cls,
        extra_hostnames: Iterable[str] = (),
        extra_usernames: Iterable[str] = (),
        extra_home_dirs: Iterable[str] = (),
    ) -> Sanitizer:
        """Sanitizer for this machine's host names, user names and home directories."""
        return cls(
            hostnames=[*local_hostnames(), *extra_hostnames],
            usernames=[*local_usernames(), *extra_usernames],
            home_dirs=[*local_home_dirs(), *extra_home_dirs],
        )

    def text(self, value: str, names: bool = True) -> str:
        """Sanitize one string. ``names=False`` skips host/user name replacement only."""
        if self._homes is not None:
            value = self._homes.sub(HOME, value)
        value = _IPV6_CANDIDATE.sub(_replace_ipv6, value)
        value = _MAC.sub(MAC, value)
        value = _IPV4.sub(_replace_ipv4, value)
        value = _FILE_URL.sub("file://" + PATH, value)
        value = _WINDOWS_PATH.sub(PATH, value)
        value = _UNC_PATH.sub(PATH, value)
        value = _TILDE_PATH.sub(PATH, value)
        value = _FLAG_PATH.sub(lambda m: m.group(1) + PATH, value)
        value = _COLON_PATH.sub(PATH, value)
        value = _POSIX_PATH.sub(PATH, value)
        value = _LOCAL_DOMAIN.sub(HOST, value)
        if names and self._hosts is not None:
            value = _replace_words(self._hosts, HOST, value)
        if names and self._users is not None:
            value = _replace_words(self._users, USER, value)
        return value

    def sanitize(self, value: Any, names: bool = True) -> Any:
        """Return a copy of ``value`` with every string (and dict key) sanitized."""
        if isinstance(value, str):
            return self.text(value, names)
        if isinstance(value, dict):
            return {self.text(str(k), names): self.sanitize(v, names) for k, v in value.items()}
        if isinstance(value, (list, tuple)):
            return [self.sanitize(v, names) for v in value]
        return value
