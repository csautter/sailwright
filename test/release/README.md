# Release test kit

Scripted host checks for a release candidate on macOS, Linux and Windows. They
complement the [deterministic E2E scenarios](../../docs/testing-workflows.md#deterministic-e2e-scenarios):
scenarios cover repeatable VM workflows, while this kit adds what a scenario cannot
express, such as Ctrl+C in a real terminal, two concurrent CLI processes, gateway
restarts with different approval modes, and evidence from hypervisor tools.

The kit is built for supervised runs. Each **phase** is one command that a human
reviews and approves once, instead of approving every single command:

```bash
cp test/release/release.env.example test/release/release.env   # adjust
bash test/release/unix.sh preflight kit cli                    # macOS / Linux
```

```powershell
Copy-Item test\release\release.env.ps1.example test\release\release.env.ps1
powershell -NoProfile -ExecutionPolicy Bypass -File test\release\windows.ps1 preflight kit cli
```

See the [release testing runbook](../../docs/release-testing.md) for the working
protocol, where each kind of check must run, and known pitfalls.

## Phases

| Phase | Changes | Needs |
| --- | --- | --- |
| `preflight` | nothing | records host, tools, commit, existing VMs |
| `kit` | `dist/` | Go; builds the CLI and gateway with a local version, runs unit, race and fixture tests |
| `cli` | temp dirs only | read-only CLI and gateway surface, update settings, config validation |
| `selfupdate` | temp dirs only | network; `RT_RELEASE_TAG` / `RT_UPDATE_FROM` for released versions |
| `install` | **host** | disposable VM (`RT_DISPOSABLE=1`); installers and `sailwright install` |
| `provision-local` | **host** | disposable VM; full bundled setup: check, apply, idempotent re-run, and the [sudo password cases](#sudo-password-in-provision-local) (non-root) |
| `provision-interactive` | **host** | run by the human in a terminal: sudo password prompts (macOS/Linux) |
| `hyperv-verify` | nothing | Windows, after `install --hyperv` and a restart |
| `netclass` | **libvirt network** | disposable Linux VM with libvirtd; IPv6 NAT classification, restores the network |
| `interrupt` | run dir | Packer and QEMU; real Ctrl+C through a pseudo-terminal (macOS/Linux) |
| `build` | run dir | hypervisor; full headless build, markers, interrupted OCI pull |
| `vm` | VMs it creates | hypervisor; E2E scenarios, identity, lock contention, network mode |
| `gateway` | VMs it creates | hypervisor, `sshpass` (macOS/Linux); a private gateway on port `RT_GATEWAY_PORT` |
| `cleanup` | nothing, unless `RT_CLEANUP_APPLY=1` | verifies that no VM or process of the run is left; on Windows removes [leftovers of the run](#windows-reruns-leftovers-and-reports) on request |
| `report` | run dir | combines the phase summaries into `report.md`, on Windows also [across run directories](#windows-reruns-leftovers-and-reports) |

By default the build, VM and gateway phases use an isolated app-data directory
under the run directory (`DEV_ALCHEMY_APP_DATA_DIR`), so cached images and VM
bundles of the operator are not touched. Hypervisor VM names are still global:
every phase that creates a VM first checks that the target does not exist.
`RT_APPDATA=default` uses the normal directories instead.

Invocation `RT_*` settings override `release.env`, including explicit empty values.
Use a separate `RT_RUN_DIR` for a second target and clear target-specific pull and
guard settings when switching hypervisors.

### Sudo password in `provision-local`

`sailwright provision local` decides up front how it gets the sudo password: a
non-root run asks in a terminal and stops without one. The kit has no terminal,
so a non-root `provision-local` needs `RT_BECOME` (root needs nothing):

| `RT_BECOME` | PL-01..03 run with |
| --- | --- |
| `none` | `--no-ask-become-pass` (disposable VM with passwordless sudo) |
| `file:/abs/path` | `-- --become-password-file /abs/path` (regular file, mode 0600 or 0400, outside the run directory) |
| unset or invalid, non-root | the phase stops before PL-01: one `PL-00` failure with the instructions |

The kit passes only the path of the `RT_BECOME` file to Ansible. Both password
files (`RT_BECOME=file:` and `RT_SUDO_PASSWORD_FILE`) must resolve to a regular
file with mode `0600` or `0400`. Any other mode, including an executable bit, is
refused, because Ansible runs executable password files and reports their
output. Keep both files outside the run directory. The kit refuses a file when
the run directory is an ancestor of its location or of its resolved target,
compared by device and inode, so symlinked or differently cased spellings of
the run directory are refused too. For a non-root run, an unusable `RT_BECOME`
file or `RT_SUDO_PASSWORD_FILE` stops the phase with one `PL-00` failure before
PL-01, so nothing runs; root runs skip PL-11 and ignore `RT_SUDO_PASSWORD_FILE`.

PL-01 through PL-03 use the configured setup playbook. For PL-05 through PL-11,
the kit generates a check-mode playbook with one unprivileged localhost task.
Every non-root command in this phase clears `ANSIBLE_BECOME_PASSWORD_FILE`,
`ANSIBLE_BECOME_PASS` and `ANSIBLE_SUDO_PASS` before applying that check's
credential settings. It also sets `ANSIBLE_BECOME_ASK_PASS=False`, which takes
precedence over `become_ask_pass` in `ansible.cfg`, so an inherited ask default
cannot make Ansible prompt; only sailwright's own decision does. `ANSIBLE_CONFIG`
and the repository's `ansible.cfg` stay in effect. Root runs are unchanged.

| ID | Case | Expected |
| --- | --- | --- |
| PL-05 | no terminal, no password option | refusal naming `--become-password-file`, `ANSIBLE_BECOME_PASSWORD_FILE`, `--no-ask-become-pass`, `approve-sudo`; no Ansible run |
| PL-06 | no terminal, `--no-ask-become-pass` | `sudo password: not asked`, run ok |
| PL-07 | no terminal, `-- --become-password-file` (`RT_BECOME=file:`) | `supplied through --become-password-file`, run ok |
| PL-08 | no terminal, `ANSIBLE_BECOME_PASSWORD_FILE` (`RT_BECOME=file:`) | `supplied through ANSIBLE_BECOME_PASSWORD_FILE`, run ok |
| PL-09 | `-K --no-ask-become-pass` | combination error |
| PL-10 | `-K`, no terminal | error: needs an interactive terminal |
| PL-11 | automatic prompt in a pseudo-terminal (`RT_SUDO_PASSWORD_FILE`) | `sudo password: asking for it`, password typed, run ok |

"No terminal" holds even when the kit itself runs in one: `lib/notty.py` starts the
command in a new session, so `/dev/tty` cannot be opened (Linux and macOS alike,
no `setsid` command needed). PL-11 uses the first line of the mode 0600 or 0400
`RT_SUDO_PASSWORD_FILE` at either the `BECOME password:` or `SUDO password:`
prompt. `ptyctl.py` types it without echo and masks it in the transcript.

If `RT_SUDO_PASSWORD_FILE` is unset, PL-11 is skipped and PL-12 supplies a
command in `manual.txt`. Run it as a non-root user in a real foreground
terminal. It invokes `provision local --check --yes` with the generated
playbook, no ask flags or supplied credentials, and the same
`ANSIBLE_BECOME_ASK_PASS=False` override. Verify the
`sudo password: asking for it (non-root run …)` line and the password prompt,
enter the password, and verify a successful `PLAY RECAP`. PL-04 points to the
separate PI-01 full setup check, which passes `-K` explicitly. Root runs skip
PL-05 through PL-11.

On Windows the `cli` phase checks that `provision local --no-ask-become-pass` and
`provision local -K` are refused with the local-Windows message (CLI-17, CLI-18).

### Windows host prerequisites

Install these before `kit`. Preflight checks the OpenSSH client (PRE-13) and a stale
`vendor/` (PRE-14), but not the rest:

- PowerShell 7 (`pwsh`) on `PATH`: the self-update fixture tests (KIT-06) start it.
- Pester 5 or later for KIT-07 (`Install-Module Pester -MinimumVersion 5.0 -Scope CurrentUser`).
- A real Python 3, not the Microsoft Store alias, and `sh` from Git for Windows
  (`C:\Program Files\Git\usr\bin`) on `PATH` for KIT-04 and KIT-06.
- No other gateway listening on `127.0.0.1:7391` (for example a `sailwright-gateway
  dev` session for an agent): a gateway lock test in KIT-04 fails while one runs.
  Stop it for the `kit` phase.
- The Windows OpenSSH client capability (`Add-WindowsCapability -Online -Name
  OpenSSH.Client~~~~0.0.1.0`): `TestVMAccess` needs `ssh.exe` and `scp.exe` together
  in `C:\Windows\System32\OpenSSH`.
- An `origin` remote that fetches without a prompt (PRE-08). Without a GitHub SSH
  key, use the HTTPS URL.
- Disposable VM guests: about 80 GB of free disk for `install`, the build cache and
  one VM.

## Results

Each phase writes `test/release/out/<host>-<date>/<phase>/`:

- `summary.md`: one row per check with `PASS`, `FAIL`, `SKIP` or `MANUAL`;
- `results.tsv`: the same as tab-separated values;
- `logs/<ID>.log`: command, exit status and redacted output of each check;
- `manual.txt`: steps that only a human can perform or judge;
- `e2e-<ID>/`: reports of E2E scenarios run by the phase.

### Windows: reruns, leftovers and reports

- `RT_RUN_DIR` and `RT_APPDATA` must be absolute paths; the kit stops before
  writing anything otherwise.
- `vm` and `gateway` first check that the app data holds the build of `RT_TARGET`
  (VM-00, GW-00) and name the run directories that have one. `RT_APPDATA=reuse`
  takes the app data of the newest other run directory next to `RT_RUN_DIR` that
  built the target, so a rerun in a fresh run directory needs no copied path.
- The kit points `TEMP` and `TMP` of the CLI, the E2E runner and the gateway into
  `<run dir>\tmp`, where Packer and Vagrant put Hyper-V scratch VMs and disks.
  `build`, `vm` and `gateway` record every process the kit starts, with its start
  time (`processes-started.tsv`), and in an elevated shell the Hyper-V VMs that
  exist before the run creates any (`vm-inventory-before.json`). `cleanup` runs
  first in its phase and reports what the run left: recorded Packer, Vagrant,
  Ruby and `vmconnect` processes that still run, for example Packer and its
  console window after a cancelled build (CL-04; such processes that started
  after the run directory but are not recorded fail CL-04b and are left alone), Hyper-V VMs created later and missing from the inventory whose files
  all lie in the run directory (CL-05, elevated shell), and VM disks in the run's
  `tmp` (CL-06). With `RT_CLEANUP_APPLY=1` (elevated, as the build ran) it stops
  those processes, turns off and removes those VMs by id, and deletes `tmp` once
  a complete Hyper-V inventory (checkpoint, parent and DVD images included; any
  unreadable VM storage keeps it) shows that no VM uses it. A VM in the run directory without a recorded inventory is
  reported for removal by hand. During BLD-07 an elevated kit saves console
  screenshots of the build VM (`build\logs\BLD-07.screens`, BLD-07s). The
  default app data and an app data outside the run directory (also with
  `RT_APPDATA=reuse`) are shared and never cleaned.
  `RT_CLEANUP_SOURCE=<run dir>` cleans the leftovers of an earlier run directory
  and writes the results into the current one.
- PRE-11b reports a registered Hyper-V Vagrant box without its VM apart from
  PRE-11 (elevated shell).
- `report` with `RT_REPORT_RUNS=run-c;run-d` (`;`-separated, oldest first, names
  next to `RT_RUN_DIR` or absolute paths) writes one `report.md` into `RT_RUN_DIR`:
  the last run of each phase counts, earlier runs are listed as superseded, and
  the current run comes last. Every summary records its provenance (product tree
  of the checkout, without `test/` and `docs/`, and `RT_TARGET`) and the hash of
  the binaries under test (only `preflight` may lack it); summaries of another
  provenance or binary, or from an older kit, are listed as not counted.
- For the manual approval checks (GW-30), `gateway-manual.ps1` starts a gateway
  from `dist\` in the foreground with a new state directory outside the checkout,
  pins the binary, warns about another `sailwright-gateway` on `PATH` and prints
  the client settings. `-Legacy` prepares a legacy isolated state directory.
  The helper functions have offline Pester tests in `tests/rt.Tests.ps1`, run by
  the `Test Windows Release Kit` workflow under PowerShell 5.1 and 7.

Guest passwords are redacted before anything is written, and checks refuse
commands with `--show-password`. Check IDs match the release test plans.

## Writing checks

`lib/rt.sh` (Bash 3.2+) and `lib/rt.ps1` (PowerShell 5.1+) provide the same
helpers: a check has an ID, a description, the command and its expectations
(exit status, regexes, a JSON predicate, a timeout). `lib/ptyctl.py` runs a
command in a pseudo-terminal and presses Ctrl+C at defined points:

```bash
python3 test/release/lib/ptyctl.py --log build.log \
  --step 'wait:(?i)downloading:600' --step intr --step exit:30 -- \
  sailwright build ubuntu --arch arm64 --headless
```

`--step secret:FILE` types the first line of FILE and Enter without echo and masks
it in the transcript, so a password never reaches a log. `lib/notty.py -- CMD...`
runs CMD without a controlling terminal and with empty stdin.

The PTY helper keeps its JSON summary on stdout and writes the terminal transcript
to stderr as well as `--log`, so output assertions and JSON checks can be combined.
It provides a 24-row, 120-column terminal so progress renderers behave normally.
Run the offline Unix helper regressions with
`python3 -I -m unittest discover -s test/release/tests -v` (also run by `kit` and CI).

Prefer a YAML scenario under `test/e2e/scenarios` when a check fits its step
model; add a phase check only for what scenarios cannot express.
