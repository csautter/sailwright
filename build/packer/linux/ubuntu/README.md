# Ubuntu Packer Templates

This directory contains Packer templates used by the Sailwright CLI to build Ubuntu images.

## Build Ubuntu on Windows Hosts (Hyper-V)

Use the CLI from repository root:

```powershell
sailwright.exe install

# build ubuntu server (Hyper-V)
sailwright.exe build ubuntu --type server --arch amd64
# build ubuntu desktop (Hyper-V)
sailwright.exe build ubuntu --type desktop --arch amd64
```

The Hyper-V template is [linux-ubuntu-hyperv.pkr.hcl](linux-ubuntu-hyperv.pkr.hcl).
Both server and desktop builds use the Ubuntu **live-server** ISO for unattended installation.
Hyper-V cloud-init input is split by type:
- `cloud-init/hyperv-server/meta-data` + `cloud-init/hyperv-server/user-data`
- `cloud-init/hyperv-desktop/meta-data` + `cloud-init/hyperv-desktop/user-data`
Both Hyper-V variants use cloud-init apt offline mode (`fallback: offline-install`, `geoip: false`) like the QEMU variants.

Manual Packer usage:

```powershell
$AppDataDir = if ($env:DEV_ALCHEMY_APP_DATA_DIR) { $env:DEV_ALCHEMY_APP_DATA_DIR } else { Join-Path $env:LOCALAPPDATA "dev-alchemy" }
$CacheDir = Join-Path $AppDataDir "cache"
$env:DEV_ALCHEMY_CACHE_DIR = $CacheDir
$env:DEV_ALCHEMY_PACKER_CACHE_DIR = Join-Path $AppDataDir "packer_cache"
$isoPath = Join-Path $CacheDir "linux\ubuntu-24.04.5-live-server-amd64.iso"

packer init build/packer/linux/ubuntu/linux-ubuntu-hyperv.pkr.hcl

# server
packer build -var "cache_dir=$CacheDir" -var "ubuntu_type=server" -var "iso_url=$isoPath" build/packer/linux/ubuntu/linux-ubuntu-hyperv.pkr.hcl

# desktop
packer build -var "cache_dir=$CacheDir" -var "ubuntu_type=desktop" -var "iso_url=$isoPath" build/packer/linux/ubuntu/linux-ubuntu-hyperv.pkr.hcl
```

Output boxes:

- `%LOCALAPPDATA%\dev-alchemy\cache\ubuntu\hyperv-ubuntu-server-amd64.box`
- `%LOCALAPPDATA%\dev-alchemy\cache\ubuntu\hyperv-ubuntu-desktop-amd64.box`

## Build Ubuntu on macOS Hosts (UTM/QEMU)

The UTM deployment templates still use bridged networking. Creating or starting
a guest with non-private credentials requires an appropriate network change or
explicit risk acceptance. See
[Guest network security](../../../../docs/guest-security.md) before deployment;
building an image does not change its guest credentials.

Use the CLI from repository root:

```bash
# amd64 or arm64
arch=amd64
sailwright install # --with-go also bootstraps the Go toolchain on macOS
sailwright build list # shows whether the Ubuntu build artifacts are already present in the local cache
sailwright build ubuntu --type server --arch $arch
sailwright build ubuntu --type desktop --arch $arch
```

Manual script usage:

```bash
export DEV_ALCHEMY_APP_DATA_DIR="${DEV_ALCHEMY_APP_DATA_DIR:-$HOME/Library/Application Support/dev-alchemy}"
build/packer/linux/ubuntu/linux-ubuntu-on-macos.sh --project-root "$PWD" --arch amd64 --ubuntu-type server
build/packer/linux/ubuntu/linux-ubuntu-on-macos.sh --project-root "$PWD" --arch amd64 --ubuntu-type desktop
```

The macOS wrapper uses the shared QEMU template,
[linux-ubuntu-qemu.pkr.hcl](linux-ubuntu-qemu.pkr.hcl), with macOS-specific
display and acceleration settings.

### ARM64 on macOS: pinned machine type and firmware

ARM64 builds on Apple Silicon run Homebrew QEMU with HVF and boot the Debian
AAVMF firmware (`qemu-efi-aarch64`). With Homebrew QEMU 11.x, the unversioned
`virt` machine (`virt-11.x`) hangs in that firmware on the TianoCore screen
after "Start boot option": GRUB never appears. The same command boots with
`-machine virt-10.0`, with QEMU's own edk2 firmware, or under TCG. Cocoa,
`ramfb`, the CPU count and `highmem` have no effect.

Therefore:

- `sailwright build` picks the ARM64 machine from what the installed QEMU
  supports: `virt-10.0,highmem=on` when `qemu-system-aarch64 -machine help`
  lists `virt-10.0`, and `virt,highmem=on` otherwise (Ubuntu 24.04 ships
  QEMU 8.2 without `virt-10.0`). It passes the machine to Packer as
  `PKR_VAR_arm64_machine`. When the scripts run without `sailwright build`,
  the template uses `virt-10.0` on macOS and `virt` elsewhere. Linux ARM64
  hosts with QEMU 10 or newer (KVM) get `virt-10.0` too; that combination has
  not been tested yet.
- `qemu-efi-aarch64` is pinned to a fixed Debian version and SHA-256 in
  `pkg/build/dependencies.go` and `scripts/macos/download-arm64-uefi.sh`.
  Renovate proposes new versions, and a workflow syncs the checksum and
  snapshot timestamp. Follow the checklist below before merging such a PR.
- `sailwright build` logs the QEMU version for ARM64 builds. On macOS it
  also warns when the major version has not been tested, and stops when QEMU
  is older than 10.0 (`brew upgrade qemu`).

If an ARM64 build hangs on the TianoCore screen after a QEMU or firmware
update, try a different machine first, without editing the templates:

```bash
PKR_VAR_arm64_machine=virt-9.2,highmem=on sailwright build ubuntu --type server --arch arm64
```

#### Updating the firmware pin

`TestQemuEfiAarch64PinIsConsistent` fails until steps 1 and 2 are done.

1. Set the new version in `qemuEfiAarch64Version` (Go) and
   `QEMU_EFI_AARCH64_VERSION` (shell). Renovate does this step.
2. Sync the other pins. On Renovate branches the "Sync qemu-efi-aarch64 pin"
   workflow does this; to do it by hand, run:

   ```bash
   scripts/update-qemu-efi-aarch64-pin.sh
   ```

   The script reads the version from `pkg/build/dependencies.go`, copies it to
   the shell script, downloads the deb, and checks it against
   snapshot.debian.org by SHA-1. It then writes the SHA-256
   (`qemuEfiAarch64SHA256`, `QEMU_EFI_AARCH64_SHA256`), the snapshot
   timestamp (`qemuEfiAarch64SnapshotTimestamp`,
   `QEMU_EFI_AARCH64_SNAPSHOT_TIMESTAMP`) and `qemuEfiAarch64PinnedFor`.
   The timestamp is the file's `first_seen` on snapshot.debian.org: earlier
   timestamps return 404, and so can timestamps after the version was
   removed. The script fails while snapshot.debian.org has not indexed the
   new version yet; run it again later.
3. If the upstream edk2 release changed (for example from 2025.02), update
   "Debian AAVMF 2025.02" in the `arm64_machine` comments of
   [linux-ubuntu-qemu.pkr.hcl](linux-ubuntu-qemu.pkr.hcl) and
   [windows11-qemu.pkr.hcl](../../windows/windows11-qemu.pkr.hcl), and in this
   section.
4. Check both download sources and boot an ARM64 VM on an Apple Silicon Mac:

   ```bash
   RUN_INTEGRATION_TESTS=1 go test ./pkg/build -run '^TestDownloadPinnedQemuEfiAarch64$'
   sailwright build ubuntu --type server --arch arm64
   ```

## Build Ubuntu on Linux Hosts (QEMU)

Install host dependencies first:

```bash
sailwright install
```

This runs
[scripts/linux/sailwright-install-dependencies.sh](../../../../scripts/linux/sailwright-install-dependencies.sh)
to install the Ubuntu/Debian packages needed by the Linux QEMU workflow.

Use the CLI from repository root:

```bash
# amd64 or arm64
arch=amd64
sailwright build ubuntu --type server --arch "$arch"
sailwright build ubuntu --type desktop --arch "$arch"
sailwright create ubuntu --type server --arch "$arch"
sailwright start ubuntu --type server --arch "$arch"
```

### Linux build defaults

On Linux hosts, `sailwright build` uses the fastest validated settings for
Ubuntu with QEMU; see
[ADR 0011](../../../../docs/adr/0011-linux-qemu-ubuntu-build-defaults.md):

| Build | Install source | `PKR_VAR_perf_*` set by sailwright |
|-------|----------------|------------------------------------|
| Server or desktop on amd64 and arm64 | `cloudimg` | `perf_disk_cache=unsafe`, `perf_disk_discard=unmap`, `perf_disk_detect_zeroes=unmap`, `perf_amd64_net_device=virtio-net-pci` (amd64 only), `perf_cloudimg_upgrade=batch`, `perf_unsafe_dpkg_io=true`, `perf_batch_apt=true`, `perf_mask_apt_timers=true` |
| Any Ubuntu build with `--install-source installer` | `installer` | `perf_amd64_disk_interface=virtio-scsi` (amd64 only), `perf_disk_cache=unsafe`, `perf_disk_discard=unmap`, `perf_disk_detect_zeroes=unmap`, `perf_amd64_net_device=virtio-net-pci` (amd64 only), `perf_fstrim=true` |

- `--install-source installer` or `--install-source cloudimg` always wins
  over the default source. With `build all`, Linux QEMU Ubuntu server and
  desktop targets use the cloud image. An explicit `--install-source cloudimg`
  still needs a single target.
- Each exported `PKR_VAR_perf_*` variable overrides its default. With an
  exported discard mode other than `unmap`, sailwright also leaves
  `perf_disk_detect_zeroes` and `perf_fstrim` to the template.
- `--legacy-defaults` or `SAILWRIGHT_LEGACY_BUILD_DEFAULTS=1` restores the
  former defaults: the installer and no `PKR_VAR_perf_*` set by sailwright.
- The defaults are set by `sailwright build` only. The wrapper scripts and
  templates keep their own defaults, and macOS and Windows hosts are
  unchanged.
- The cloud image default builds locally, without the prebuilt offer,
  and rebuilds an existing installer image once.
- A cached image is reused only if it was built from the requested install
  source and, for a cloud image, with the requested `perf_cloudimg_upgrade`
  mode; a cloud image without a recorded mode is rebuilt once. Other switch
  changes with the same source and mode reuse the cached image: pass
  `--no-cache` to rebuild with them.
- `perf_disk_cache=unsafe` lets QEMU ignore guest flushes during the build.
  Staging preserves the cached image if the build fails before promotion.
  A host crash or power loss during publication or before host writeback
  can leave damage that the completion marker's size check misses. Export
  `PKR_VAR_perf_disk_cache=writeback` (or use `--legacy-defaults`) to restore
  QEMU's handling of guest flushes and reduce the risk from `unsafe` caching.
  [ADR 0011](../../../../docs/adr/0011-linux-qemu-ubuntu-build-defaults.md).

```bash
sailwright build ubuntu --type server --arch amd64                            # cloud image with the defaults
sailwright build ubuntu --type server --arch amd64 --install-source installer # installer with its defaults
sailwright build ubuntu --type server --arch amd64 --legacy-defaults          # former defaults
```

Manual script usage:

```bash
export DEV_ALCHEMY_APP_DATA_DIR="${DEV_ALCHEMY_APP_DATA_DIR:-${XDG_DATA_HOME:-$HOME/.local/share}/dev-alchemy}"
build/packer/linux/ubuntu/linux-ubuntu-on-linux.sh --project-root "$PWD" --arch amd64 --ubuntu-type server
build/packer/linux/ubuntu/linux-ubuntu-on-linux.sh --project-root "$PWD" --arch amd64 --ubuntu-type desktop
```

The Linux wrapper also uses the shared QEMU template,
[linux-ubuntu-qemu.pkr.hcl](linux-ubuntu-qemu.pkr.hcl), after probing whether
KVM acceleration is usable on the host.

### QEMU performance switches

The shared QEMU template has `perf_*` Packer variables for VM performance
experiments. Set them as `PKR_VAR_<name>` in the environment of
`sailwright build` or the wrapper scripts; neither sets nor clears them. Every
default reproduces the QEMU argv captured in
[pkg/build/testdata/qemu-argv](../../../../pkg/build/testdata/qemu-argv/README.md),
and the `pkg/build` tests check that byte for byte.

| Variable | Values (default first) | Effect |
|----------|------------------------|--------|
| `perf_amd64_disk_interface` | `ide`, `virtio-scsi`, `virtio` | amd64 disk interface. `virtio-scsi` also adds the `virtio-scsi-pci` controller and `scsi-hd` device. |
| `perf_disk_cache` | empty, `writeback`, `writethrough`, `none`, `unsafe`, `directsync` | Disk `cache=`. Empty: plugin default `writeback` on amd64, no `cache=` on arm64. |
| `perf_disk_discard` | empty, `unmap`, `ignore` | Disk `discard=`. Empty: `ignore` on amd64, `unmap` on arm64. |
| `perf_disk_detect_zeroes` | empty, `off`, `on`, `unmap` | Disk `detect-zeroes=`. Empty: `off` on amd64; on arm64 `unmap` while the effective discard is `unmap`, `on` otherwise. `unmap` needs `perf_disk_discard=unmap` on amd64 and `perf_disk_discard` empty or `unmap` on arm64. |
| `perf_fstrim` | `false`, `true` | Runs `fstrim -av` after provisioning and any guest validation, before shutdown, with a 10-minute timeout. Both installer and cloud-image builds require effective `discard=unmap`. Set `perf_disk_discard=unmap` explicitly for amd64 installer builds. The arm64 installer and both cloud-image architectures default to `unmap`. |
| `perf_disk_aio` | empty, `threads`, `native`, `io_uring` | Disk `aio=` for arm64 installer builds and cloud image builds on both architectures; the QEMU plugin has no aio setting, so amd64 installer builds ignore it. `native` and `io_uring` are Linux-only (`threads` or empty on macOS); `io_uring` needs host kernel support. `native` needs `perf_disk_cache=none` or `directsync`: with the `unsafe` cache of the [Linux build defaults](#linux-build-defaults), an amd64 cloud image build (and every arm64 build) rejects `native` unless `PKR_VAR_perf_disk_cache` is exported as well. |
| `perf_amd64_net_device` | `e1000`, `virtio-net`, `virtio-net-pci` | amd64 network device. |
| `perf_amd64_tcg_cpu_model` | `Skylake-Client`, any QEMU CPU model | amd64 CPU model under TCG; KVM keeps `host`. |
| `perf_arm64_tcg_cpu_model` | `max,sve=off,sme=off,pauth-impdef=on`, any QEMU CPU model | arm64 CPU model under TCG; KVM and HVF keep `host`. |
| `perf_tcg_thread` | `multi`, `single` | TCG `thread=` on both architectures; no effect under KVM or HVF. |
| `perf_tcg_tb_size` | `0`, a size in MiB | TCG `tb-size=`. `0` keeps 1024 (512 for arm64 on macOS CI). |
| `perf_tcg_cpus` | `0`, a vCPU count | vCPUs (`-smp`) under TCG. `0` uses `cpus`; KVM and HVF always use `cpus`. |
| `perf_arm64_machine_options` | empty, `,option=value...` | Appended to the arm64 `-machine` value, including a `PKR_VAR_arm64_machine` override, e.g. `,gic-version=3`. |
| `perf_arm64_efi_code` | empty, a file path | arm64 UEFI code firmware. Empty: AAVMF `AAVMF_CODE.no-secboot.fd` in the cache. Commas in the path are escaped for the `-drive` argument. |
| `perf_arm64_efi_vars` | empty, a file path | arm64 UEFI vars template that Packer copies to the output directory. Empty: AAVMF `AAVMF_VARS.fd` in the cache. |
| `perf_export_method` | `cp`, `mv`, `reflink` | How the amd64 post-processor puts the disk into the cache. `mv` moves it out of the Packer output directory, which the wrappers delete afterwards. `reflink` runs `cp --reflink=auto`: a copy-on-write clone on file systems that support it (btrfs, XFS), a full copy otherwise; it needs GNU `cp`, so not on macOS. |

```bash
PKR_VAR_perf_tcg_thread=single PKR_VAR_perf_tcg_cpus=2 sailwright build ubuntu --type server --arch arm64
```

Invalid values fail at `packer build` through the variables' validation
blocks. Disk switch combinations that QEMU rejects or silently degrades fail
there too, with a message naming the required setting (Packer reports it as
`no file exists at Incompatible disk switches: ...`). The template's QEMU plugin
attributes go through `local.qemu_source`, the communicator through
`local.qemu_argv_templating` and the export commands through
`local.qcow2_export_commands`, so the tests evaluate exactly what the plugin
receives. A test parses the template with the HCL parser and holds it to that
shape with an allow-list, so comments and formatting cannot hide a change: one
top-level `source "qemu" "ubuntu"` block, no other `source` block at any depth
(also none inside `build`), `sources = ["source.qemu.ubuntu"]` as the only
build binding, and only allow-listed source attributes, each argv attribute
reading its `local.qemu_source` value. A new source attribute fails it until it
is added to the allow-list and, if it reaches the QEMU argv, to the offline
contract.

### QEMU autoinstall and provisioning

The QEMU template renders one [user-data template](cloud-init/qemu-server/user-data.pkrtpl)
for both Ubuntu variants and architectures. On amd64 the QEMU plugin writes the
rendered user-data and the variant's meta-data to its `cidata` CD via
`cd_content`. On arm64 both wrappers render the same Packer local with
`packer console` and build the seed ISO with `xorriso`. The explicit arm64
`-drive` arguments replace the plugin's drive list, so the wrappers retain the
existing virtio-blk seed attachment and seed ISO path. The arm64 seed ISO is
regenerated before every build. Concurrent builds of the same target are
unsupported because they share the output directory.

The seed is read via the boot command's `autoinstall ds=nocloud` argument.
It configures DHCP for Ethernet interfaces matching `e*` and extends the live
installer's `busctl` timeout before Subiquity applies netplan under slow arm64
emulation. The default renders the original seed bytes.

Guest provisioner commands run with `LANG=C.UTF-8`, `LC_ALL=C.UTF-8` and an
empty `LANGUAGE` (`validate.sh` keeps `LC_ALL=C`), so guest apt output in
build logs is English even though the seed sets `locale: de_DE.UTF-8`. The
image's locale is unchanged.

Set a switch with `PKR_VAR_<name>`. Boolean switches default to `false`.
Both image variants use the Ubuntu Server installer.

| Option | Variable | Effect |
|--------|----------|--------|
| B1 | `perf_minimal_source` | Selects `ubuntu-server-minimal` as the installer source. |
| B2a | `perf_autoinstall_virtual_kernel` | Selects `linux-virtual` during autoinstall. |
| B2b | `perf_keep_installer_kernel` | Omits `linux-virtual` and `linux-tools-virtual` from the provisioner's package list. This can be combined with B2a. |
| B3 | `perf_skip_optional_software` | Disables installer drivers, codecs and OEM package installation. |
| B4 | `perf_disable_dhcp6` | Sets `dhcp6: false` in the seed's netplan configuration. |
| B5 | `perf_mask_apt_timers` | Stops both apt-daily timers, then applies runtime masks to them, their services and `unattended-upgrades.service`. Waits for any apt-daily service already running to finish, logging the unit states when the wait starts and then at most every 30 seconds. Both builds unmask the units in finalization. Only the cloud image build also logs the state of each failed unit as `SW_APT_UNIT_FAILED` with its recent journal lines, clears that failed state, and fails the build if an apt timer is not enabled. |
| B6 | `perf_unsafe_dpkg_io` | Sets dpkg's `force-unsafe-io` and disables `man-db/auto-update` and its trigger marker. |
| B7 | `perf_batch_apt` | Uses a single `apt-get install` for base and any desktop packages, with `--no-install-recommends`. Both update and install use `Acquire::Languages=none`. A combined desktop install runs in the desktop phase. |
| B8 | `perf_initramfs_lz4` | Sets `COMPRESS=lz4` while provisioning and includes the `lz4` compressor in the package install. |
| HTTP proxy | `perf_apt_proxy` | Routes HTTP apt requests during autoinstall and provisioning through an `http://` proxy URL. Defaults to an empty string. |

When B5, B6 or B8 is enabled, the finalization provisioner removes the masks
and configuration overrides used by the build, restores the Ubuntu default
`man-db/auto-update=true` and the trigger marker if applicable, and runs
`fstrim -av`. With `perf_fstrim=true`, the final provisioner runs that trim
after any guest validation. If it exceeds 10 minutes, Packer logs
`Cancelling provisioner after a timeout...` and fails the build.
Apt timers resume on the next boot. Masking a running timer reloads systemd
and fails the timer because its service vanished, so both builds stop the
timers before masking them. The cloud image finalization still clears any
failed state of the masked apt units only, so other failed units still fail
guest validation. The installer finalization only unmasks the units; it
neither logs nor clears failed units.
Initramfs
archives generated during provisioning keep their compression, and future
updates use the guest's usual compression configuration.

For a proxy reachable through the QEMU user network, set
`PKR_VAR_perf_apt_proxy=http://10.0.2.2:3142` when invoking the QEMU wrapper.
Finalization removes Curtin's apt proxy configuration and proxy assignments
from the system environment after the last package installation.

#### Benchmark output

Guest provisioners emit `SW_BENCH_PHASE <name> start` and
`SW_BENCH_PHASE <name> end` for `cloudinit`, `apt_base`, `apt_desktop` and
`finalize`. An attempt that fails can emit a start without an end. A retry
emits a new start. Servers emit a pair around the desktop skip.

Use the timestamps of the following `packer build -machine-readable`
`ui,say` messages for the surrounding phases. The boundaries below use
decoded text. Packer escapes literal commas as `%!(PACKER_COMMA)`.

| Phase | Start | End |
|-------|-------|-----|
| `boot` | `Starting VM, booting from CD-ROM` | `Typing the boot commands over VNC...` |
| `install` | `Typing the boot commands over VNC...` | `Connected to SSH!` |
| `shutdown` | `Gracefully halting virtual machine...` | `Running post-processor:  (type shell-local)` |
| `export` | `Running post-processor:  (type shell-local)` | `Build 'qemu.ubuntu' finished after …` |

Packer 1.16.3 prints two spaces after `post-processor:` for the unnamed HCL
post-processor. The shutdown interval includes builder disk conversion when Packer emits
`Converting hard drive...`. The arm64 export still runs the post-processor,
which reports that no copy is needed. The messages come from
[QEMU v1.1.8](https://github.com/hashicorp/packer-plugin-qemu/tree/v1.1.8/builder/qemu),
its [SSH communicator](https://github.com/hashicorp/packer-plugin-sdk/blob/v0.6.13/communicator/step_connect_ssh.go),
and [Packer core v1.16.3](https://github.com/hashicorp/packer/tree/v1.16.3).

Set `perf_validate=true` to run the last guest provisioner. It emits
`SW_BENCH_CHECK <name> pass|fail <detail>` once per applicable check. The
detail is the remainder of the line and can include spaces. Set
`perf_validate_strict=true` to fail the build after all enabled checks have
reported. With the default strict setting, check failures are recorded in
the output and Packer can finish the build.

- `kernel` checks the running kernel flavour and the installed image and
  initramfs for stock GRUB's first boot entry. Ubuntu's virtual kernel uses
  a `-generic` release. The selected boot image must match
  `linux-image-virtual` when provisioning or autoinstall selects
  `linux-virtual`. B2b additionally requires the running and next-boot
  kernels to match.
- `systemd` requires `running`. A `degraded` system fails and lists any failed
  units in the detail.
- `network` checks for a global IPv4 address and default route. `dns` checks
  IPv4 name resolution for the guest's first configured HTTP(S) apt mirror.
- `guest_agent` checks that the agent is enabled or has Ubuntu's static unit
  and matching udev activation rule. It must be active when the guest-agent
  virtio port is present. In the installer VM, an agent configured for
  activation may be inactive while waiting for the port.
- On desktop images, `gdm3` checks that systemd loads GDM as the display manager and
  `renderer` checks that the effective netplan renderer is NetworkManager.
- `hyperv_tools` fails if `linux-cloud-tools-common` is installed or any
  `hv-kvp-daemon`, `hv-vss-daemon` or `hv-fcopy-daemon` unit exists.
- `apt_timers`, `dpkg_io`, `man_db` and `initramfs` check for leftover
  build masks, the dpkg override, disabled man-db updates and the initramfs
  compression override. `apt_timers` also fails when `apt-daily.timer` or
  `apt-daily-upgrade.timer` is not enabled or any apt unit is in the failed state.
- `apt_proxy` checks the effective apt configuration, apt drop-ins and
  the system environment for leftover proxy settings.

### Ubuntu cloud image install source

QEMU Ubuntu Server builds on amd64 and arm64 can start from Canonical's
pinned Noble cloud image instead of the live-server installer. The installer
template, seed and QEMU arguments are unchanged; see
[ADR 0010](../../../../docs/adr/0010-ubuntu-cloud-image-install-source.md).
`sailwright build` uses the cloud image by default for amd64 and arm64 server
and desktop builds with QEMU on Linux hosts. macOS hosts and direct wrapper
invocations default to the installer.
See [Linux build defaults](#linux-build-defaults).
See [Ubuntu Desktop from the cloud image](#ubuntu-desktop-from-the-cloud-image).

```bash
sailwright build ubuntu --type server --arch amd64 --install-source cloudimg
sailwright build ubuntu --type desktop --arch amd64 --install-source cloudimg
output_dir=$(mktemp -d)
build/packer/linux/ubuntu/linux-ubuntu-on-linux.sh --project-root "$PWD" --arch arm64 --ubuntu-type server --install-source cloudimg --artifact-output-path "$output_dir/ubuntu-server.qcow2"
```

Run the wrapper from the repository root. Both the Linux and macOS wrappers
require an explicit output file for cloud builds. Choose a destination outside
the managed cache for direct builds. The wrapper builds in a temporary directory
on the destination filesystem and replaces the output file only after Packer
succeeds. Use `sailwright build` to publish a cloud image into the managed cache
with its source recorded.

- The cloud path uses [linux-ubuntu-qemu-cloudimg.pkr.hcl](linux-ubuntu-qemu-cloudimg.pkr.hcl)
  and the seed files in [cloud-init/qemu-cloudimg](cloud-init/qemu-cloudimg/).
  It builds `--type server` and, on Linux hosts, `--type desktop`, and never
  offers a prebuilt image. The macOS wrapper builds only the server type. An
  explicit `--install-source cloudimg` needs a single target (not `all`);
  `build all` selects the Linux default for each Ubuntu target.
- The wrapper checks the download against the pinned SHA-256 before it opens
  it, converts it to a standalone qcow2 at the staged artifact path and grows
  it to `PKR_VAR_cloud_disk_size_gib` GiB (default `64`, at least the image
  size). The build attaches a per-build `cidata` seed, which is never part of
  the artifact.
- The guest accepts only exit `0` from `cloud-init status --wait`, installs
  the same package list as the installer path, applies the selected upgrade
  mode and then seals the image with
  [finalize.sh](cloud-init/qemu-cloudimg/finalize.sh): cloud-init cleaned and
  disabled, machine IDs, host keys and build-only authentication removed, and
  an `ssh.service` prerequisite that runs `ssh-keygen -A`. SSH starts only
  after key generation succeeds, including when activated by `ssh.socket`.
- The published image records `install_source` in its artifact state. A
  build with a different source rebuilds the image; images without the
  marker count as installer builds.

The wrappers reject the following installer-only `PKR_VAR_perf_*` settings
before staging a cloud build, even if set to an installer default or an empty
value. The benchmark adapter rejects the corresponding variant switches when
explicitly supplied.

`perf_amd64_disk_interface` (the cloud disk is always
virtio-blk), `perf_export_method` (no export post-processor),
`perf_minimal_source`, `perf_autoinstall_virtual_kernel`,
`perf_keep_installer_kernel` and `perf_skip_optional_software`.

With `perf_validate=true` the cloud build adds the checks `cloud_init`,
`cloud_init_disabled`, `rootfs`, `ssh_host_key_unit`, `ssh_host_keys` and
`ssh_password_auth`. Benchmark logs report boot to SSH as the `cloud_boot`
phase; there is no `boot`, `install` or `export` phase.

#### Ubuntu Desktop from the cloud image

On Linux hosts, `sailwright build` defaults to the cloud image for amd64 and
arm64 QEMU desktops. Either source can be selected explicitly. The Linux
wrapper builds the cloud-image desktop with `--install-source cloudimg
--ubuntu-type desktop`.
[ADR 0011](../../../../docs/adr/0011-linux-qemu-ubuntu-build-defaults.md#ubuntu-desktop-from-the-cloud-image).

After suspending `needrestart` during provisioning, the amd64/KVM cloud image
built in a median of 244 s versus 518 s for the installer across three runs per
source. The repeat session measured amd64 only.
[Published benchmark](../../../../docs/benchmarks/qemu-linux-build/results/20261210T084859Z-cp5-amd64-kvm-desktop-cloudimg/notes.md)

- After `apt_base`, the `apt_desktop` step installs the installer desktop's
  packages (`ubuntu-desktop-minimal`, `gdm3`, `network-manager` and, on amd64,
  `xserver-xorg-video-qxl`) with `--no-install-recommends`. With
  `perf_batch_apt=true` (the `sailwright build` default) the base and desktop
  packages install in one transaction in `apt_desktop`, after the upgrade in
  `apt_base`.
- [finalize.sh](cloud-init/qemu-cloudimg/finalize.sh) hands the network to
  NetworkManager: netplan with `renderer: NetworkManager`, NetworkManager
  and its wait-online service enabled, `systemd-networkd`, its socket and
  `systemd-networkd-wait-online` disabled, and `graphical.target` as the
  default. It renders the persisted
  netplan files offline with `netplan generate --root-dir` and fails if that
  yields no NetworkManager profile for the `e*` match or any networkd file.
  Before activating `netplan-default`, it requires networkd to report the
  link as unmanaged and resolved to report an empty DNS list for it. After
  activation it verifies the live profile, the current per-link DNS servers
  and networkd's unmanaged state. Each poll bounds the elapsed time including
  the queries. Failures report `SW_NETWORK_HANDOVER_FAILED`. Finalize then
  stops networkd's wait-online unit and logs and clears its failed state if
  present. See
  [ADR 0011](../../../../docs/adr/0011-linux-qemu-ubuntu-build-defaults.md#network-handover-to-networkmanager)
  for why the order matters.
- Finalize moves NetworkManager's live state to a bind mount backed by
  `/run`, then clears and verifies the underlying disk directory, including
  the build DHCP lease. The live connection uses the runtime copy through
  shutdown. A successful seal reports `nm_build_state` on every desktop
  cloud-image build.
- The image is `qemu-ubuntu-desktop-packer-<arch>.qcow2`, built in
  `qemu-out-ubuntu-desktop-cloudimg-<arch>`, and its artifact state records
  `install_source` like the server.
- With `perf_validate=true` the desktop adds the checks `display_manager`,
  `default_target`, `network_manager`, `nm_connection`, `networkd_disabled`
  and `cloud_init_netplan` to the desktop checks `gdm3` and `renderer`;
  `nm_connection` repeats the offline netplan rendering and requires the live
  link on the NetworkManager `netplan-default` profile, a successful unmanaged
  status from networkd, and valid IPv4 or IPv6 DNS server addresses in resolved
  for that link.
  `networkd_disabled` also verifies
  that `network-online.target` depends on NetworkManager's wait-online unit.
  A failed network, DNS or desktop
  network check prints a bounded `SW_NETWORK_DIAG` state dump, including the
  `/etc/resolv.conf` link and NetworkManager's DNS settings.

#### Cloud image package upgrades

Set `PKR_VAR_perf_cloudimg_upgrade` on a cloud image build to select the
upgrade step in `apt_base`. Every mode refreshes the package indexes and
installs the base packages first; a desktop with `perf_batch_apt=true`
installs them with the desktop packages in `apt_desktop` instead.

| Mode | Package updates |
|------|-----------------|
| `batch` (default) | Runs one non-interactive `apt-get full-upgrade` with pending security and non-security updates from the configured pockets, then `apt-get autoremove --purge` to remove packages the upgrade made unneeded. |
| `unattended` | Runs `unattended-upgrade --verbose` for updates allowed by the guest's configured unattended-upgrades origins. |
| `off` | Skips the upgrade step. Security fixes outside the base package install stay unapplied until the first upgrade after deployment. |

The default changed from `unattended` to `batch` on 2026-12-07; set
`unattended` explicitly to keep the former behaviour. Each mode prints a
`SW_BENCH_CLOUDIMG_UPGRADE <mode>` line in the build log.

Batch passes `APT::Get::Always-Include-Phased-Updates=true`, so it installs
phased updates that `unattended-upgrade` or a plain `apt full-upgrade` on a
deployed machine may still defer. `-security` updates are not phased.

`full-upgrade` is equivalent to `dist-upgrade`. It can install or remove
dependencies to complete an update, such as installing a new kernel ABI
that a plain `apt-get upgrade` would hold back. Batch mode waits for active
APT timer jobs and gives a late job up to 600 seconds to release the dpkg
lock. It passes the `perf_batch_apt` and `perf_apt_proxy` APT options to both
the upgrade and the autoremove.

Both Packer templates set `NEEDRESTART_SUSPEND=1` on each explicit
package-changing provisioning command. The setting expires when the command
finishes. On first use, the deployed VM boots and starts its services normally
with the installed packages.

#### Updating the cloud image pin

The serial and SHA-256 per architecture live in
[pkg/build/dependencies.go](../../../../pkg/build/dependencies.go) and in both
QEMU wrappers ([linux-ubuntu-qemu.sh](linux-ubuntu-qemu.sh) and
[linux-ubuntu-on-macos.sh](linux-ubuntu-on-macos.sh)). Renovate proposes both
architectures in one "Ubuntu cloud images" group from the released Simple
Streams index. Both architectures must have the expected dated image paths and
valid SHA-256 digests for a serial to qualify. The index is about 18 MiB (about
3.5 MiB compressed) and is fetched once per architecture on each Renovate run.

Builds only compare the pinned SHA-256. Verify the signature by hand before
you accept a new serial:

```bash
serial=20261017
base="https://cloud-images.ubuntu.com/releases/noble/release-$serial"
curl -fsSLO "$base/SHA256SUMS"
curl -fsSLO "$base/SHA256SUMS.gpg"
gpg --keyserver hkps://keyserver.ubuntu.com --recv-keys D2EB44626FDDC30B513D5BB71A5D6C4C7DB87C81
gpg --verify SHA256SUMS.gpg SHA256SUMS
grep -E ' \*?ubuntu-24\.04-server-cloudimg-(amd64|arm64)\.img$' SHA256SUMS
```

`gpg --verify` must report a good signature from the UEC Image Automatic
Signing Key, fingerprint `D2EB 4462 6FDD C30B 513D 5BB7 1A5D 6C4C 7DB8 7C81`.
Check that both digests match the Renovate update (or copy them into all three
files for a manual update) and keep the serials of both architectures equal.

The Linux `create`/`start`/`stop`/`destroy` flow uses libvirt so the VM appears
in `virt-manager`.

Linux libvirt runtime prefers native-architecture guests for `create all` and
`start all`. Cross-architecture guests are available when selected explicitly,
but they are marked unstable because QEMU TCG emulation is slow and less tested.

Ubuntu QEMU builds for libvirt and UTM remove `/var/lib/dbus/machine-id` and
empty `/etc/machine-id` at shutdown. Clones of newly built images initialize
their own machine ID at first boot. Rebuilding an image affects future clones.
On existing named UTM and libvirt guests,
[named startup](../../../../docs/testing-workflows.md#named-vm-instances)
repairs an inherited machine ID and refreshes the network clients on the first
managed start, including for clones made from older cached images.

By default, Ubuntu QEMU images install `openssh-server`, `linux-virtual`,
`linux-tools-virtual`, `net-tools`, `qemu-guest-agent` and `spice-vdagent`,
plus `linux-tools-generic` on servers. They leave out the Hyper-V guest tools
(`linux-cloud-tools-*`) that the Hyper-V build installs: under QEMU their
`hv-*` daemons wait for a Hyper-V VMBus device during the
package install and then fail.

For `spice-vdagent`, the libvirt domain enables the SPICE agent channel so
`virt-manager` can provide better clipboard, pointer, and dynamic display
resize integration for desktop guests. The Linux libvirt runtime uses a `virtio` video device for Ubuntu
guests.

- Default libvirt connection: `qemu:///system`
- Default managed disk directory for that connection: `/var/tmp/dev-alchemy/libvirt/images`
- Managed disk directories are created with mode `0750`; grant system libvirt
  access explicitly with a storage pool, group ownership/ACLs, or a custom
  `DEV_ALCHEMY_LIBVIRT_IMAGE_DIR` when needed.
- Optional override for rootless libvirt user-session VMs: `DEV_ALCHEMY_LIBVIRT_URI=qemu:///session`
- Optional managed disk directory override: `DEV_ALCHEMY_LIBVIRT_IMAGE_DIR=/path/to/images`
