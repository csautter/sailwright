# Ubuntu Desktop install sources after suspending needrestart

Ubuntu 24.04 Desktop ran as an amd64 guest with KVM on a Linux container
host, with 4 vCPUs and 4096 MiB of memory. The session alternated installer
and cloud-image builds for three repetitions each with seed 3232. Both
variants used the same switches as the previous amd64 comparison and ran
with the apt proxy off. [Variant matrix](../../matrix-cp5-desktop-cloudimg.json)
[Previous comparison](../20261208T170115Z-cp4-amd64-kvm-desktop-cloudimg/notes.md)

The installer starts from the live-server ISO. The cloud-image variant
starts from the pinned Ubuntu server cloud image, runs the batch upgrade
and combines the base and desktop package installs. The explicit package
transactions in both templates suspend needrestart for the duration of
the command.

## Build time

Times are the Packer `total` phase. Each row gives the totals in run
order and the medians of the named phases.

| Variant | Packer totals (s) | Median total (s) | `apt_base` (s) | `apt_desktop` (s) | `finalize` (s) |
|---------|------------------:|-----------------:|---------------:|------------------:|---------------:|
| `installer-desktop` | 511, 532, 518 | 518 | 17 | 73 | 0 |
| `cloudimg-desktop` | 251, 244, 232 | 244 | 93 | 92 | 4 |

The cloud-image median was 274 s lower, a 52.9% reduction. The installer
spent a median of 367 s between its VNC boot commands and SSH connection.
The cloud image booted and connected to SSH in a median of 13 s. This
saved time even with the batch upgrade in `apt_base` and the combined
install in `apt_desktop`. The previous amd64 comparison had a 399 s
cloud-image `apt_desktop` median and recorded needrestart service
restarts. The current median for that phase was 92 s.

## Disk usage

| Variant | Artifact allocated (GiB) | Artifact apparent (GiB) | Run directory peak (GiB) |
|---------|-------------------------:|------------------------:|-------------------------:|
| `installer-desktop` | 4.469 | 4.469 | 7.341 |
| `cloudimg-desktop` | 3.706 | 3.838 | 3.819 |

Disk figures are medians. The cloud-image artifact allocated 17.1% less
space.

## Validation

All six builds passed the pre-build host checks, the harness and an
independent check of the raw Packer logs. The installer passed 13 guest
checks per run and the cloud image passed 26 per run, including live
NetworkManager ownership, DNS and sealed build state. Both apt phases in
every run showed a suspension message and zero needrestart restart
blocks. The session ran once and covered amd64 only. [Summary](summary.md)

## Regenerating the summary and plots

From the repository root with Matplotlib 3.11.2 installed in the plotting
environment, run the following command.

```bash
python -m scripts.bench.bench plot \
  --session docs/benchmarks/qemu-linux-build/results/20261210T084859Z-cp5-amd64-kvm-desktop-cloudimg \
  --baseline installer-desktop \
  --waterfall-order installer-desktop,cloudimg-desktop
```
