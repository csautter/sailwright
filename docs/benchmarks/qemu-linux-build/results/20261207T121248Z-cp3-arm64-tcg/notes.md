# Checkpoint 3 arm64/TCG re-runs

**n = 1 per variant.** Single measurements give no run-to-run spread, so
differences of a few percent are too small to interpret.

Ubuntu Server 24.04 ran as an arm64 guest under TCG on an amd64 Linux
container host. The session ran four variants once each in a fixed priority
order: `a2-d1`, `c1-a2-batch-apt`, `c1-a2-d1`, then `baseline`. Seed 9 was
chosen to produce that order. The session completes the arm64 picture: it
repeats the two runs of the previous night session that were invalid on
single-shot network guest checks (A2+D1 and C1+A2+D1; the guest checks have
since been hardened), adds a baseline with disk metrics, and maps the fastest
amd64/KVM cloud image variant that still applies updates to arm64 (`c1-a-off`
was faster there but skips the upgrade).

The baseline uses the installer with default switches. C1 uses the pinned
Ubuntu cloud image with the apt proxy off. On arm64, A2 only sets
`perf_disk_cache=unsafe`, because the arm64 drive defaults already use
`discard=unmap` and `detect-zeroes=unmap`. D1 runs guest `fstrim` with
`perf_fstrim=true`. `c1-a2-d1` uses the default `unattended` upgrade mode.
`c1-a2-batch-apt` is the amd64 `c1-a-batch-apt` without A3
(`perf_amd64_net_device`), which is amd64-only: C1 with A2, upgrade mode
`batch` and the apt accelerators `perf_unsafe_dpkg_io` and `perf_batch_apt`.
As on amd64, it omits `perf_mask_apt_timers` because of a known defect with
`batch` mode.
[Variant matrix](../../matrix-cp3-arm64.json) ·
[Upgrade modes](../../../../../build/packer/linux/ubuntu/README.md) ·
[Summary](summary.md)

Before each build, the host passed the preflight, free-disk, no-other-VM and
free-port checks. The cloud image was cached and its checksum verified before
the session, so no timed run downloaded it. The apt proxy was off in all
variants.

## Build time

Deltas use today's baseline (8147 s), the checkpoint 1 arm64/TCG baseline
(7797 s) and the C1 run of the previous night session (9889 s).
[Checkpoint 1 baseline](../20261205T195533Z-baseline/summary.md) ·
[Previous night session](../20261206T232457Z-cp2-arm64-tcg/notes.md)

| Variant | Total (s) | Delta vs. baseline (s) | Delta vs. baseline (%) | Delta vs. checkpoint 1 (s) | Delta vs. checkpoint 1 (%) | Delta vs. previous C1 (s) | Delta vs. previous C1 (%) |
|---------|----------:|-----------------------:|-----------------------:|---------------------------:|---------------------------:|--------------------------:|--------------------------:|
| `baseline` | 8147 | 0 | 0.0 | +350 | +4.5 | -1742 | -17.6 |
| `a2-d1` | 7560 | -587 | -7.2 | -237 | -3.0 | -2329 | -23.6 |
| `c1-a2-d1` | 11436 | +3289 | +40.4 | +3639 | +46.7 | +1547 | +15.6 |
| `c1-a2-batch-apt` | 2709 | -5438 | -66.7 | -5088 | -65.3 | -7180 | -72.6 |

Main phases in seconds. For the cloud variants, `install` is the image
staging and `cloud_boot` the boot to SSH.

| Variant | `boot` | `install` | `cloud_boot` | `cloudinit` | `apt_base` | `finalize` | `shutdown` | Total |
|---------|-------:|----------:|-------------:|------------:|-----------:|-----------:|-----------:|------:|
| `baseline` | 12 | 7532 | – | 29 | 492 | 0 | 30 | 8147 |
| `a2-d1` | 12 | 6948 | – | 30 | 479 | 0 | 29 | 7560 |
| `c1-a2-d1` | – | 136 | 143 | 46 | 11110 | 32 | 37 | 11436 |
| `c1-a2-batch-apt` | – | 131 | 138 | 47 | 2405 | 42 | 36 | 2709 |

## Disk usage

Sizes in GiB. Allocated artifact deltas use today's baseline, the checkpoint 1
baseline (4.889 GiB) and the previous C1 run (2.790 GiB). The installer used a
3.56 GiB cached ISO, the cloud variants a 0.57 GiB cached cloud image.

| Variant | Artifact allocated | Artifact apparent | Run directory peak | Allocated delta vs. baseline (%) | Allocated delta vs. checkpoint 1 (%) | Allocated delta vs. previous C1 (%) |
|---------|-------------------:|------------------:|-------------------:|---------------------------------:|-------------------------------------:|------------------------------------:|
| `baseline` | 5.092 | 5.092 | 5.155 | 0.0 | +4.1 | +82.5 |
| `a2-d1` | 3.539 | 4.831 | 4.895 | -30.5 | -27.6 | +26.8 |
| `c1-a2-d1` | 2.787 | 3.254 | 3.246 | -45.3 | -43.0 | -0.1 |
| `c1-a2-batch-apt` | 2.743 | 2.958 | 2.929 | -46.1 | -43.9 | -1.7 |

## Findings

On the same cloud image, `apt_base` took 2405 s in `c1-a2-batch-apt` and
11110 s in `c1-a2-d1`. `c1-a2-batch-apt` combines upgrade mode `batch` with
the apt accelerators `perf_unsafe_dpkg_io` and `perf_batch_apt` and has no D1, so
this session does not isolate the effect of each switch. The
[amd64/KVM cloud image session](../20261207T093349Z-cp3-amd64-kvm-cloudimg/notes.md)
has a batch-only variant (`c1-a-batch`) for the effect of the upgrade mode
alone. The build logs suggest that `needrestart` service restarts during the
unattended upgrade account for part of the gap; this was not measured.

`c1-a2-batch-apt` is the fastest and smallest arm64 build measured so far:
2709 s (-65.3% vs. checkpoint 1, -66.7% vs. today's baseline) and 2.743 GiB
allocated (-43.9% vs. checkpoint 1). Its finalize step also ran `fstrim`,
as the template's restore step for `perf_unsafe_dpkg_io`.

`c1-a2-d1` with `unattended` took 11436 s, slower than the installer and
1547 s (15.6%) slower than the previous C1 run, almost all in `apt_base`
(11110 s vs. 9542 s). No benefit from A2 and D1 is visible at n = 1; the
difference to the previous C1 run is within what a single long unattended
upgrade under TCG can vary. D1 made no measurable difference to the cloud
image's allocated size (2.787 vs. 2.790 GiB in the previous C1 run; different
sessions, n = 1).

A2+D1 on the installer saved 587 s (7.2%) against today's baseline, almost
all in `install`. It saved 30.5% allocated artifact size through `fstrim`;
the apparent size changed little (4.831 vs. 5.092 GiB).

## Noise and limits

All runs are single measurements under TCG. Today's baseline was 350 s
(4.5%) slower than the checkpoint 1 baseline, almost all in `install`
(7532 vs. 7185 s); `apt_base` was unchanged (492 vs. 491 s). The cause was
not identified. Both used the same pinned ISO, and the build template changed
between the checkpoints only in guest checks and image preparation.
Differences of that order between single runs are not significant. The gain
from the batch upgrade is far outside it.

All four runs passed validation: 10 of 10 guest checks for the installer and
16 of 16 for the cloud image. The network-dependent checks that failed in the
previous night session passed.

## Regenerating the summary and plots

Run from the repository root with Matplotlib 3.11.2 in the plotting environment.

```bash
python -m scripts.bench.bench plot \
  --session docs/benchmarks/qemu-linux-build/results/20261207T121248Z-cp3-arm64-tcg \
  --waterfall-order baseline,a2-d1,c1-a2-d1,c1-a2-batch-apt
```
