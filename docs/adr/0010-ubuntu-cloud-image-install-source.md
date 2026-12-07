# ADR 0010: Ubuntu Server Cloud Image Install Source

## Status

Accepted

## Context

The Linux QEMU server baseline took 567 s on amd64/KVM, including 393 s
from the GRUB boot command to SSH, and 7,797 s on arm64/TCG, including
7,185 s in that phase. Each result represents one run. Booting an already
installed disk would replace that phase with guest initialization before SSH.
Compare total build time as well, since package provisioning and export still
cost time. See `docs/benchmarks/qemu-linux-build/README.md` and
`docs/benchmarks/qemu-linux-build/results/20261205T195533Z-baseline/summary.md`.

The Go entry points in `pkg/build/linux-build.go` and
`pkg/build/macos-silicon-build.go` pass the guest architecture, resources and
staged output path to the host wrappers. On Linux,
`build/packer/linux/ubuntu/linux-ubuntu-on-linux.sh` delegates to
`build/packer/linux/ubuntu/linux-ubuntu-qemu.sh`. That script and
`build/packer/linux/ubuntu/linux-ubuntu-on-macos.sh` call the shared
`build/packer/linux/ubuntu/linux-ubuntu-qemu.pkr.hcl` template. The template
boots the live-server ISO, types the Subiquity boot command and provisions
the installed guest over SSH. See also `build/packer/linux/ubuntu/README.md`.

## Decision

Add an opt-in `install_source = cloudimg` for QEMU Ubuntu Server on amd64
and arm64. Keep `installer` as the default. Give the cloud image its own
Packer build path so the existing installer template, pinned inputs, rendered
seed bytes, QEMU arguments and provisioner commands stay byte-identical.
Write the cloud image through the existing staged artifact path and publish
only after validation and clean shutdown. Use the existing standalone qcow2
artifact contract in `pkg/build/virtual-machine.go` and
`pkg/build/generic_build.go`. The current build can skip a usable artifact
or offer a prebuilt one. An explicit cloud build must take the local build
path. Record the install source at publication so a build request can detect
a source mismatch and rebuild, with preexisting unmarked artifacts retaining
their installer behavior. Deploy consumes the most recently published image.
See `cmd/cmd/build.go`, `pkg/build/generic_build.go` and
`pkg/build/artifact_state.go`.

### Pinning and updates

- **Use dated Noble releases and one SHA-256 per architecture.** Canonical
  publishes dated directories at `releases/noble/release-<serial>/`, with
  serials in `YYYYMMDD[.N]` form and a rolling `release/` alias. Use
  `ubuntu-24.04-server-cloudimg-amd64.img` and
  `ubuntu-24.04-server-cloudimg-arm64.img` from the same dated directory.
  These disk images use qcow2 despite the `.img` extension. The
  `20261017` directory is a worked example. Its two `.img` entries in
  `SHA256SUMS` agree with the corresponding released Simple Streams
  records. Require a matching checked-in SHA-256 before opening either
  download as a disk. A missing or mismatched pin fails the build. Pinning
  fixes the source disk bytes.
  [Noble release index](https://cloud-images.ubuntu.com/releases/noble/),
  [Dated release](https://cloud-images.ubuntu.com/releases/noble/release-20261017/),
  [Published checksums](https://cloud-images.ubuntu.com/releases/noble/release-20261017/SHA256SUMS),
  [Released Simple Streams](https://cloud-images.ubuntu.com/releases/streams/v1/com.ubuntu.cloud:released:download.json),
  [Canonical QEMU guide](https://ubuntu.com/docs/public-images/public-images-how-to/launch-qcow-with-qemu/).
- **Apply available security updates during cloud builds.** The current
  seed uses Subiquity's default `updates: security`, which applies updates
  from the `-security` pocket before the first reboot when the archive is
  reachable. A cloud build starts at the pinned serial's package versions.
  The existing Packer `apt-get install` step only updates the requested
  packages and dependencies needed for that transaction. Other packages
  stay at the serial's versions unless the build upgrades them explicitly.
  Run `unattended-upgrade` as a Packer provisioner after the package install
  on both architectures, using Ubuntu's security update policy. Fail the
  cloud build if package indexes cannot be refreshed or the upgrade fails.
  This gives cloud artifacts available security fixes at build time even
  between Renovate bumps. It adds download and install time to provisioning,
  and builds from the same pin can ship different package versions as the
  archive changes. See
  `build/packer/linux/ubuntu/cloud-init/qemu-server/user-data.pkrtpl` and
  `build/packer/linux/ubuntu/linux-ubuntu-qemu.pkr.hcl`.
  [Subiquity updates](https://canonical-subiquity.readthedocs-hosted.com/en/latest/reference/autoinstall-reference.html#updates),
  [Ubuntu automatic updates](https://documentation.ubuntu.com/server/how-to/software/automatic-updates/#where-to-pick-updates-from).
- **Authenticate each pin update.** Verify the dated `SHA256SUMS.gpg`
  signature over `SHA256SUMS` using a trusted Ubuntu cloud-image signing
  keyring before accepting the two digests. A reviewed pin is enough for
  routine builds, with per-build GPG verification optional. This keeps
  signing-key management at pin update time. An authenticated pin still
  depends on the dated release remaining available upstream.
  [Detached signature](https://cloud-images.ubuntu.com/releases/noble/release-20261017/SHA256SUMS.gpg),
  [Canonical verification guide](https://ubuntu.com/docs/public-images/public-images-how-to/verify-image-checksum/),
  [Canonical retention policy](https://ubuntu.com/docs/public-images/public-images-explanation/public-image-retention-policy/).
- **Use a Renovate custom JSON datasource per architecture over the released
  Simple Streams index.** Today the annotated regex in `renovate.json`
  captures adjacent version and SHA-256 assignments in
  `pkg/build/dependencies.go` and in
  `build/packer/linux/ubuntu/linux-ubuntu-qemu.sh` and
  `build/packer/linux/ubuntu/linux-ubuntu-on-macos.sh`. The current ISO
  pin is 24.04.5. The ISO datasources parse Canonical's architecture-specific
  `SHA256SUMS` files for the version and digest, and Renovate groups both
  architectures into one update. For cloud images, filter the JSON
  `products` for Noble Server amd64 and arm64. For each shared
  `versions` key, take only the exact dated `items["disk1.img"]` filename
  and matching `sha256`, and emit a Renovate release with that serial as
  `version` and the SHA-256 as `digest`. Use the dated path for download
  and cross-check both digest entries against the authenticated checksum
  file on the grouped update. Keep the adjacent assignments and match
  `(?<currentValue>[0-9]{8}(?:\.[0-9]+)?)` and
  `(?<currentDigest>[a-f0-9]{64})`. Compare the date and optional rebuild
  number numerically using Renovate regex versioning
  (`regex:^(?<major>[0-9]{8})(?:\.(?<minor>[0-9]+))?$`). This lets a single
  reviewed update advance both versions and digests, including same-day
  rebuilds. Prove a dry run with both a date and a suffix bump before enabling
  updates. The released index is about 18.1 MiB (18,946,331 bytes when this
  decision was accepted; about 3.5 MiB with gzip transfer encoding), and
  Renovate fetches it once per lookup for each architecture.
  [Released Simple Streams](https://cloud-images.ubuntu.com/releases/streams/v1/com.ubuntu.cloud:released:download.json),
  [Renovate custom datasource](https://docs.renovatebot.com/modules/datasource/custom/),
  [Regex manager](https://docs.renovatebot.com/modules/manager/regex/),
  [Regex versioning](https://docs.renovatebot.com/modules/versioning/regex/).

### Firmware and console

| Guest | Current build and deploy | Cloud image recommendation and consequence |
|---|---|---|
| amd64 | The Packer template uses Q35 with EFI off. UTM sets `UEFIBoot` false and libvirt selects Q35 hard-disk boot. See `build/packer/linux/ubuntu/linux-ubuntu-qemu.pkr.hcl`, `deployments/utm/ubuntu-amd64/config.plist` and `pkg/deploy/linux-libvirt-deploy.go`. | Keep SeaBIOS for production builds and deploy. Canonical's Noble build installs BIOS and EFI GRUB, and its amd64 guide documents both SeaBIOS and OVMF. OVMF can be checked separately if amd64 UEFI support is desired. Switching production firmware would require coordinated deploy changes. [Noble disk build source](https://git.launchpad.net/ubuntu/+source/livecd-rootfs/tree/live-build/ubuntu-cpc/hooks.d/base/disk-image-uefi.binary?h=ubuntu/noble), [Canonical QEMU guide](https://ubuntu.com/docs/public-images/public-images-how-to/launch-qcow-with-qemu/). |
| arm64 | Packer enables UEFI and uses pinned AAVMF non-Secure-Boot code and a per-build writable variables file. Go selects the versioned `virt` machine when available. UTM turns UEFI on and libvirt requests UEFI on `virt`. See `pkg/build/dependencies.go`, `pkg/build/qemu-arm64.go`, `build/packer/linux/ubuntu/linux-ubuntu-qemu.pkr.hcl`, `deployments/utm/ubuntu-arm64/config.plist` and `pkg/deploy/linux-libvirt-deploy.go`. | Keep AAVMF and current machine selection for the build. The Noble arm64 cloud disk is built with EFI GRUB only. Boot with fresh EFI variables under each deploy provider to prove the disk's own EFI boot path works independently of the build VM. [Noble disk build source](https://git.launchpad.net/ubuntu/+source/livecd-rootfs/tree/live-build/ubuntu-cpc/hooks.d/base/disk-image-uefi.binary?h=ubuntu/noble), [Canonical ARM64 QEMU guide](https://ubuntu.com/os/docs/latest/how-to/virtualization/virtual-machines/qemu/#boot-arm64-virtual-machines-on-qemu). |

Use serial output to diagnose build boots. Preserve a graphical login
console for deploy. The UTM Ubuntu templates have displays and empty
`Serial` arrays. Libvirt requests SPICE and `--noautoconsole`. Verify
the effective GRUB console and getty on both architectures and adjust the
cloud build's console configuration if the display cannot reach a login.
See `deployments/utm/ubuntu-amd64/config.plist`,
`deployments/utm/ubuntu-arm64/config.plist` and
`pkg/deploy/linux-libvirt-deploy.go`.
[Canonical QEMU serial example](https://ubuntu.com/docs/public-images/public-images-how-to/launch-qcow-with-qemu/#option-1-booting-the-cloud-image-with-seabios).

### Build seed and provisioning

Attach a build-only `CIDATA` ISO containing ordinary cloud-config
`user-data`, `meta-data` with a unique build instance ID and
`network-config` at the ISO root. This works locally before guest
networking on both architectures. NoCloud's HTTP seed URL requires guest
networking and discovery through SMBIOS or the kernel command line.
SMBIOS discovery is architecture-specific. The installer uses a Packer-generated
seed on amd64 and `xorriso` via
`build/packer/linux/ubuntu/cloud-init/qemu-server/create-cidata.sh` on
arm64. The cloud wrappers use that helper to create a per-build seed on both
architectures and attach it while booting from the cloud disk. See
`build/packer/linux/ubuntu/linux-ubuntu-qemu.pkr.hcl` and
`build/packer/linux/ubuntu/cloud-init/qemu-server/meta-data`.
[NoCloud datasource](https://docs.cloud-init.io/en/26.1/reference/datasources/nocloud.html).

| Installer input and behavior | Cloud image recommendation and consequence |
|---|---|
| `identity` supplies the hostname, account and password hash. `ssh.install-server` enables OpenSSH, and Packer and deploy provisioning use the development login. See `build/packer/linux/ubuntu/cloud-init/qemu-server/user-data.pkrtpl`, `build/packer/linux/ubuntu/linux-ubuntu-qemu.pkr.hcl` and `pkg/provision/provision.go`. | Set the default guest hostname through metadata and explicitly create the same development account using `users`, with its password hash, primary and supplementary groups, and existing password-protected sudo behavior. Omit the `default` user entry to suppress creation of the stock cloud login. Set `ssh_pwauth` explicitly and keep superuser SSH disabled so the existing provisioning and credential guards remain applicable. See `docs/adr/0008-guest-network-security.md`. [Cloud-config modules](https://docs.cloud-init.io/en/26.1/reference/modules.html). |
| The seed selects German installer language, `de_DE.UTF-8` locale and German keyboard. It omits `timezone`, so Subiquity uses its `Etc/UTC` default. See `build/packer/linux/ubuntu/cloud-init/qemu-server/user-data.pkrtpl`. [Subiquity timezone](https://canonical-subiquity.readthedocs-hosted.com/en/latest/reference/autoinstall-reference.html#timezone). | Set `locale: de_DE.UTF-8`, `keyboard.layout: de` and `timezone: Etc/UTC` to preserve the installer settings. Generate the locale if needed and check the installed language support against the baseline. Installer language has no interactive role when booting a preinstalled disk. [Cloud-init locale, keyboard and timezone](https://docs.cloud-init.io/en/26.1/reference/yaml_examples/index_boot.html). |
| Netplan matches Ethernet names and uses DHCPv4 plus DHCPv6 unless disabled. The installer permits offline apt fallback and disables GeoIP. See `build/packer/linux/ubuntu/cloud-init/qemu-server/user-data.pkrtpl`. | Use equivalent v2 DHCP settings during the build and persist a Netplan configuration that matches Ethernet across provider NIC changes. Keep the default server renderer and use normal Noble apt repositories for provisioning. There is no installer-time mirror selection step. [Cloud-init v2 networking](https://docs.cloud-init.io/en/26.1/reference/network-config-format-v2.html). |
| The seed contains an installer-only `busctl` workaround in `early-commands` and has no `packages` or `late-commands` keys. Packer runs `cloud-init status --wait \|\| true`, ignoring the exit status, then installs packages over SSH with retries. See `build/packer/linux/ubuntu/cloud-init/qemu-server/user-data.pkrtpl` and `build/packer/linux/ubuntu/linux-ubuntu-qemu.pkr.hcl`. | Omit the installer workaround. Deliberately tighten the wait check for cloud builds because cloud-init applies the build seed. Accept only exit `0` from `cloud-init status --wait` before Packer provisions packages. Log diagnostics and fail the build on any nonzero exit, including `1` for failure and `2` for recoverable errors. Recoverable errors can therefore stop a build that could otherwise boot. Preserve the apt retries under TCG. [Cloud-init status exit codes](https://docs.cloud-init.io/en/26.1/reference/cli.html#status). |

### Disk sizing and cleanup

- **Grow the working qcow2 before boot and the filesystem during the
  build.** Use one configured virtual size for both architectures, with
  the current `64G` target as the default. Reject targets smaller than
  the source disk's virtual size. The cloud wrappers use `qemu-img convert -O qcow2`
  on the verified source to create a standalone working disk, then use
  `qemu-img resize` to grow it before boot. The cloud template attaches that
  disk explicitly on both architectures. The wrappers publish the disk by
  renaming it after Packer succeeds. For managed builds the rename hands the
  disk to the CLI's staging path, and the CLI records the source on promotion.
  See `build/packer/linux/ubuntu/linux-ubuntu-qemu-cloudimg.pkr.hcl`,
  `build/packer/linux/ubuntu/linux-ubuntu-qemu.sh` and
  `build/packer/linux/ubuntu/linux-ubuntu-on-macos.sh`.
  [QEMU resize](https://www.qemu.org/docs/master/tools/qemu-img.html#commands).
- **Verify the grown root before publishing.** On both architectures use
  cloud-init `growpart` on the root partition and synchronous `resize_rootfs`
  to expand the filesystem. Before publishing, verify the disk size, the
  root partition size against the space after the upstream boot partitions,
  and the filesystem capacity against the root partition. This makes the
  configured capacity available on the first deployed boot.
  [Cloud-init disk setup](https://docs.cloud-init.io/en/26.1/reference/yaml_examples/disk_setup.html).
- **Clean and disable cloud-init immediately before power-off.** The
  installer currently removes the D-Bus machine ID and empties the system
  machine ID at shutdown. See
  `build/packer/linux/ubuntu/linux-ubuntu-qemu.pkr.hcl`. On the cloud path,
  persist the guest's account, SSH settings and portable Netplan first,
  replacing the build-generated network configuration. Use
  `cloud-init clean --logs --seed --machine-id` to remove initialization
  state, logs and local seed state and reset the system machine ID for the
  next boot. Ensure the D-Bus machine ID cannot restore the build identity.
  Remove build-only authentication material and SSH host keys explicitly.
  Set the `cloud-init.disabled` marker in the exported guest, detach the
  seed after shutdown, and use an idempotent local first-boot service to
  run `ssh-keygen -A` as a required prerequisite of `ssh.service`, including
  when the listening socket activates it. A deployed clone comes
  up on its persisted settings with its own machine ID and host keys
  without seeking metadata or reapplying the build seed. A consumer that
  needs per-instance cloud-config would have to enable cloud-init and
  supply its own seed.
  [Cloud-init clean options](https://docs.cloud-init.io/en/26.1/reference/cli.html#clean),
  [Cloud-init disable mechanism](https://docs.cloud-init.io/en/26.1/howto/disable_cloud_init.html),
  [Systemd machine ID](https://www.freedesktop.org/software/systemd/man/latest/machine-id.html),
  [OpenSSH host key generation](https://man.openbsd.org/ssh-keygen#A).

### Resulting system

The published manifests describe the upstream disk before guest
provisioning. Use the manifests for preinstalled Debian packages and compare
the two provisioned artifacts to establish the final inventory.
[Noble amd64 manifest](https://cloud-images.ubuntu.com/releases/noble/release-20261017/ubuntu-24.04-server-cloudimg-amd64.manifest),
[Noble arm64 manifest](https://cloud-images.ubuntu.com/releases/noble/release-20261017/ubuntu-24.04-server-cloudimg-arm64.manifest).

| Area | Installer image | Proposed cloud image and consequence |
|---|---|---|
| Debian packages | The ISO supplies the default Subiquity server selection. Subiquity applies `-security` updates before the first reboot when the archive is reachable. Packer ensures `openssh-server`, `linux-virtual`, `linux-tools-virtual`, `linux-tools-generic`, `net-tools`, `qemu-guest-agent` and `spice-vdagent`. See `build/packer/linux/ubuntu/cloud-init/qemu-server/user-data.pkrtpl` and `build/packer/linux/ubuntu/linux-ubuntu-qemu.pkr.hcl`. [Subiquity updates](https://canonical-subiquity.readthedocs-hosted.com/en/latest/reference/autoinstall-reference.html#updates). | Start at the pinned Noble serial, which includes `ubuntu-server`, `openssh-server`, `cloud-init` and `cloud-guest-utils`. Use the same explicit Packer package list, including guest agents and `net-tools`, which are absent from this upstream serial. That install alone leaves packages outside the transaction at the serial's versions, so add the build-time security upgrade described above. Accept a different base inventory if requirements pass. Compare both images with `dpkg-query -W` and `apt-mark showmanual`. [amd64 manifest](https://cloud-images.ubuntu.com/releases/noble/release-20261017/ubuntu-24.04-server-cloudimg-amd64.manifest), [arm64 manifest](https://cloud-images.ubuntu.com/releases/noble/release-20261017/ubuntu-24.04-server-cloudimg-arm64.manifest). |
| Kernel | Packer installs `linux-virtual`. On amd64 and arm64 the installer baseline records `6.8.0-155-generic` as the running kernel, next boot entry and image from `linux-image-virtual`. See `build/packer/linux/ubuntu/linux-ubuntu-qemu.pkr.hcl` and `build/packer/linux/ubuntu/cloud-init/qemu-server/validate.sh`. [Installer baseline results](../benchmarks/qemu-linux-build/results/20261205T195533Z-baseline/results.jsonl). | Keep the same Noble GA 6.8 `-generic` flavour via `linux-virtual` and `linux-image-virtual`. Serial `20261017` ships the older `6.8.0-147-generic` ABI on both architectures. Provisioning with `apt-get install linux-virtual` upgrades it when the live archive offers a newer candidate. The selected ABI can differ from the recorded baseline, and older kernels and extra modules may remain installed. Check the metapackage dependencies, module inventory, GRUB entry and matching initramfs, then confirm the selected kernel with `uname -r` after reboot. [amd64 manifest](https://cloud-images.ubuntu.com/releases/noble/release-20261017/ubuntu-24.04-server-cloudimg-amd64.manifest), [arm64 manifest](https://cloud-images.ubuntu.com/releases/noble/release-20261017/ubuntu-24.04-server-cloudimg-arm64.manifest). |
| Users and groups | The seed creates one development login and delegates UID, GID and group defaults to Subiquity. See `build/packer/linux/ubuntu/cloud-init/qemu-server/user-data.pkrtpl`. | Create that login explicitly and skip the upstream cloud default login. Service accounts may differ with package choices. Compare interactive and service accounts with `getent passwd` and `getent group`, and verify the development account's UID/GID, groups, sudo and SSH behavior against the baseline. [Cloud-init users and groups](https://docs.cloud-init.io/en/26.1/reference/modules.html#users-and-groups). |
| Partitions and filesystems | The seed requests Subiquity's `direct` layout. Expect GPT and an ext4 root without LVM, with a BIOS boot partition on amd64 or a FAT EFI System Partition on arm64. Exact partition sizes and swap must be read from the built artifacts. See `build/packer/linux/ubuntu/cloud-init/qemu-server/user-data.pkrtpl` and `build/packer/linux/ubuntu/linux-ubuntu-qemu.pkr.hcl`. [Subiquity storage layout](https://canonical-subiquity.readthedocs-hosted.com/en/latest/reference/autoinstall-reference.html#storage). | Keep the Noble cloud layout. Canonical's Noble build recipe creates GPT with an ext4 root (1), a FAT32 ESP (15) and a separate ext4 boot filesystem (16) on both architectures, plus a BIOS boot partition (14) on amd64. Exact geometry, swap and mounts of the selected serial require disk inspection. Verify with `lsblk -f`, `sfdisk --dump`, `findmnt`, `swapon --show` and `df`. [Noble disk build source](https://git.launchpad.net/ubuntu/+source/livecd-rootfs/tree/live-build/ubuntu-cpc/hooks.d/base/disk-image-uefi.binary?h=ubuntu/noble). |
| Firmware | amd64 boots BIOS and arm64 boots UEFI. See `build/packer/linux/ubuntu/linux-ubuntu-qemu.pkr.hcl`. | Keep the same firmware selections. The amd64 cloud disk brings EFI boot files as well as BIOS GRUB. Check the active boot mode and verify arm64 with fresh EFI variables. [Noble disk build source](https://git.launchpad.net/ubuntu/+source/livecd-rootfs/tree/live-build/ubuntu-cpc/hooks.d/base/disk-image-uefi.binary?h=ubuntu/noble). |
| Snap | The QEMU server seed and base provisioner specify no Snap changes, so verify what ships with the installed ISO using `snap list` and `dpkg-query -W snapd`. See `build/packer/linux/ubuntu/cloud-init/qemu-server/user-data.pkrtpl` and `build/packer/linux/ubuntu/linux-ubuntu-qemu.pkr.hcl`. | Keep the `snapd` Debian package and leave the Noble cloud seed as shipped. Both manifests include `snapd`, and Canonical documents that these Noble cloud images preseed no snaps by default. This preserves the ability to install snaps later without adding a seeding step to match an unverified ISO inventory. Compare `snap list` after provisioning on both architectures. [Noble release notes](https://documentation.ubuntu.com/release-notes/24.04/#public-cloud-cloud-images), [amd64 manifest](https://cloud-images.ubuntu.com/releases/noble/release-20261017/ubuntu-24.04-server-cloudimg-amd64.manifest), [arm64 manifest](https://cloud-images.ubuntu.com/releases/noble/release-20261017/ubuntu-24.04-server-cloudimg-arm64.manifest). |

### Deploy compatibility and verification

| Provider | Required behavior for the cloud-built artifact |
|---|---|
| UTM on macOS | The bundle creator copies or APFS-clones the existing qcow2 into the VM. The templates boot an IDE disk on amd64 and VirtIO on arm64, without attaching a seed. Verify the default network, graphical console login, SSH and guest-agent address discovery using both templates. See `pkg/deploy/macos-silicon-deploy.go`, `deployments/utm/create-utm-vm.sh`, `deployments/utm/ubuntu-amd64/config.plist`, `deployments/utm/ubuntu-arm64/config.plist` and `pkg/provision/utm_address.go`. |
| libvirt on Linux | The deploy path clones the qcow2 with `qemu-img convert` and imports it as a VirtIO disk without a seed. It requests guest-agent and SPICE channels and uses e1000 on amd64 and VirtIO networking on arm64. Verify disk boot, console login, DHCP/DNS, guest-agent readiness and SSH provisioning. See `pkg/deploy/linux-libvirt-deploy.go`, `pkg/provision/libvirt_network.go` and `pkg/provision/provision.go`. |

For the follow-up implementation:

1. Compare both sources on each architecture. Inspect the artifact with
   `qemu-img info --backing-chain` to confirm one standalone qcow2 and the
   requested virtual size. Take the system inventories above after guest
   provisioning and boot. Check the security upgrade result in the build
   log. Verify locale, keyboard, `Etc/UTC`, network and installer-specific
   kernel and swap differences before accepting the delta.
2. Deploy two clones from one cloud-built artifact without the build seed
   on each provider. Verify distinct machine IDs and SSH host-key
   fingerprints, stable values across reboots, working address discovery,
   named-guest hostname updates, and normal provisioner access. Named
   guest updates use the guest agent in `pkg/deploy/guest_identity.go`.
3. Use current installer seed and QEMU argument fixtures as byte-for-byte
   compatibility gates. Exercise Linux amd64/KVM, Linux arm64/TCG and
   Apple Silicon arm64/HVF for build validation. For timing, preserve the
   installer phase definition and record cloud boot-to-SSH separately.
   Compare provisioning, export and total using the repeat policy in
   `docs/benchmarks/qemu-linux-build/README.md`. See
   `pkg/build/qemu_user_data_test.go`, `pkg/build/qemu_argv_golden_test.go`
   and `build/packer/linux/ubuntu/README.md`.

## Consequences

| Option | Benefit | Cost |
|---|---|---|
| Installer only | Current server package, layout and deploy behavior. | Continues to pay the full Subiquity cost shown in the baseline. |
| Cloud image opt-in | Skips Subiquity on request and keeps the existing installer as the default. Gives users a way to compare builds and revert by building with the installer source. | Adds a second source to validate and update. Users opting in accept the cloud package and partition differences that pass verification. |
| Cloud image default for server | Gives ordinary server builds the benefit after verification. | Applies the cloud image differences to every new default server build. Requires a deliberate default change after compatibility and timing results are available. |

Recommend **cloud image opt-in**. This targets the longest measured phase
and lets the team verify the deploy contract before considering a new default.

## Decisions

The following answers to the open questions were accepted together with the
recommended rollout.

1. **Rollout:** the cloud image is opt-in. `installer` stays the default for
   every Ubuntu build. Changing the server default needs a new decision
   after compatibility and timing results are available.
2. **Signature verification:** GPG verification of `SHA256SUMS` happens when
   the pin is updated, following the documented procedure in
   `build/packer/linux/ubuntu/README.md`. Every build verifies the checked-in
   SHA-256 before it opens the download as a disk. A missing or mismatched
   pin fails the build.
3. **Security updates:** cloud builds run `unattended-upgrade` after the base
   package install on both architectures, inside the `apt_base` provisioning
   phase. The build fails if the package index refresh or the upgrade fails.
4. **Firmware:** amd64 keeps SeaBIOS. arm64 uses the pinned AAVMF code with a
   fresh variables file for each build. OVMF on amd64 is not a release gate.
5. **Partition layout:** keep the upstream GPT layout. cloud-init `growpart`
   and `resize_rootfs` grow the root, and the build checks the disk,
   partition and filesystem sizes before it publishes the image.
6. **Kernels:** keep the upstream kernel package set. Provisioning still
   installs `linux-virtual`, and the validation check requires its kernel
   for the next boot.
7. **Base packages:** use the same explicit package list as the installer
   path. The base inventory may differ if the runtime checks pass.
8. **Snap:** keep the upstream `snapd` package and seed state.
9. **First boot:** deployments boot without a seed. Before power-off the
   build persists the account, SSH settings and a portable Netplan
   configuration, runs `cloud-init clean --logs --seed --machine-id`,
   removes the D-Bus machine ID, SSH host keys and build-only
   authentication, creates `/etc/cloud/cloud-init.disabled` and installs an
   idempotent `ssh-keygen -A` unit that must succeed before `ssh.service` starts.
   The build seed is detached and never part of the artifact.
10. **cloud-init status:** only exit `0` from `cloud-init status --wait` is
    accepted. Any other exit logs `cloud-init status --long` and the log
    tail, then fails the build.

Further points settled with these answers:

- **Password authentication** stays enabled: the seed sets
  `ssh_pwauth: true` and the build persists `PasswordAuthentication yes` in an
  `sshd_config.d` drop-in, so the setting survives once cloud-init is
  disabled. Root SSH login stays disabled.
- **Simple Streams index size:** about 18.1 MiB (3.5 MiB compressed) per
  Renovate lookup, as noted under Pinning and updates. Both architectures
  form one Renovate group.
- **Performance switches:** the cloud template accepts the disk cache,
  discard, detect-zeroes and aio switches, the amd64 network device, the TCG
  CPU model, thread, translation block size and CPU count switches, the
  arm64 machine options and EFI switches, and the DHCPv6, apt timer, unsafe
  dpkg I/O, batched apt, LZ4 initramfs, apt proxy and validation switches.
  It rejects `perf_amd64_disk_interface`, `perf_export_method`,
  `perf_minimal_source`, `perf_autoinstall_virtual_kernel`,
  `perf_keep_installer_kernel` and `perf_skip_optional_software`, which only
  change the installer path. `build/packer/linux/ubuntu/README.md` keeps the
  list.
- **Benchmarks:** result rows carry an optional `install_source` field;
  rows without it are installer builds. A cloud run keeps the installer
  phase names for provisioning and reports boot to SSH as `cloud_boot`.

The implementation adds `linux-ubuntu-qemu-cloudimg.pkr.hcl` and
`cloud-init/qemu-cloudimg/` beside the unchanged installer template and seed,
and selects them with `sailwright build ubuntu --type server
--install-source cloudimg`. Direct wrapper builds require `--install-source
cloudimg` and an explicit `--artifact-output-path` outside the managed cache.

## Amendment: upgrade default and Hyper-V tools (2026-12-07)

- **Security updates (Decision 3):** cloud builds now default to the `batch`
  upgrade mode, one `apt-get full-upgrade` with all pending security and
  other updates, including phased updates. It was the fastest measured mode
  that applies updates. `unattended` (the former default, security updates
  only) and `off` stay selectable through `perf_cloudimg_upgrade`. The build
  still fails if the index refresh or the upgrade fails.
- **Base packages (Decision 7):** both QEMU templates drop
  `linux-cloud-tools-common`. Its Hyper-V daemons wait for a VMBus device
  that QEMU does not provide and then fail. The validation check
  `hyperv_tools` rejects them. The Hyper-V build keeps its guest tools.
