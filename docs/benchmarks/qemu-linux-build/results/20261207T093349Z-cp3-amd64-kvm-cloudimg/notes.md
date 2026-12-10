# Checkpoint 3 amd64/KVM cloud image variants

Ubuntu Server 24.04 ran as an amd64 guest with KVM on a Linux container
host. The session interleaved seven variants with three repetitions each
using seed 1319. It measured how the cloud image, VM switches and upgrade
modes affect build time and disk usage.

Before each build, the host passed the KVM preflight, free-disk, no-other-VM
and free-port checks. The cloud image was cached before the session, so no
timed run downloaded it. An unmeasured smoke build of `c1-a-batch-apt` passed
the guest checks. All 21 measured runs passed validation.

## Total build times

The baseline uses the installer defaults. C1 uses the pinned Ubuntu cloud
image with the apt proxy off. A combines A2 (unsafe disk caching, with
discard and detect-zeroes set to unmap) and A3 (virtio-net-pci). A1 would
switch the disk interface to virtio-scsi. The cloud image disk is always
virtio-blk, so the cloud variants omit A1. D1 runs guest `fstrim` before
shutdown. The `c1`, `c1-a` and `c1-a-d1` variants use the default `unattended`
upgrade mode. The other cloud variants use `batch` or `off`, as named.
[Variant matrix](../../matrix-cp3-amd64.json) · [Phase medians and speedups](summary.md)

`c1-a-batch-apt` adds `perf_unsafe_dpkg_io` and `perf_batch_apt`. It omits
`perf_mask_apt_timers` because of a known defect with `batch` mode. In an
unmeasured smoke build with that switch enabled, the apt package upgrade
left the masked timers in a failed state after unmasking, and the systemd
guest check failed.

Spread is max minus min. Deltas use the new baseline median (585 s) and the
best installer variant from the previous session (A1+A2+A3+D1, 512 s).

| Variant | Median (s) | Min (s) | Max (s) | Spread (s) | Delta vs. baseline (s) | Delta vs. baseline (%) | Delta vs. best installer (s) | Delta vs. best installer (%) |
|---------|-----------:|--------:|--------:|-----------:|-----------------------:|-----------------------:|-----------------------------:|-----------------------------:|
| `baseline` | 585 | 571 | 590 | 19 | 0 | 0.0 | +73 | +14.3 |
| `c1` | 533 | 516 | 881 | 365 | -52 | -8.9 | +21 | +4.1 |
| `c1-a` | 474 | 425 | 504 | 79 | -111 | -19.0 | -38 | -7.4 |
| `c1-a-d1` | 473 | 458 | 498 | 40 | -112 | -19.1 | -39 | -7.6 |
| `c1-a-batch` | 247 | 242 | 250 | 8 | -338 | -57.8 | -265 | -51.8 |
| `c1-a-batch-apt` | 238 | 238 | 242 | 4 | -347 | -59.3 | -274 | -53.5 |
| `c1-a-off` | 183 | 183 | 186 | 3 | -402 | -68.7 | -329 | -64.3 |

## Disk usage

Sizes are medians in GiB. Allocated artifact deltas use the new baseline
and the previous session's best installer variant (3519 MiB, or 3.437 GiB).
Run directory peak deltas use the new baseline. The installer used a
3.80 GiB cached ISO, and the cloud variants used a 0.58 GiB cached cloud
image. None of the runs used an apt cache.

| Variant | Artifact allocated (GiB) | Artifact apparent (GiB) | Run directory peak (GiB) | Allocated delta vs. baseline (%) | Allocated delta vs. best installer (%) | Peak delta vs. baseline (%) |
|---------|-------------------------:|------------------------:|-------------------------:|---------------------------------:|---------------------------------------:|----------------------------:|
| `baseline` | 4.471 | 4.471 | 8.984 | 0.0 | +30.1 | 0.0 |
| `c1` | 2.528 | 3.184 | 2.933 | -43.5 | -26.4 | -67.4 |
| `c1-a` | 2.556 | 3.132 | 2.987 | -42.8 | -25.6 | -66.7 |
| `c1-a-d1` | 2.523 | 3.206 | 2.877 | -43.6 | -26.6 | -68.0 |
| `c1-a-batch` | 2.650 | 2.853 | 2.682 | -40.7 | -22.9 | -70.1 |
| `c1-a-batch-apt` | 2.518 | 2.736 | 2.580 | -43.7 | -26.7 | -71.3 |
| `c1-a-off` | 2.510 | 2.582 | 2.511 | -43.9 | -27.0 | -72.1 |

## Upgrade modes and switch effects

After the base package install, `unattended` applied 81 security updates.
`batch` applied all 105 pending updates, including those 81. `off` skipped
the upgrade step and left all 105 pending, including security fixes. All
three modes got the same next kernel (6.8.0-155) from the base packages.

On `c1-a`, batch was 227 s faster than unattended and applied more updates.
The allocated artifact grew by 0.09 GiB. The apt accelerators saved another
9 s and 0.13 GiB of allocated space. `perf_batch_apt` skipped recommended
packages, leaving 11 fewer new packages to install. The template's restore
step also ran `fstrim` during finalization. Use `c1-a-batch-apt` for the
fastest and smallest build with all updates applied (238 s and 2.52 GiB
allocated). `c1-a-off` was 64 s faster and used 0.14 GiB less allocated
space than `c1-a-batch`. It was the fastest and smallest overall, with
security and other updates still pending.

A lowered the C1 median by 59 s, within C1's run-to-run noise and in the
same direction as the installer measurements. Allocated size changed little.
D1 changed the median by only 1 s and saved 0.03 GiB (1.3%) of allocated
space. The cloud image disk already uses `discard=unmap`.

## Run-to-run noise

C1 r2 took 881 s. Its base package install took 474 s, compared with
137–152 s in the other unattended-mode runs. The extra time went into
unpacking and configuring packages, and the unattended upgrade itself
took a typical 332 s. The previous session's C1 outlier showed the same
pattern. The run passed validation and was kept without a rerun.

Unattended upgrades took 229–341 s. That variation contributed to the
spread in C1 and drove the 79 s spread in `c1-a`. The batch and off variants
all had spreads of 8 s or less. Run directory usage was sampled every 10 s.
Installer peaks varied from 8.6 to 9.2 GiB and were higher than in the
previous session. Cloud peaks varied little within each variant. With
n = 3, the data support coarse conclusions. The gains from `batch` and
`off` over `c1-a` are much larger than the spread within those variants.

## Comparison with the previous session

The installer baseline medians were 585 s here and 587 s previously. C1
medians were 533 s and 554 s, with one C1 outlier in each session (881 s and
859 s). The C1 allocated artifact was about 2.53 GiB in both sessions.
[Previous checkpoint 2 results](../20261206T204407Z-cp2-amd64-kvm-rerun/notes.md)

## Regenerating the summary and plots

Run from the repository root with Matplotlib 3.11.2 in the plotting environment.

```bash
python -m scripts.bench.bench plot \
  --session docs/benchmarks/qemu-linux-build/results/20261207T093349Z-cp3-amd64-kvm-cloudimg \
  --waterfall-order baseline,c1,c1-a,c1-a-d1,c1-a-batch,c1-a-batch-apt,c1-a-off
```
