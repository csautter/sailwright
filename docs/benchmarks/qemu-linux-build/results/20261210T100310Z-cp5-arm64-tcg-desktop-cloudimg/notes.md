# Ubuntu Desktop on arm64/TCG after suspending needrestart

Ubuntu 24.04 Desktop ran as an arm64 guest emulated with TCG on a Linux
amd64 container host, with 4 vCPUs and 4096 MiB of memory. The session ran
the cloud-image and installer variants once each, in that order, using seed
6432. Both used the same switches as the previous arm64 comparison and ran
with the apt proxy off. [Variant matrix](../../matrix-cp4-desktop-cloudimg-arm64.json)
[Previous comparison](../20261208T180134Z-cp4-arm64-tcg-desktop-cloudimg/notes.md)

## Build time

| Variant | Packer total (s) | ISO install (s) | Cloud boot (s) | `apt_base` (s) | `apt_desktop` (s) | `finalize` (s) |
|---------|-----------------:|----------------:|---------------:|---------------:|------------------:|---------------:|
| `installer-desktop` | 9,382 | 7,724 | – | 355 | 1,139 | 8 |
| `cloudimg-desktop` | 3,909 | – | 145 | 2,083 | 1,378 | 124 |

The cloud-image run took 5,473 s (58.3%) less than the installer run. Its
desktop apt phase took 1,378 s, down from 1,976 s in the previous session,
whose raw log recorded a 585 s needrestart restart block. Each session
provides one observation per variant under emulation.

## Disk usage

| Variant | Artifact allocated (GiB) | Artifact apparent (GiB) | Run directory peak (GiB) |
|---------|-------------------------:|------------------------:|-------------------------:|
| `installer-desktop` | 5.212 | 5.738 | 5.802 |
| `cloudimg-desktop` | 4.029 | 4.123 | 4.161 |

The cloud-image artifact allocated 22.7% less space.

## Validation

Both builds passed the pre-build host checks, the harness, and independent
verification of the raw Packer logs. The cloud image passed all 26 guest
checks, including NetworkManager ownership, DNS, and the build state seal.
The installer passed all 13 guest checks. Each of the four apt phases logged
one suspension message and zero needrestart restart blocks. [Summary](summary.md)

## Regenerating the summary and plots

From the repository root with Matplotlib 3.11.2 installed in the plotting
environment, run the following command.

```bash
python -m scripts.bench.bench plot \
  --session docs/benchmarks/qemu-linux-build/results/20261210T100310Z-cp5-arm64-tcg-desktop-cloudimg \
  --baseline installer-desktop \
  --waterfall-order installer-desktop,cloudimg-desktop
```
