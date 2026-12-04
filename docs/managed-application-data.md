# Managed Application Data

Sailwright stores VM build state, deployment state, caches, and standalone
runtime assets outside the repository in an OS-appropriate app-data directory.
User-editable configuration is stored in an OS-appropriate config directory.

## Default location

These directory and environment variable names intentionally retain the
pre-rename `dev-alchemy` / `DEV_ALCHEMY_*` compatibility contract.

- macOS: `~/Library/Application Support/dev-alchemy`
- Windows: `%LOCALAPPDATA%\dev-alchemy`
- Linux: `${XDG_DATA_HOME:-~/.local/share}/dev-alchemy`

## Managed subdirectories

Under that root, Sailwright manages:

- `cache/` for downloaded files and build artifacts
  - `cache/<os>/qemu-out-<slug>/` holds Packer scratch output of QEMU builds
    (for amd64 a full copy of the disk). It is removed when a build finishes,
    successfully or not, and at the start of the next build for the same target,
    so it is safe to delete after an interrupted build. Older versions wrote it to
    `/tmp/dev-alchemy/qemu-out-*`; those leftovers can be deleted.
  - `<artifact>.sailwright-complete` is the completion marker of a build artifact.
    Before a build or `oci pull` replaces any artifact of a target, it marks all
    of them as pending (`build list` shows `incomplete`); once every artifact
    reached its final path, it writes the completion markers. `build list`
    reports an artifact without a marker as `unverified`.
  - `<name>.dev-alchemy-build-<n>.<ext>` are staged artifacts of a running or
    interrupted build, and `<artifact>.dev-alchemy-*backup-<n>` are backups of a
    running or interrupted replacement. The next build of the same target restores
    a lone backup and removes the rest.
  - `<download>.part` is a download in progress. It is renamed to its final name
    only after it completed and its checksum matched.
- `.vagrant/` for isolated Vagrant state
- `packer_cache/` for Packer plugin and download cache
- `project/` for the embedded runtime project, used whenever the working
  directory is not inside a Sailwright source checkout

## Config location

Sailwright reads user-editable config from:

- macOS: `~/Library/Application Support/dev-alchemy`
- Windows: `%APPDATA%\dev-alchemy`
- Linux: `${XDG_CONFIG_HOME:-~/.config}/dev-alchemy`

The Ansible role-source config is
`ansible-role-sources.yml` in that directory. See
[Ansible Role Sources](./ansible-role-sources.md).

Guest security settings are read from `config.yaml` in the same config directory.
Protection is enabled when the file is missing; its explicit default is:

```yaml
security:
  allow_insecure_credentials: false
```

Setting this to `true` persistently accepts unsafe guest network access for
Create, Start, and Provision across all targets using this config directory.
Unknown keys, invalid values, and multiple YAML documents cause an error, even
when the command-line override is present. See
[Guest network security](./guest-security.md) before enabling it. The Ansible
role-source file remains separate.

## Overrides and exported paths

You can override the default root by setting
`DEV_ALCHEMY_APP_DATA_DIR`.
You can override the config directory by setting
`DEV_ALCHEMY_CONFIG_DIR`.
You can point Sailwright at a specific project tree (playbooks, inventories,
and scripts), such as a fork or a customized copy, by setting
`SAILWRIGHT_PROJECT_DIR`. The directory must exist. When it is set, Sailwright
skips checkout detection and does not extract the embedded project.

Sailwright also exports these derived paths for helper scripts and manual
workflows:

- `DEV_ALCHEMY_CONFIG_DIR`
- `DEV_ALCHEMY_CACHE_DIR`
- `DEV_ALCHEMY_VAGRANT_DIR`
- `DEV_ALCHEMY_PACKER_CACHE_DIR`

Hyper-V VMs are managed through the Vagrant state of the app data dir that
created them; `sailwright-gateway` uses its own app data dir. When `destroy`
finds a default Hyper-V VM that has no Vagrant machine in the current app data
dir, it fails without removing the VM or its box and names the owning app data
dir when Hyper-V reveals it. Run `destroy` again with
`DEV_ALCHEMY_APP_DATA_DIR` set to that directory, and clear
`DEV_ALCHEMY_VAGRANT_DIR` if it is set; when the VM's Vagrant state is in a
custom Vagrant directory, set `DEV_ALCHEMY_VAGRANT_DIR` to that directory
instead. `destroy list` shows such a VM as `owned elsewhere` instead of
`ready to destroy`, also when it cannot tell who owns the VM. Its note on
stderr names the owner and the command to run there when Hyper-V reveals the
owner, and otherwise the read-only commands to inspect the VM's files. A VM
whose files are already in this app data dir's Vagrant state, but without a
machine id, shows as `manual removal needed`; its note only lists read-only
commands to inspect the VM, because several VMs can share the name and one VM
can have files in more than one app data dir.
`destroy` also refuses a default VM whose Hyper-V id differs from the
machine id recorded in the local Vagrant state, and fails without removing the
box when it cannot confirm that the VM is gone afterwards. If it cannot tell
which app data dir owns a VM, inspect the VM's files with
`Get-VMHardDiskDrive` before removing anything: files under
`<app data dir>\.vagrant\<vm>` call for `DEV_ALCHEMY_APP_DATA_DIR`, files
under a custom Vagrant state root for `DEV_ALCHEMY_VAGRANT_DIR`. When several
Hyper-V VMs share the name before `destroy` starts, it refuses for default and
named instances before changing anything and lists their ids for inspection
with `Get-VM -Id`. If several remain after `vagrant destroy`, it fails with
the same list and does not remove the box. `destroy` requires an absolute
Vagrant state dir: a relative, root-relative (`\VMs`) or drive-relative
(`C:VMs`) `DEV_ALCHEMY_VAGRANT_DIR` is refused before any action, including
creating managed directories and discovering VMs; set it to
the same absolute path for `create` and `destroy`.

## Standalone runtime assets

On the first standalone run, Sailwright extracts bundled scripts, playbooks,
and other runtime assets into `DEV_ALCHEMY_APP_DATA_DIR/project`.

Later runs keep that managed tree in sync so the standalone `sailwright` binary
can operate without a Sailwright source checkout.

## UTM bundle location

On macOS, UTM bundles default to
`$HOME/Library/Containers/com.utmapp.UTM/Data/Documents`, independently of the
build cache. Set `SAILWRIGHT_UTM_VM_DIR` to use another bundle directory for
`create`, `start`, `stop`, `destroy`, listings and provisioning. The UTM helper
scripts honor the same variable. Unset or empty retains the default; use an
absolute path so different working directories select the same location.

The override selects a location; it does not move existing VMs. Set it
consistently across commands. Start registers the selected bundle. Lifecycle
commands verify its UUID and registered path. Conflicting registrations at another path cause an explicit
refusal; remove those entries from UTM before retrying. Destroy
removes the selected bundle and leaves cached build artifacts intact.
