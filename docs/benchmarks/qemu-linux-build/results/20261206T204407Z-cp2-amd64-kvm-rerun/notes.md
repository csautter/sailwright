# Checkpoint 2 amd64/KVM re-measurement

Ubuntu Server 24.04 ran as an amd64 guest with KVM on a Linux container
host. The session interleaved five variants with three repetitions each
using seed 1216. The earlier baseline's median run fell into a slow
installation window. This session re-measures the baseline, re-checks
A1+A2+A3 and C1, and measures D1.

Before every build, the host passed the KVM preflight, free-disk,
no-other-VM and free-port checks. An unmeasured D1 smoke build confirmed
that the guest ran `fstrim` and passed the guest checks. All 15 measured
runs passed validation on their first attempt.

## Total build times

Spread is max minus min. Deltas use the new baseline median of 587 s.
A1 switches IDE to virtio-scsi. A2 uses unsafe disk caching with discard and
detect-zeroes set to unmap. A3 switches e1000 to virtio-net-pci. D1 runs
guest `fstrim` before shutdown and sets discard and detect-zeroes to unmap.
C1 uses the pinned Ubuntu cloud image with the apt proxy off.
[Variant matrix](../../matrix-cp2-rerun.json) · [Phase medians and speedups](summary.md)

| Variant | Setting | Median (s) | Min (s) | Max (s) | Spread (s) | Delta (s) | Delta (%) |
|---------|---------|-----------:|--------:|--------:|-----------:|----------:|----------:|
| `baseline` | Installer defaults | 587 | 583 | 589 | 6 | 0 | 0.0 |
| `a1-a2-a3` | A1, A2 and A3 together | 519 | 514 | 540 | 26 | -68 | -11.6 |
| `c1-cloudimg` | C1 | 554 | 543 | 859 | 316 | -33 | -5.6 |
| `d1-fstrim` | D1 with the installer | 577 | 573 | 606 | 33 | -10 | -1.7 |
| `a1-a2-a3-d1` | A1, A2, A3 and D1 together | 512 | 505 | 534 | 29 | -75 | -12.8 |

## Disk usage

Sizes are medians in GiB. Percentage deltas compare each metric with
its baseline median. The installer variants used a 3.80 GiB cached ISO
and C1 used a 0.58 GiB cached cloud image. The apt proxy was off for all
runs, so there was no apt cache.

| Variant | Artifact allocated (GiB) | Artifact apparent (GiB) | Run directory peak (GiB) | Allocated delta (%) | Peak delta (%) |
|---------|-------------------------:|------------------------:|-------------------------:|--------------------:|---------------:|
| `baseline` | 4.639 | 4.639 | 6.329 | 0.0 | 0.0 |
| `a1-a2-a3` | 4.229 | 4.229 | 4.370 | -8.8 | -30.9 |
| `c1-cloudimg` | 2.536 | 3.192 | 2.949 | -45.3 | -53.4 |
| `d1-fstrim` | 3.254 | 3.254 | 4.604 | -29.9 | -27.2 |
| `a1-a2-a3-d1` | 3.436 | 3.436 | 4.365 | -25.9 | -31.0 |

D1 saves 1.39 GiB of allocated artifact space (about 30%) versus baseline.
The combination with A1+A2+A3 saves about 26%, and A1+A2+A3 alone saves
about 9%. D1's 10 s lower median is within run-to-run noise.
In each D1 run, `fstrim` discarded about 56 GiB of free space in the guest.
Installer artifacts are fully allocated to within 4 KiB, so the savings
reflect less file content. C1 has the smallest artifact (2.54 GiB
allocated, 3.19 GiB apparent) and the lowest run directory peak (2.95 GiB).

## Run-to-run noise

Baseline totals clustered at 583–589 s. C1 r1 took 859 s, with 814 s in
`apt_base` versus about 490 s in the other two C1 runs. All three
downloaded the same data at normal speeds. The extra time went into
unpacking and configuring packages in the guest, as in the earlier
baseline's third run. C1 r1 passed validation and remains in the results
as measured. The installer runs showed no time-correlated slow window.

Run directory usage was sampled every 10 s. Sampled peaks varied across
installer runs. The ranges were 5.614–7.166 GiB for baseline,
4.222–7.994 GiB for A1+A2+A3, 4.162–6.495 GiB for D1, and
4.285–4.518 GiB for A1+A2+A3+D1. C1 ranged from 2.926 to 2.953 GiB.
Artifact sizes were more stable. For D1 alone, the allocated size varied
by 0.008 GiB.

## Comparison with the earlier checkpoint 2 session

The earlier 633 s baseline median overstated the gains. The earlier
undisturbed baseline run took 571 s, within 16 s of the new median.
[Earlier checkpoint 2 results](../20261206T151726Z-cp2-amd64-kvm/notes.md)

| Variant | Earlier median (s) | New median (s) | Earlier delta vs. 633 s | Earlier delta vs. 571 s | New delta vs. 587 s |
|---------|-------------------:|---------------:|------------------------:|------------------------:|--------------------:|
| `baseline` | 633 (571, 633, 852) | 587 (583, 587, 589) | – | – | – |
| `a1-a2-a3` | 512 | 519 | -121 s (-19.1%) | -59 s (-10.3%) | -68 s (-11.6%) |
| `c1-cloudimg` | 543 | 554 | -90 s (-14.2%) | -28 s (-4.9%) | -33 s (-5.6%) |

Relative to the undisturbed run and the new median, the two sessions
put the A1+A2+A3 gain at about 10–12%. C1 saves about 30 s (5%) and has
the widest time spread in the new session. Its main benefit is disk
usage. The standalone A1, A2 and A3 variants and both B9 variants were
measured only in the earlier session. With n = 3, the data support only
coarse conclusions.

## Regenerating the summary and plots

Run from the repository root with Matplotlib 3.11.2 in the plotting environment.

```bash
python -m scripts.bench.bench plot \
  --session docs/benchmarks/qemu-linux-build/results/20261206T204407Z-cp2-amd64-kvm-rerun \
  --waterfall-order baseline,a1-a2-a3,d1-fstrim,a1-a2-a3-d1,c1-cloudimg
```
