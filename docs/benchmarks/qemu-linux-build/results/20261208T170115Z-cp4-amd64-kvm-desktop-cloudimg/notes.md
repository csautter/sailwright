# Ubuntu Desktop from the cloud image on amd64/KVM

Ubuntu 24.04 Desktop ran as an amd64 guest with KVM on a Linux amd64
container host, with 4 vCPUs and 4096 MiB of memory. The session alternated
the installer and cloud-image variants for three repetitions each, using
seed 3131. Both variants ran with the apt proxy off.

`installer-desktop` uses the Linux installer desktop defaults, including
virtio-scsi, the disk and network switches, and guest trim. `cloudimg-desktop`
starts with the pinned Ubuntu server cloud image, uses the Linux cloud-image
switches, runs the batch upgrade, and installs the base and desktop packages
in one apt transaction. The wrapper receives an explicit install source for
every run. [Variant matrix](../../matrix-cp4-desktop-cloudimg.json)

## Build time

Time is the Packer `total` phase. Each row lists the three observations in run
order and the medians of the named phases.

| Variant | Packer totals (s) | Median total (s) | `apt_base` (s) | `apt_desktop` (s) | `finalize` (s) |
|---------|------------------:|-----------------:|---------------:|------------------:|---------------:|
| `installer-desktop` | 923, 550, 508 | 550 | 19 | 94 | 0 |
| `cloudimg-desktop` | 569, 680, 326 | 569 | 112 | 399 | 4 |

The cloud-image median was 19 s (3.5%) longer. Its cloud boot took 14 s in
each run, and the installer phase on the ISO path took 356–380 s. Package
provisioning varied more than the total median difference. The cloud-image
`apt_desktop` transaction took 117–529 s, while the installer's desktop-only
transaction took 78–470 s. All valid runs count toward the medians.

## Disk usage

| Variant | Artifact allocated (GiB) | Artifact apparent (GiB) | Run directory peak (GiB) |
|---------|-------------------------:|------------------------:|-------------------------:|
| `installer-desktop` | 4.412 | 4.412 | 5.351 |
| `cloudimg-desktop` | 3.703 | 3.829 | 3.817 |

These are medians. The cloud-image variant allocated 16.1% less space for
the final artifact.

## Validation

All six builds passed the pre-build host checks and the harness and
independent verifier. The installer reported 13 passing guest checks in
each run. The cloud image reported 26 in each run, including live
NetworkManager ownership, DNS, and the seal check for persistent build
state. The session ran once. [Summary](summary.md)

## Regenerating the summary and plots

From the repository root with Matplotlib 3.11.2 installed in the plotting
environment, run the following command.

```bash
python -m scripts.bench.bench plot \
  --session docs/benchmarks/qemu-linux-build/results/20261208T170115Z-cp4-amd64-kvm-desktop-cloudimg \
  --baseline installer-desktop \
  --waterfall-order installer-desktop,cloudimg-desktop
```
