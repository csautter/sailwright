# Checkpoint 4 amd64/KVM apt proxy

Ubuntu Server 24.04 ran as an amd64 guest with KVM on a Linux amd64
container host. The session interleaved four variants with three repetitions
each using seed 1426. It is the first session after the QEMU builds stopped
installing the Hyper-V guest tools. It repeats the installer baseline and
`c1-a-batch-apt` as new references and adds the benchmark apt proxy to
`c1-a-batch-apt`.

The baseline uses the installer defaults. `c1-a-batch-apt` uses the pinned
Ubuntu cloud image (C1) with A2, A3, upgrade mode `batch` and the apt
accelerators `perf_unsafe_dpkg_io` and `perf_batch_apt`, with the apt proxy
off. The two proxy variants are the same build through the benchmark-owned
apt-cacher-ng, which the guest reaches at 10.0.2.2:3142. Every cloud variant
pins `perf_cloudimg_upgrade=batch`.
[Variant matrix](../../matrix-cp4-amd64.json) ·
[Measuring apt caching](../../README.md#measuring-apt-caching) ·
[Summary](summary.md)

- **Cold:** the proxy cache was empty at the start of the measured build.
- **Warm:** one unmeasured build of the same variant filled the cache right
  before the measured build.

Before every build, including the warm-up builds, the host passed the KVM
preflight, free-disk and no-other-VM checks. Port 3142 had to be free before
the benchmark started its own proxy. During each proxy build, including the
warm-up builds, the only listener on that port had to be the benchmark-owned
proxy. The cloud image and
the ISO were cached and checksum-verified before the session, so no timed run
downloaded them. The new guest check confirmed in every run that the Hyper-V
guest tools were absent.

## Build time

Spread is max minus min. Deltas use this session's baseline median (500 s)
and the checkpoint 3 median of the same variant (baseline 585 s,
`c1-a-batch-apt` 238 s). The proxy variants have no checkpoint 3
counterpart.
[Checkpoint 3 amd64/KVM session](../20261207T093349Z-cp3-amd64-kvm-cloudimg/notes.md)

| Variant | Median (s) | Min (s) | Max (s) | Spread (s) | `apt_base` median (s) | Delta vs. baseline (s) | Delta vs. baseline (%) | Delta vs. checkpoint 3 (s) | Delta vs. checkpoint 3 (%) |
|---------|-----------:|--------:|--------:|-----------:|----------------------:|-----------------------:|-----------------------:|---------------------------:|---------------------------:|
| `baseline` | 500 | 486 | 507 | 21 | 31 | 0 | 0.0 | -85 | -14.5 |
| `c1-a-batch-apt` | 146 | 145 | 151 | 6 | 99 | -354 | -70.8 | -92 | -38.7 |
| `c1-a-batch-apt-proxy-cold` | 157 | 150 | 169 | 19 | 112 | -343 | -68.6 | – | – |
| `c1-a-batch-apt-proxy-warm` | 124 | 124 | 127 | 3 | 79 | -376 | -75.2 | – | – |

## Disk usage

Allocated and apparent artifact sizes and the run directory peak are
medians. Deltas use the checkpoint 3 `c1-a-batch-apt` allocated median
(2579 MiB, or 2.518 GiB). With the proxy, the run directory peak includes the
proxy cache (about 216 MiB), which lives in the run directory.

| Variant | Artifact allocated (GiB) | Artifact allocated (MiB) | Artifact apparent (GiB) | Run directory peak (GiB) | Allocated delta vs. checkpoint 3 `c1-a-batch-apt` (MiB) | Allocated delta vs. checkpoint 3 `c1-a-batch-apt` (%) |
|---------|-------------------------:|-------------------------:|------------------------:|-------------------------:|--------------------------------------------------------:|------------------------------------------------------:|
| `baseline` | 4.551 | 4660 | 4.551 | 8.834 | – | – |
| `c1-a-batch-apt` | 2.516 | 2576 | 2.751 | 2.578 | -3 | -0.1 |
| `c1-a-batch-apt-proxy-cold` | 2.503 | 2563 | 2.728 | 2.784 | -16 | -0.6 |
| `c1-a-batch-apt-proxy-warm` | 2.511 | 2571 | 2.732 | 2.759 | -8 | -0.3 |

## Findings

**Hyper-V guest tools removed.** The installer baseline dropped from 585 s to
500 s (-85 s, -14.5%) and `c1-a-batch-apt` from 238 s to 146 s (-92 s,
-38.7%). Most of the reduction is in `apt_base`, the largest phase change:
its median fell by 92 s (123 to 31 s) for the baseline and by 95 s (194 to
99 s) for `c1-a-batch-apt`, while the total medians fell by 85 s and 92 s.
This matches the roughly 90 s that the hv-* daemons of the Hyper-V guest
tools used to wait before failing under KVM in every earlier build. The artifact size did not change: `c1-a-batch-apt`
allocated 2576 MiB, against 2579 MiB at checkpoint 3 (-0.1%). The baseline
allocated 4660 MiB, against 4578 MiB at checkpoint 3 (+1.8%), within the
spread of its three runs.

**Cold proxy.** With an empty cache, the median build took 157 s, 11 s
(7.5%) longer than without the proxy (146 s); `apt_base` took 13 s longer.
The proxy fetched about 224 MB from upstream and served the same amount to
the guest. A likely explanation is the extra proxy hop, since downloads from
the mirror were fast on this host, but these runs do not isolate it as the
cause.

**Warm proxy.** With a filled cache, the median build took 124 s. Measured
build time was 22 s (15.1%) lower than without the proxy (146 s → 124 s) and
33 s (21.0%) lower than cold (157 s → 124 s); `apt_base` took 20 s less than
without the proxy. The measured build pulled only 6–16 KB
from upstream, for index revalidation.

**Artifact size.** Against `c1-a-batch-apt` without the proxy (allocated
median 2701647872 B), the cold proxy median was 2687475712 B (-13.5 MiB,
-0.52%) and the warm proxy median 2695938048 B (-5.4 MiB, -0.21%). The warm
difference is smaller than the run-to-run spread of the variant without the
proxy (2692399104–2702307328 B, 9.4 MiB). The cold difference is slightly
larger than that spread, but the cold runs overlap its range. With three
runs per variant, this does not show a size effect of the proxy.

**Recommendation.** The warm proxy variant was the fastest amd64 build at
124 s; its measured build time was 75.2% lower than the baseline
(500 s → 124 s). The gain needs a cache that is already
filled, so it pays off only for repeated builds. Without a warm cache,
`c1-a-batch-apt` at 146 s remains the default recommendation.

## Noise and limits

The spreads were 21 s for the baseline, 6 s for `c1-a-batch-apt`, 19 s for
the cold proxy and 3 s for the warm proxy. The baseline's allocated size
varied from 4140 to 4674 MiB across its three runs. The warm-up build that
fills the cache is not timed, so the warm result applies only when a filled
cache already exists. A slow base package install seen in an earlier
unmeasured check did not reproduce: `apt_base` of `c1-a-batch-apt` took
98–106 s in all three runs.

All 12 runs passed validation: 11 of 11 guest checks for the installer and
17 of 17 for the cloud image. No run was repeated.

## Regenerating the summary and plots

Run from the repository root with Matplotlib 3.11.2 in the plotting environment.

```bash
python -m scripts.bench.bench plot \
  --session docs/benchmarks/qemu-linux-build/results/20261208T062909Z-cp4-amd64-kvm-proxy \
  --waterfall-order baseline,c1-a-batch-apt,c1-a-batch-apt-proxy-cold,c1-a-batch-apt-proxy-warm
```
