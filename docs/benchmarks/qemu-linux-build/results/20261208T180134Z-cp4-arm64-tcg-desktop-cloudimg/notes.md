# Ubuntu Desktop from the cloud image on arm64/TCG

Ubuntu 24.04 Desktop ran as an arm64 guest emulated with TCG on a Linux
amd64 container host, with 4 vCPUs and 4096 MiB of memory. The session ran
the cloud-image and installer variants once each, in that order, using seed
6431. Both variants ran with the apt proxy off.

`installer-desktop` uses the Linux arm64 installer desktop defaults,
including the disk switches and guest trim. `cloudimg-desktop` starts from
the pinned Ubuntu server cloud image, uses the Linux arm64 cloud-image
switches, runs the batch upgrade, and installs the base and desktop packages
in one apt transaction. Each run selects its install source explicitly.
[Variant matrix](../../matrix-cp4-desktop-cloudimg-arm64.json)

## Build time

| Variant | Packer total (s) | ISO install (s) | Cloud boot (s) | `apt_base` (s) | `apt_desktop` (s) | `finalize` (s) |
|---------|-----------------:|----------------:|---------------:|---------------:|------------------:|---------------:|
| `installer-desktop` | 9,293 | 7,570 | – | 372 | 1,192 | 8 |
| `cloudimg-desktop` | 4,668 | – | 140 | 2,256 | 1,976 | 119 |

The cloud-image run took 4,625 s (49.8%) less than the installer run. The
installer spent 7,570 s on ISO installation, while the cloud image spent
more time in its batch upgrade and combined package install. The difference
is an observation from one run per variant under emulation.

## Disk usage

| Variant | Artifact allocated (GiB) | Artifact apparent (GiB) | Run directory peak (GiB) |
|---------|-------------------------:|------------------------:|-------------------------:|
| `installer-desktop` | 4.821 | 5.277 | 5.341 |
| `cloudimg-desktop` | 4.019 | 4.276 | 4.269 |

The cloud-image artifact allocated 16.6% less space.

## Validation

Both builds passed the pre-build host checks and the harness and independent
verifier. The installer reported 13 passing guest checks, and the cloud image
reported 26, including live NetworkManager ownership, DNS, and the seal
check for persistent build state. The session ran once. [Summary](summary.md)

## Regenerating the summary and plots

From the repository root with Matplotlib 3.11.2 installed in the plotting
environment, run the following command.

```bash
python -m scripts.bench.bench plot \
  --session docs/benchmarks/qemu-linux-build/results/20261208T180134Z-cp4-arm64-tcg-desktop-cloudimg \
  --baseline installer-desktop \
  --waterfall-order installer-desktop,cloudimg-desktop
```
