# ADR 0011: Linux QEMU Ubuntu Build Defaults

## Status

Accepted

## Context

The QEMU Linux build study measured each Packer performance switch and the
cloud image install source ([ADR 0010](0010-ubuntu-cloud-image-install-source.md))
against the installer baseline. On amd64/KVM the checkpoint 4 session
measured a median of 500 s for the installer server baseline and 146 s for
the cloud image with the disk and network switches, the `batch` upgrade and
the apt accelerators (`c1-a-batch-apt`, n = 3). On the installer path the
disk interface, disk and network switches plus `fstrim` (`a1-a2-a3-d1`)
measured 512 s against a 587 s baseline for the server type in the
checkpoint 2 rerun (n = 3); the desktop type was measured only as a baseline,
so its initial defaults carried over the installer results. On arm64/TCG the cloud
image variant with the disk switches and the apt accelerators took 2,596 s in
checkpoint 4 against 8,147 s for the installer baseline in checkpoint 3 (one
run each).
See `docs/benchmarks/qemu-linux-build/overview.md` and the sessions under
`docs/benchmarks/qemu-linux-build/results/`.

Until now every switch stayed opt-in: `sailwright build` built the installer
and set no `PKR_VAR_perf_*`, so users had to know the switches to get the
measured speed.

## Decision

Make the fastest validated variant the default for Ubuntu builds with QEMU on
Linux hosts, and keep every other host unchanged.

- **Defaults live in Go.** One resolver in `pkg/build/linux_qemu_defaults.go`
  decides the install source and the switches. The templates and the wrapper
  scripts keep their defaults, so a direct wrapper or Packer run, the macOS
  wrapper, the golden fixtures of the template defaults and the benchmark
  adapter see the same behaviour as before. Go passes the switches to the
  wrapper as `PKR_VAR_perf_*` environment variables, never as arguments. It
  sets a variable only when it is not already in the environment, so an
  exported value, even the template default, always wins.
- **Scope.** The resolver applies only when the host is Linux, the engine is
  QEMU and the guest is Ubuntu. macOS (UTM, through
  `linux-ubuntu-on-macos.sh`), Windows and Hyper-V builds get no new
  environment and no argument change.
- **Install source.** Linux QEMU server and desktop builds on amd64 and arm64
  default to the cloud image. An explicit `--install-source` always wins.
  The resolved source is recorded in the artifact marker and used by dependency
  downloads and the artifact reuse check. An existing installer image is rebuilt
  once when its default changes to the cloud image.
  [Desktop measurements](#measurements)
- **`build all`.** The Linux QEMU Ubuntu server and desktop targets use the
  cloud image. An explicit `--install-source cloudimg` requires a single target.
  An explicit `installer` applies to every target.
- **Prebuilt offer.** The published images come from the installer, so the
  cloud image default builds locally without the offer.
  `--install-source installer` and the opt-out keep the offer.

### Default switches

| Build | Install source | Switches |
|-------|----------------|----------|
| Server or desktop, amd64 | `cloudimg` | `perf_disk_cache=unsafe`, `perf_disk_discard=unmap`, `perf_disk_detect_zeroes=unmap`, `perf_amd64_net_device=virtio-net-pci`, `perf_cloudimg_upgrade=batch`, `perf_unsafe_dpkg_io=true`, `perf_batch_apt=true`, `perf_mask_apt_timers=true` |
| Server or desktop, arm64 | `cloudimg` | as amd64 without `perf_amd64_net_device` |
| `--install-source installer`, amd64 | `installer` | `perf_amd64_disk_interface=virtio-scsi`, `perf_disk_cache=unsafe`, `perf_disk_discard=unmap`, `perf_disk_detect_zeroes=unmap`, `perf_amd64_net_device=virtio-net-pci`, `perf_fstrim=true` |
| `--install-source installer`, arm64 | `installer` | `perf_disk_cache=unsafe`, `perf_disk_discard=unmap`, `perf_disk_detect_zeroes=unmap`, `perf_fstrim=true` |

`perf_disk_detect_zeroes=unmap` and `perf_fstrim=true` need discard `unmap`.
When the user exports another discard mode, the resolver leaves both to the
template instead of failing the build. `perf_cloudimg_upgrade=batch` is
already the template and wrapper default; Go sets it explicitly. The
`perf_mask_apt_timers` switch was not part of the measured checkpoint 4
variant; it keeps the apt-daily jobs from competing with the build and the
build re-enables the timers before sealing the image.

The installer path gets no apt accelerators (`perf_unsafe_dpkg_io`,
`perf_batch_apt`, `perf_mask_apt_timers`): they were measured and validated
on the cloud image only. A cloud image build never gets an installer-only
switch, which the wrappers reject.

`docs/benchmarks/qemu-linux-build/matrix-cp4-defaults.json` spells the
defaults out for the benchmark adapter (`defaults-server`, `legacy-server`,
`defaults-desktop`), and a Go test keeps it in step with the resolver.
`defaults-desktop` measured the installer desktop, the desktop default at the
time; the test now resolves it as `--install-source installer`. The
adapter pins omitted, applicable performance switches to their historical
template defaults, including for the `legacy-server` baseline. Tests check
the pins against the template defaults and compare the rendering with the
historical configuration. The variants compare the CLI's install source and
perf settings at the wrapper defaults of 4 CPUs and 4096 MiB.
`sailwright build` passes 8192 MiB.

### Opt-out

`sailwright build --legacy-defaults` or `SAILWRIGHT_LEGACY_BUILD_DEFAULTS=1`
(also `true`, `yes`, `on`) restores the former defaults: the installer for
both Ubuntu types and no `PKR_VAR_perf_*` set by sailwright. The wrapper then
gets exactly the arguments and environment it got before. Explicitly
exported `PKR_VAR_perf_*` variables still apply, as they always did.

## Consequences

- **Disk cache `unsafe` applies only during the build.** QEMU ignores guest
  flushes while Packer runs. Staging preserves the previous cached image
  when the build fails before promotion. Export
  `PKR_VAR_perf_disk_cache=writeback` (the former amd64 behaviour) or use
  `--legacy-defaults` to restore guest flush handling and reduce the risk
  from `unsafe` caching. Publication durability still depends on host
  writeback because sailwright does not fsync the image and completion
  marker renames. A host crash or power loss during or shortly after
  publication can leave damage that the completion marker's size check
  misses. Rebuild with `--no-cache` after such a failure.
  Deployed VMs do not use the build's QEMU arguments.
- **dpkg `force-unsafe-io` applies only during the build.** The build removes
  the dpkg drop-in and restores the `man-db` trigger before sealing the
  image, so the deployed system uses safe dpkg I/O.
- **The `batch` upgrade applies all pending updates,** security and
  non-security, including phased updates. `unattended` instead applies the
  updates that the guest's configured unattended-upgrades origins allow
  (Ubuntu's stock configuration selects the security pocket). Two builds from
  the same cloud image pin can ship different package versions as the archive
  changes. Set `PKR_VAR_perf_cloudimg_upgrade=unattended` to use the
  unattended-upgrades policy instead.
- **Apt timers are masked only at runtime** (`systemctl mask --runtime`) and
  unmasked in finalization; the cloud image build fails if an apt timer is
  not enabled in the sealed image.
- **`needrestart` is suspended for each explicit package-changing provisioning
  command** in both Packer templates. `NEEDRESTART_SUSPEND=1` expires with the
  command. On first use, the deployed VM boots and starts its services normally
  with the installed packages.
- **Existing installer images are rebuilt** on the first cloud-image build
  because the artifact marker records a different install source.
- **Cloud images are reused only with the requested upgrade mode.** A Linux
  QEMU cloud image build records its effective `perf_cloudimg_upgrade` mode
  (the exported value, else the default `batch`) in the artifact marker and
  rebuilds when the recorded mode differs or is missing, e.g. for a cloud
  image built before this change. Installer markers and other hosts are
  unchanged. Other switch changes with the same source and mode reuse the
  cached image; pass `--no-cache` to rebuild with them.
- The cloud-image wrapper rejects the installer-only switches
  `perf_amd64_disk_interface`,
  `perf_export_method`, `perf_minimal_source`,
  `perf_autoinstall_virtual_kernel`, `perf_keep_installer_kernel` and
  `perf_skip_optional_software`. Pass `--install-source installer` or
  `--legacy-defaults` to keep using them.
- **The benchmark adapter always passes `--install-source`,** the installer
  too, so a matrix never depends on a default. It still runs the wrapper
  directly and applies no build defaults.
- **Golden fixtures:** the fixtures of the template defaults stay unchanged.
  `pkg/build/testdata/qemu-argv/linux-defaults/` records the server cloud-image
  renderings and both desktop install sources for amd64 and arm64.

## Ubuntu Desktop from the cloud image

### Context

The cloud image cut the server build on amd64/KVM from 500 s to 146 s. The
desktop originally booted the live-server ISO, ran Subiquity, rebooted and
then installed the desktop packages over SSH. The cloud image already has a
server installation, so it can start with package provisioning.

### Decision

`--install-source cloudimg` also builds the desktop type with QEMU on Linux
hosts: through `sailwright build`, the Linux wrapper and the benchmark
adapter. Linux QEMU desktop builds default to the cloud image on amd64 and
arm64. Both can select either source explicitly. Desktop builds through the
macOS wrapper (UTM) and on Windows with Hyper-V use the installer.

- **One template.** `linux-ubuntu-qemu-cloudimg.pkr.hcl` accepts
  `ubuntu_type = desktop`. Every desktop step is conditional, so the server
  rendering stays byte for byte the same. The desktop gets its own `vm_name`
  (`linux-ubuntu-desktop-cloudimg-packer-<arch>`), output directory
  (`qemu-out-ubuntu-desktop-cloudimg-<arch>`), guest hostname
  (`ubuntu-desktop`) and artifact (`qemu-ubuntu-desktop-packer-<arch>.qcow2`).
- **Same packages as the installer desktop.** `ubuntu-desktop-minimal`,
  `gdm3`, `network-manager` and, on amd64, `xserver-xorg-video-qxl`, installed
  with `--no-install-recommends` between the `SW_BENCH_PHASE apt_desktop`
  markers with a 120 minute timeout. Both templates keep the list in a
  `desktop_packages` local; a Go test compares them.
- **Apt order.** The desktop runs `apt_base` (package index update, the
  selected `perf_cloudimg_upgrade` mode) and then `apt_desktop`. With
  `perf_batch_apt` the base packages move out of `apt_base` and `apt_desktop`
  installs base and desktop packages in one transaction. Without it, `apt_base`
  installs the base packages and `apt_desktop` installs the desktop packages
  on their own. The apt options and upgrade modes are the server's.
- **Switches.** The cloud image desktop, default or explicit, gets the server
  cloud image switches from the resolver: A2, A3 on amd64, `perf_cloudimg_upgrade=batch`,
  `perf_unsafe_dpkg_io`, `perf_batch_apt` and `perf_mask_apt_timers`.
- **`build all`** applies the source default per target. An explicit
  `--install-source cloudimg` still needs a single target.
- **Prebuilt offer.** The published desktop image comes from the installer,
  so cloud-image desktop builds always run locally. Interactive installer
  desktop builds can offer the published image.

### Network handover to NetworkManager

The cloud image brings up its NIC with systemd-networkd, and the Packer SSH
session runs over that link. The sealed desktop must use NetworkManager, as
the installer desktop does, and the build must show that NetworkManager
provides name resolution before it seals the image.

- `finalize.sh` writes the persistent netplan file with
  `renderer: NetworkManager`, the same `e*` match and the DHCPv4/DHCPv6
  settings as the server and removes the cloud-init netplan file. It first
  proves the persisted files offline: it copies `/etc/netplan` (and
  `/usr/lib/netplan`, if present) into an empty directory, runs
  `netplan generate --root-dir` there and fails unless that yields a
  NetworkManager profile matching `e*` and no systemd-networkd file. netplan's
  generator renders exactly that on every boot.
- The takeover cannot be deferred to the next boot: netplan is also a systemd
  generator, so every `systemctl daemon-reload`, including the implicit one
  of `systemctl enable`, re-renders `/etc/netplan` into `/run` and
  NetworkManager takes the link in the live session. Two early builds lost
  name resolution that way, with NetworkManager owning the link and
  systemd-resolved holding no DNS server for it. systemd-resolved refuses
  per-link DNS over D-Bus while systemd-networkd manages the link (`Link ...
  is managed`, `verify_unmanaged_link()` in `resolved-link-bus.c`) and
  flushes the link's settings once networkd lets it go (`link_enter_unmanaged()`
  in `resolved-link.c`). NetworkManager's resolved backend logs a rejected
  update (`send-updates ... failed`) and does not resend it, so a takeover in
  which NetworkManager pushes its DNS before networkd releases the link
  leaves the link without DNS. NetworkManager uses systemd-resolved because
  `/etc/resolv.conf` links to the resolved stub, as on the installer desktop.
- `finalize.sh` runs `netplan generate`, starts NetworkManager and reloads
  networkd. It waits up to 30 s for `networkctl` to report the selected link
  unmanaged and up to 10 s for a successful, empty DNS reply from resolved.
  It reloads NetworkManager's configuration and profiles, marks the link
  managed and activates `netplan-default`. It then waits for `nm-online`,
  checks the active profile, waits up to 30 s for resolved to report DNS for
  the link and verifies that networkd still reports it as unmanaged. Each
  poll deadline includes time spent in the queries. Any failure
  stops the build with `SW_NETWORK_HANDOVER_FAILED` and a bounded
  `SW_NETWORK_DIAG` dump, including failed systemd units and the last ten
  journal lines for networkd's wait-online unit. Success prints
  `SW_NETWORK_HANDOVER` with the link's DNS servers. The DHCP server hands
  the same address back, so the SSH session only pauses.
- The sealed image boots into the same state without a race: networkd is
  disabled, so resolved never sees it manage the link and accepts
  NetworkManager's DNS. The `dns` guest check now resolves through
  NetworkManager. The `nm_connection` check requires the offline rendering,
  the live NetworkManager `netplan-default` profile, a successful unmanaged
  status from networkd, and valid IPv4 or IPv6 DNS server addresses currently
  reported by resolved for the link.
- A failed `network`, `dns` or desktop network check prints a bounded
  `SW_NETWORK_DIAG` dump: the `/etc/resolv.conf` link, `resolvectl`,
  `networkctl`, `nmcli` with the link's `IP4.DNS`, the `dns`, `rc-manager`
  and `plugins` lines of `NetworkManager --print-config`, the last DNS, DHCP
  and state lines of NetworkManager's journal and the backend directories
  under `/run`.
- It enables `NetworkManager.service`, sets `graphical.target` as the
  default and disables `systemd-networkd.service`, its socket and
  `systemd-networkd-wait-online.service`. A package-triggered networkd
  restart can rerun its bound wait-online unit. After the live handover,
  finalize stops that unit and logs and clears its failed state if present.
  Enabling NetworkManager also enables its wait-online unit for
  `network-online.target`, and netplan's NetworkManager renderer creates no
  networkd wait-online dependency. The `networkd_disabled` check verifies
  the installed unit states and the target's effective dependencies.
  Cloud-init network configuration stays disabled.
- With validation on, the desktop adds the checks `gdm3`, `renderer`,
  `display_manager`, `default_target`, `network_manager`, `nm_connection`,
  `networkd_disabled` and `cloud_init_netplan`. The benchmark adapter requires
  them and the `apt_desktop` phase for a cloud image desktop.

### Cloud image desktop and installer desktop

| | Installer desktop | Cloud image desktop |
|-|-------------------|---------------------|
| Base system | Subiquity server selection from the live-server ISO | Pinned Noble server cloud image |
| Desktop packages | `desktop_packages`, `--no-install-recommends` | the same list and options |
| Kernel | `linux-virtual` (Noble GA 6.8 `-generic`) | `linux-virtual`, upgraded from the pin's ABI (see [ADR 0010](0010-ubuntu-cloud-image-install-source.md)) |
| Updates | Subiquity `-security` updates | the selected `perf_cloudimg_upgrade` mode (`batch` by default) |
| Network | netplan `renderer: NetworkManager`; `systemd-networkd` stays enabled but manages no link | netplan `renderer: NetworkManager`; `systemd-networkd`, its socket and wait-online disabled |
| Prebuilt image | offered | never; always built locally |

Both images run the same desktop: GNOME on GDM with NetworkManager. The base
package inventories differ like those of the two server images.

### Trade-offs

- The cloud image desktop skips the ISO boot, Subiquity and the installer
  reboot, but downloads the cloud image and applies all pending updates in
  `batch` mode, so its package versions follow the archive like the cloud
  image server.
- Disabling networkd removes a fallback: a sealed desktop whose
  NetworkManager does not start has no network. The build proves
  NetworkManager's DNS on the live link and the validator checks the
  rendered configuration and the enabled units, but neither boots the sealed
  image.
- The macOS wrapper keeps rejecting the cloud image desktop; UTM builds of
  the desktop stay on the installer.

### Measurements

With `needrestart` suspended, the amd64/KVM cloud image took a median of 244 s
versus 518 s for the installer, a reduction of 274 s (52.9%) in the Packer
`total` phase. Both variants used the Linux QEMU switches listed above, with
the apt proxy off. All six builds (three per source) passed the host checks,
the harness, independent verification and the raw-log check for `needrestart`
restart blocks. The installer phase took a median of 367 s. The cloud image's
`apt_desktop` phase took a median of 92 s, down from 399 s in the previous
amd64 session. These results establish the cloud image as the amd64 desktop
default. [amd64/KVM repeat results](../benchmarks/qemu-linux-build/results/20261210T084859Z-cp5-amd64-kvm-desktop-cloudimg/notes.md)

The earlier comparisons recorded the following Packer totals. All eight
historical builds passed the harness and independent verification.

| Variant | amd64/KVM median (3 runs each) | arm64/TCG (1 run each) |
|---------|------------------------------:|-----------------------:|
| `installer-desktop` | 550 s | 9,293 s |
| `cloudimg-desktop` | 569 s | 4,668 s |

The earlier amd64/KVM comparison favored the installer by 19 s at the median.
[Historical amd64/KVM results](../benchmarks/qemu-linux-build/results/20261208T170115Z-cp4-amd64-kvm-desktop-cloudimg/notes.md)

The repeat session covered amd64 only. The arm64 desktop keeps the cloud-image
default based on the earlier arm64/TCG comparison, in which it took 49.8% less
time in one run per source.
[Historical arm64/TCG results](../benchmarks/qemu-linux-build/results/20261208T180134Z-cp4-arm64-tcg-desktop-cloudimg/notes.md)
