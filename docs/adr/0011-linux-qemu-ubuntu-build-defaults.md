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
so its defaults carry over the installer results. On arm64/TCG the cloud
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
- **Install source.** The server type builds from the cloud image unless
  `--install-source` is given; an explicit flag always wins. The desktop
  type and `--install-source installer` keep the installer. The resolved
  source is the one recorded in the artifact marker and used by the
  dependency downloads and the artifact reuse check, so an existing installer
  image is rebuilt once under the new default.
- **`build all`.** The server target gets the cloud image default and the
  other targets keep the installer. An explicit `--install-source cloudimg`
  with `all` is still rejected; an explicit `installer` applies to every
  target.
- **Prebuilt offer.** The published images come from the installer, so the
  cloud image default builds locally without the offer. Desktop builds,
  `--install-source installer` and the opt-out keep the offer.

### Default switches

| Build | Install source | Switches |
|-------|----------------|----------|
| Server, amd64 | `cloudimg` | `perf_disk_cache=unsafe`, `perf_disk_discard=unmap`, `perf_disk_detect_zeroes=unmap`, `perf_amd64_net_device=virtio-net-pci`, `perf_cloudimg_upgrade=batch`, `perf_unsafe_dpkg_io=true`, `perf_batch_apt=true`, `perf_mask_apt_timers=true` |
| Server, arm64 | `cloudimg` | as amd64 without `perf_amd64_net_device` |
| Desktop or `--install-source installer`, amd64 | `installer` | `perf_amd64_disk_interface=virtio-scsi`, `perf_disk_cache=unsafe`, `perf_disk_discard=unmap`, `perf_disk_detect_zeroes=unmap`, `perf_amd64_net_device=virtio-net-pci`, `perf_fstrim=true` |
| Desktop or `--install-source installer`, arm64 | `installer` | `perf_disk_cache=unsafe`, `perf_disk_discard=unmap`, `perf_disk_detect_zeroes=unmap`, `perf_fstrim=true` |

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

### Opt-out

`sailwright build --legacy-defaults` or `SAILWRIGHT_LEGACY_BUILD_DEFAULTS=1`
(also `true`, `yes`, `on`) restores the former defaults: the installer for
the server type and no `PKR_VAR_perf_*` set by sailwright. The wrapper then
gets exactly the arguments and environment it got before. Explicitly
exported `PKR_VAR_perf_*` variables still apply, as they always did.

## Consequences

- **Disk cache `unsafe` applies only during the build.** QEMU ignores guest
  flushes while Packer runs. A host crash or power loss during the build can
  leave a broken build output, never a broken published image: the build
  writes to a staged path, the guest shuts down cleanly and the image is
  flushed and published only after Packer succeeds. Deployed VMs do not use
  the build's QEMU arguments.
- **dpkg `force-unsafe-io` applies only during the build.** The build removes
  the dpkg drop-in and restores the `man-db` trigger before sealing the
  image, so the deployed system uses safe dpkg I/O.
- **The `batch` upgrade applies all pending updates,** security and
  non-security, including phased updates, not only the security updates of
  `unattended`. Two builds from the same cloud image pin can ship different
  package versions as the archive changes. Set
  `PKR_VAR_perf_cloudimg_upgrade=unattended` to keep security-only updates.
- **Apt timers are masked only at runtime** (`systemctl mask --runtime`) and
  unmasked in finalization; the cloud image build fails if an apt timer is
  not enabled in the sealed image.
- **Existing installer images are rebuilt** on the first default server
  build, because the artifact marker records a different install source.
- **Exported installer-only switches now fail a default server build:** the
  cloud image wrapper rejects `perf_amd64_disk_interface`,
  `perf_export_method`, `perf_minimal_source`,
  `perf_autoinstall_virtual_kernel`, `perf_keep_installer_kernel` and
  `perf_skip_optional_software`. Pass `--install-source installer` or
  `--legacy-defaults` to keep using them.
- **The benchmark adapter always passes `--install-source`,** the installer
  too, so a matrix never depends on a default. It still runs the wrapper
  directly and applies no build defaults.
- **Golden fixtures:** the fixtures of the template defaults stay unchanged.
  `pkg/build/testdata/qemu-argv/linux-defaults/` records the four default
  renderings (server cloud image and desktop, amd64 and arm64).
