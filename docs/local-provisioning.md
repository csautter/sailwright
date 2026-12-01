# Local Provisioning

Use `sailwright provision local` when you want Sailwright to run the configured
default playbook against the current machine instead of a managed VM or remote
host.

For day-to-day machine setup, define that default in
`ansible-role-sources.yml`. Without a configured default, Sailwright falls back
to the bundled `./playbooks/role-sources-test.yml`, which is a quick
role-source smoke/example playbook. To run the broader bundled example setup
directly, pass `--playbook ./playbooks/setup.yml`.

Start with the root [README](../README.md) for installation and discovery, then
use this guide for wrapper-specific behavior and flags.

## Install tools without knowing Ansible

Run `sailwright provision` in a terminal. Choose this computer or a VM, then
choose tools (roles) or a complete setup (playbook). The wizard offers a preview
by default and asks before applying it. For local Linux and macOS targets it
makes the same sudo password decision as a direct command (see below).
Local Windows runs explain temporary system setup and UAC elevation; `--yes`
skips that confirmation.

If no configuration exists, the wizard offers to add a folder or Git URL;
leave it empty to use the built-in examples. After running, it prints a command
that repeats the selection without the wizard. For example:

```bash
sailwright provision local --role java --role kubectl --check
```

Without a terminal, supply a target explicitly. Use
`sailwright provision catalog` to discover available tools and setups, and
`sailwright config sources add ~/src/my-tools` to add your own. See
[Ansible Role Sources](ansible-role-sources.md) for configuration precedence,
catalog JSON fields, and Git caching.

## Quick examples

```bash
sailwright provision local --check
sailwright provision local --ask-become-pass
sailwright provision local --proto ssh --check
sailwright provision local --playbook ./playbooks/setup.yml --check
sailwright provision local --playbook ./playbooks/setup.yml
sailwright provision local -- --diff --tags java
sailwright provision local --inventory-path ./inventory/remote.yml --ask-become-pass -- --limit workstation
sailwright provision local --check --yes
sailwright provision local --check --yes --force-winrm-uninstall
sailwright provision local --proto ssh --check --yes --force-ssh-uninstall
sailwright provision local
```

## What the wrapper does

- Selects a default localhost inventory for the current host OS.
- Resolves the playbook from `--playbook`, `ansible-role-sources.yml`, or the
  bundled role-source smoke fallback.
- Passes extra `ansible-playbook` flags through when you place them after `--`.

Use `--playbook` to point at a different playbook file. Use
`--inventory-path` to override the default local inventory file.

## Platform defaults

- macOS and Linux use `inventory/localhost.yaml`.
- Windows uses `inventory/localhost_windows_winrm.yml` by default.
- Windows `--proto ssh` switches to `inventory/localhost_windows_ssh.yml`.

Local provisioning supports macOS and Debian/Ubuntu Linux. CI validates the
full bundled `playbooks/setup.yml` on macOS 15 (Apple Silicon and Intel) and
Ubuntu 24.04 LTS (amd64 and arm64), including check mode and an idempotent
second run. Other Linux distributions are not validated local targets. The
Spotify role supports Linux amd64 only and reports that limitation on arm64.
GitHub-hosted runners come with Homebrew and passwordless `sudo`, so CI does
not exercise the Homebrew bootstrap or a `sudo` password prompt.

## sudo password on macOS and Linux

Roles that install system packages run their tasks with `become`, which uses
`sudo`. Sailwright does not try to predict whether a run needs the sudo
password. For direct commands, the wizard and the agent gateway, it decides by
mode before Ansible starts and prints the reason as one line on stderr:

1. `-K` / `--ask-become-pass`: Sailwright passes `--ask-become-pass` to
   Ansible. With `-K` or `--ask-become-pass` after `--`, Ansible prompts
   itself and Sailwright adds nothing.
2. Running as root: no password.
3. A supplied password: `-- --become-password-file <path>` (or
   `--become-pass-file <path>`, each as a separate argument), or a non-empty `ANSIBLE_BECOME_PASSWORD_FILE`,
   `ANSIBLE_BECOME_PASS` or `ANSIBLE_SUDO_PASS`. Sailwright does not ask.
4. `--no-ask-become-pass`: Sailwright does not ask. You make sure no task
   needs the password.
5. Otherwise Sailwright passes `--ask-become-pass` and prompts once before the
   run, even if no task turns out to need the password. Ansible then holds the
   password for the whole run, so runs that outlast the `sudo` timeout do not
   fail with "Premature end of stream waiting for become success".

```bash
sailwright provision local --ask-become-pass
sailwright provision local -K --check
sailwright provision local --no-ask-become-pass
sailwright provision local -- --become-password-file ~/.config/sudo-pass
```

A prompt (cases 1 and 5) needs an interactive terminal: stdin must be a
terminal and the process must have a controlling terminal (`/dev/tty`), where
Ansible prompts, in the foreground. A background job (`&` or after `Ctrl+Z`
and `bg`) counts as non-interactive. Without one, the run stops before Ansible
starts and names the options of cases 3 and 4. `-K` cannot be combined with a
password file or with `--no-ask-become-pass`. Of the arguments after `--`,
Sailwright only checks for the whole tokens `-K`, `--ask-become-pass`,
`--become-password-file` and `--become-pass-file`; other spellings, such as
`-vK` or `--become-password-file=<path>`, are passed to Ansible unchanged and
are your responsibility.
If you set `become_password_file` in `ansible.cfg`, also pass the path with one
of the explicit settings above.

While `ANSIBLE_BECOME_PASS` or `ANSIBLE_SUDO_PASS` is set, Sailwright does not
log the output of the commands it runs; the log shows a short notice instead.
The output stays visible when stderr is a terminal, but is not written to log
files, redirected streams or gateway job logs.
In logged command lines, values of these variables with at least four
characters are masked.

On macOS, the Java role installs Temurin JDKs from Adoptium's `.pkg`
installers through `become` rather than Homebrew casks, because casks run their
own `sudo` that this password does not reach.

`-K` and `--no-ask-become-pass` are not available for local Windows
provisioning, which connects through a temporary administrator account, or for
VM targets, where Sailwright sets the credentials itself.

A wrong password only fails cleanly with ansible-core 2.19 or newer. Older
versions, such as ansible-core 2.16 from the Ubuntu 24.04 `ansible` apt package,
hang at the first task that uses `become`; press Ctrl+C and run again.
Sailwright prints a warning before the run when it finds such a version. Check
yours with `ansible-playbook --version`. Run `sailwright install` to install
a supported version (see [host dependencies](installation.md#host-dependencies)),
or install `ansible-core` with `pipx` or from the Ansible PPA on Ubuntu.

## Windows local behavior

The Windows wrapper makes temporary host changes so Ansible can reach the local
machine safely for the duration of the run.

In the default WinRM mode, the wrapper:

- Creates a temporary administrator account with a random password.
- Creates a temporary loopback-only WinRM HTTPS listener for the run.
- Restores the previous WinRM state during cleanup.

With `--proto ssh`, the wrapper:

- Creates or updates a temporary administrator account with a temporary SSH
  key.
- Enables or installs OpenSSH Server when needed.
- Sets the default SSH shell to PowerShell for the run.
- Restores the prior SSH service, firewall, `authorized_keys`, and shell state
  afterwards.

If the wrapper had to install OpenSSH Server, cleanup disables `sshd` but
leaves the OpenSSH Server capability installed so cleanup does not require a
reboot.

If the `devalchemy_ansible` account already exists, the SSH wrapper reuses it
as the automation account and rotates its password for the run. Cleanup does
not restore the previous password, so treat that account as automation-managed
rather than a hand-managed login.

Because these are significant host changes, the Windows local flow asks for
confirmation by default. Use `--yes` to skip those CLI confirmation prompts.

On Windows, local provisioning is only fully non-interactive when you start
`sailwright` from an already elevated shell. If the current shell is not
elevated, the privileged bootstrap and cleanup steps still trigger a UAC prompt
before they run.

Bootstrap and cleanup logs are streamed back into the main terminal.

For manual Windows transport setup and rollback guidance, see
[Windows Ansible Access](./windows-ansible-access.md).

## Cleanup flags

`--force-winrm-uninstall` is only for the default WinRM mode. It forces
cleanup to disable WinRM and remove transient remoting setup after the run.

`--force-ssh-uninstall` is only for `--proto ssh`. It forces cleanup to
disable `sshd`, remove SSH firewall rules, and remove the transient Ansible
user after the run without uninstalling OpenSSH Server.

If you need to remove an OpenSSH Server capability that the wrapper installed,
follow the manual rollback steps in
[Windows Ansible Access](./windows-ansible-access.md#remove-openssh-server-after-a-wrapper-run).
