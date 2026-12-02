#!/usr/bin/env python3
"""Run a command without a controlling terminal and with stdin from /dev/null.

  notty.py -- COMMAND [ARG...]

The command starts in a new session, so opening /dev/tty fails even when the
caller itself runs in a terminal. Redirecting stdin alone is not enough for
programs that also look for the controlling terminal (such as the sudo password
decision of `sailwright provision local`). setsid(1) is not available on macOS
and forks when the caller leads its process group, which loses the exit status;
this helper behaves the same on Linux and macOS.

Normally the helper becomes the command (setsid, then exec), so signals, the
exit status and process ownership are the command's own and nothing is left
behind. If setsid is refused because the caller leads its process group, the
helper runs the command in a forked child, forwards TERM, INT and HUP to it and
exits with its status (128 + signal number when it was killed by a signal).
Exit status 125 means a usage error, 127 that the command cannot be run.
"""

import os
import signal
import sys


def main(argv):
    command = argv[1:]
    if command[:1] == ["--"]:
        command = command[1:]
    if not command:
        print("usage: notty.py -- COMMAND [ARG...]", file=sys.stderr)
        return 125

    devnull = os.open(os.devnull, os.O_RDONLY)
    os.dup2(devnull, 0)
    if devnull != 0:
        os.close(devnull)

    try:
        os.setsid()
    except PermissionError:
        return run_in_child(command)
    return exec_command(command)


def exec_command(command):
    try:
        os.execvp(command[0], command)
    except OSError as error:
        print(f"notty: cannot run {command[0]}: {error}", file=sys.stderr)
    return 127


def run_in_child(command):
    pid = os.fork()
    if pid == 0:
        try:
            os.setsid()
        except OSError as error:
            print(f"notty: cannot start a new session: {error}", file=sys.stderr)
            os._exit(125)
        os._exit(exec_command(command))

    def forward(signum, _frame):
        try:
            os.kill(pid, signum)
        except ProcessLookupError:
            pass

    for signum in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
        signal.signal(signum, forward)
    while True:
        try:
            _, status = os.waitpid(pid, 0)
        except InterruptedError:
            continue
        break
    if os.WIFSIGNALED(status):
        return 128 + os.WTERMSIG(status)
    return os.WEXITSTATUS(status)


if __name__ == "__main__":
    sys.exit(main(sys.argv))
