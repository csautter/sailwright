# Release testing runbook

How to run the [release test kit](../test/release/README.md) against a release
candidate, and what earlier rounds taught us. The kit README describes the
phases and helpers; this page covers the working protocol, where each kind of
check must run, and the pitfalls that cost time before.

The kit complements, and does not replace, the unit tests and the
[deterministic E2E scenarios](testing-workflows.md#deterministic-e2e-scenarios).
Full VM lifecycle runs stay opt-in by design
([ADR 0007](adr/0007-manual-host-e2e-accepted-risk.md)); this runbook is how a
person or an agent performs them.

> The kit behavior described below (invocation settings overriding `release.env`,
> gateway directories outside the repository, case-insensitive UTM UUID
> checks) comes with the fixes in
> [#317](https://github.com/csautter/sailwright/pull/317). Until that is merged,
> older kit revisions behave differently.

## Where each check runs

| Goal | Where | Why |
| --- | --- | --- |
| Installers, `provision-local`, "fresh machine" checks (Homebrew, Java) | **Disposable VM only** (`RT_DISPOSABLE=1`; non-root `provision-local` also needs `RT_BECOME`) | They change the system and cannot be repeated on a used host. Never run them on a developer or operator machine. |
| VM lifecycle, builds, gateway, interrupts | **Physical host** with real hypervisors | A guest without hardware virtualization skips most of them. |
| Kit logic, parsers, offline helper tests, `cli`, parts of `preflight` | **Anywhere** | No host effects. |

A candidate is only fully covered when both kinds have run. Record which plans
were not run instead of leaving the gap implicit.

## Backfill missing release assets

Release Please runs one workflow at a time per branch. An active run keeps its
slot through binary publishing and verification, so newer pushes to `main`
wait. GitHub retains one pending run in the group and replaces it when another
push arrives.

- If GitHub still offers **Re-run failed jobs** on the original Release Please
  run, use it to resume publishing with the original release job's outputs.
  Runs started before the concurrency fix retain the old cancellation behavior.
  Keep `main` quiet while retrying one of those runs.
- Once the fix is on `main`, open **Actions → Release Binaries → Run workflow**,
  select the `main` branch, and enter the existing release tag as `version`
  (for example, `v1.2.3`). The build checks out that tag and the workflow runs
  on `refs/heads/main`, which gives the checksums signature the identity the
  installers expect.

Check **Publish release assets** and **Verify install script** for the backfill.
The Homebrew tap job refuses to downgrade a tap that already has a newer version.

## Protocol

1. **One phase per approval.** Show the exact command, run it, read
   `summary.md`, and only then ask for the next phase. Never combine phases
   that change the host.
2. **Fresh run directory for every rerun** (`RT_RUN_DIR`). Do not overwrite the
   evidence of a failed round; a fix is only credible next to the failure it
   fixes.
3. **Order:** `preflight`, `kit`, `cli`, then `interrupt`/`build`, `vm`,
   `gateway`, and always `cleanup` and `report` last.
4. **Triage before editing.** For every FAIL, open the single check log and
   decide: product bug, or kit/test assumption. Fix the cause, add a
   regression test where the product changed, and rerun the same phase.
5. **Rebuild after product changes.** `RT_VERSION` must name the commit the
   binaries were built from. Commits that only touch tests or the kit do not
   invalidate earlier product evidence; say so in the report.
6. **Do not weaken gates.** If `preflight` reports a path difference against
   the candidate branch because you are testing a fix branch, record it as
   such. Do not relax the check and do not call the result a pass for the
   unchanged candidate.
7. **Manual checks stay open until a human answers.** Collect the phase's
   `manual.txt` instructions in one message, wait, and record the answer
   verbatim. Never convert an unanswered or unrecalled check into a pass.
8. **Report.** Link every historical FAIL to the rerun that passes, list open
   items explicitly, and state whether the run is a validation of unchanged
   code or of a fix branch.

## Pitfalls seen so far

### Kit and settings

- Invocation settings win over `release.env`, including explicitly empty
  values (for example `RT_PULL_REF=` for a Tart pass). Use a separate
  `RT_RUN_DIR` and `RT_APPDATA` for a pass with a different target.
- Hypervisor VM names are global even though app data is isolated. Check what
  already exists, and never delete VMs the run did not create unless the owner
  said so explicitly.
- Do not kill processes by name. Filter by the run directory; a helper that
  matches its own `awk`/`grep` will cancel the run it is checking.
- Give long waits explicit deadlines. Packer and OCI steps can exceed the
  default check timeout.
- A PTY needs a real size (24x120). With 0x0 the progress bars never render
  and "wait for output" steps hang.
- Bash starts background helpers with SIGINT/SIGQUIT ignored, and children
  inherit that. A child that must react to Ctrl+C has to reset both to default.
- `jobs`/`wait` diagnostics from Bash can leak the sampler's source text into
  the next check. Reap background samplers explicitly.
- Do not time lock contention with a fixed sleep. The kit starts the competing
  command only after the holder record of the first one appears in the lock
  file, with an immediate lock timeout. Tart's `stop` (and sometimes Hyper-V's,
  about 3.6 s) can finish before that; VM-20 then reports `INCONCLUSIVE` as a
  skip, not a pass. Cover lock contention on a slower backend and record the
  limitation.
- A check with a skip path can pass vacuously. State in the check text what a
  skip proves.

### Sudo password in `provision-local`

- `sailwright provision local` decides about the sudo password before Ansible
  starts. A non-root run without a terminal stops, and one with a terminal
  prompts; the kit's output goes to a log, so the prompt would look like a
  hang. Set `RT_BECOME=none` (disposable VM with passwordless sudo) or
  `RT_BECOME=file:<abs path>` (sudo password in a regular file with mode 0600
  or 0400, outside the run directory) for a non-root user. Without it the phase stops before PL-01
  with a single `PL-00` failure that says so; root needs no setting.
- Both password files must be regular files with mode 0600 or 0400 and no
  executable bit; Ansible would run an executable file and log its output.
  Keep them outside the run directory. The kit refuses a file whose location
  or resolved target lies under the run directory, compared by device and
  inode, so aliases of the run directory are refused too. For a non-root run,
  an unusable file in either setting stops the phase with one `PL-00` failure
  before PL-01, so no setup run changes the host. Pass only the file
  path on the command line. The PTY helper types the first line of
  `RT_SUDO_PASSWORD_FILE` without echo and masks it in the transcript.
- Non-root runs add PL-05..PL-11 for the cases a person would otherwise try by
  hand (early refusal without a terminal, `--no-ask-become-pass`, a password
  file through `--become-password-file` and through `ANSIBLE_BECOME_PASSWORD_FILE`,
  `-K` combination and terminal errors, the automatic prompt). These checks use
  a generated check-mode playbook with one unprivileged localhost task. The
  setup playbook still runs in PL-01 through PL-03. PL-07 and PL-08 need
  `RT_BECOME=file:`, and PL-11 needs `RT_SUDO_PASSWORD_FILE`. List skipped
  automated cases as not run. Every non-root command, and the PL-12 command,
  sets `ANSIBLE_BECOME_ASK_PASS=False` so an inherited ask default in the
  environment or `ansible.cfg` cannot add a hidden prompt.
- When `RT_SUDO_PASSWORD_FILE` is unset, follow PL-12 in `manual.txt`. Run the
  supplied `provision local --check --yes` command in a real foreground
  terminal as non-root, with no ask flags or supplied credentials. Verify
  `sudo password: asking for it (non-root run …)`, enter the password at the
  prompt, and verify a successful `PLAY RECAP`. PL-04 still delegates the
  explicit `-K` check to PI-01.
- "Without a terminal" has to hold when the kit itself runs in a terminal, so
  `stdin </dev/null` is not enough: the product also opens the controlling
  terminal. The kit starts those cases through `lib/notty.py` (new session, no
  controlling terminal; works the same on Linux and macOS, where there is no
  `setsid` command). Every non-root check in `provision-local` clears
  `ANSIBLE_BECOME_PASSWORD_FILE`, `ANSIBLE_BECOME_PASS` and `ANSIBLE_SUDO_PASS`
  before applying the credential settings for that check.
- The Windows `cli` phase checks that `--no-ask-become-pass` and `-K` are
  refused for local Windows provisioning (CLI-17, CLI-18).

### UTM

- UTM's preference file can still list a registration for a moment after
  `delete`, while scripting no longer has it. Treat a short window as
  synchronization, not as a stuck orphan.
- UTM UUIDs are lower case in the CLI and upper case in `utmctl`; compare
  case-insensitively.
- UTM bundles live in the container's `Documents` directory, not under
  `DEV_ALCHEMY_APP_DATA_DIR`. A failed run can leave a bundle there; check
  before the next round.
- Shipped UTM templates default to Shared (NAT) networking, so new UTM VMs with
  default credentials no longer require `RT_ALLOW_INSECURE_CREDENTIALS=1`. To
  exercise the bridged guest-security guard on UTM, set
  `SAILWRIGHT_UTM_NETWORK_MODE=bridged` (existing bridged `.utm` bundles also
  remain guarded unless switched to Shared).

### Gateway

- The gateway refuses a state directory inside any git checkout, and its agent
  directory must not overlap the state directory. Create both outside the
  repository, with a short path (Unix socket paths are length-limited), and copy
  the evidence back afterwards (`gateway-evidence/` in the phase directory).
- On Windows, stop the gateway's whole process tree and wait for it to exit
  before starting the next gateway on the same state directory.
- Without a terminal, `--no-approvals` cannot confirm the binary
  interactively; pass `--binary-sha256`.
- Approval of VMs the gateway did not create applies in both `shared` and
  `isolated` mode (VM names are global). Releases before 0.27.0 skipped it
  with `isolated`, which a gateway with a legacy `data/app` directory selects
  by default; on such a build a "no approval needed" result says nothing about
  the feature.
- A grant belongs to the VM instance it was given for. After a recreate, the
  tunnel is refused again until `vm_info` is approved again.
- The typed `vm_create`, `vm_start` and `vm_provision` tools do not take the
  guest credential override. For a bridged target go through `run_cli`, which
  needs host approval (automatic only under `--bypass-approvals`).
- A tunnel request right after a recreate waits for the new guest to get an
  address and can outlast the client deadline. Wait for `vm info` through the
  CLI before probing for a refusal.
- Only an operator at a foreground terminal can approve. Say which request id
  to type, then verify in the audit log that the decision was recorded after
  the request, not just that the person replied.
- Check which `sailwright-gateway` is on `PATH`. An older installed build may
  lack subcommands such as `vm tunnel`; use the one under `dist/`.
- Hosts that run a gateway for MCP clients need `SAILWRIGHT_GATEWAY_DIR` set;
  the default `/run/sailwright-gateway` only exists in a devcontainer.

### Windows and Hyper-V

- A fresh `RT_RUN_DIR` has an empty isolated app-data directory, so the built box
  from `build` is missing; `vm` and `gateway` stop at VM-00 or GW-00. Rerun them
  with `RT_APPDATA=reuse` (or the `appdata` path of the run that did the build).
- `RT_RUN_DIR` and `RT_APPDATA` must be absolute paths; the Windows kit refuses
  relative ones before it writes anything.
- A registered Vagrant box without a VM makes `destroy list` report the target as
  `exists`; PRE-11b names such boxes. Confirm that `Get-VM` is empty, then remove
  the stale boxes with `vagrant box remove`.
- An ignored `vendor/` directory left by an older `go mod vendor` breaks every
  `go` call with "inconsistent vendoring" (PRE-14). Move it away before `kit`.
- The Windows SSH tools for `TestVMAccess` need the Windows capability
  `OpenSSH.Client` (PRE-13). With only `OpenSSH.Server`, `System32\OpenSSH` has
  `scp.exe` but no `ssh.exe`.
- The gateway listens at once and lists the targets in the background (about
  10 s on a Hyper-V host). Until then VM tools return a retryable error and
  `connect --check` says "still starting". The kits poll
  `connect --check --ready` until it succeeds, within one deadline of
  `RT_GATEWAY_START_TIMEOUT` seconds (default 300, kept because gateways before
  this change listed first and could take over a minute to listen).
- A cancelled Hyper-V build, directly or through the gateway, can leave the build
  VM, its disk and Packer processes behind. The Windows kit points `TEMP` into the
  run directory, so these leftovers belong to the run: `cleanup` reports them
  (CL-04 to CL-06), and `RT_CLEANUP_APPLY=1` removes them and nothing else. VMs
  count only when the run recorded the VMs that existed before it (elevated
  `build`, `vm` or `gateway`); `RT_CLEANUP_SOURCE` cleans an earlier run directory.
- To use the MCP tools against a gateway that you start by hand, use
  `test\release\gateway-manual.ps1`: it runs the gateway from `dist\`, warns about
  an older `go install` copy on `PATH` and prints `SAILWRIGHT_GATEWAY_DIR` and the
  URL. Without a `gateway.yaml` the token is in the state directory itself. A
  legacy `isolated` gateway needs `<data dir>\app` to exist before it starts
  (`-Legacy`).
- `report` with `RT_REPORT_RUNS` combines the phases of several run directories,
  for example after a gateway rerun. Only summaries of the same product tree,
  target and binaries count.
- On a Windows host, `workspace_register` also takes a drive path (`C:\work\x`) as
  agent path, for agents that run natively; check both forms in GW-W1.
- Check for elevation with `[Security.Principal.WindowsBuiltInRole]::Administrator`,
  not with the role name `Administrator`, which returns `False` in an elevated
  shell.

### CI interplay

- Branch CI that downloads large files from an external cache can exhaust its
  job timeout without any test failing. Read the failing step before blaming
  the change.

## Adding or changing a check

- Prefer a YAML scenario under `test/e2e/scenarios`; add a phase check only for
  what a scenario cannot express (see the kit README).
- Wait for the condition you need (a prompt, an address, a banner), not for a
  fixed sleep, unless the sleep is the thing under test.
- Make the check fail for the right reason: match the specific message, and
  assert that a skipped path is the intended refusal.
- When a scenario creates a VM, it must clean up in `always` steps and refuse to
  start if the target already exists.
- Add a regression test for every product fix found by a release run, and a
  unit test for every kit helper change that can be exercised offline
  (`python3 -I -m unittest discover -s test/release/tests -v`; Windows helpers:
  `Invoke-Pester test/release/tests/rt.Tests.ps1`).
- Keep secrets out of logs. Guest passwords are redacted by the kit; do not add
  commands that print them.
