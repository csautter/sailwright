# Checkpoint 4 arm64/TCG apt proxy

**n = 1 per variant.** Single measurements give no run-to-run spread, so
differences of a few percent are too small to interpret.

Ubuntu Server 24.04 ran as an arm64 guest under TCG on the same amd64 Linux
container host as the amd64/KVM session. It is the first arm64 session after
the QEMU builds stopped installing the Hyper-V guest tools. The session ran
two variants once each in a fixed order: without the apt proxy first, then
with the warm proxy. Seed 5 was chosen to produce that order.

`c1-a2-batch-apt` is the amd64 `c1-a-batch-apt` without A3
(`perf_amd64_net_device`), which is amd64-only: the pinned Ubuntu cloud image
(C1) with A2, upgrade mode `batch` and the apt accelerators
`perf_unsafe_dpkg_io` and `perf_batch_apt`, with the apt proxy off.
`c1-a2-batch-apt-proxy-warm` is the same build through the benchmark-owned
apt-cacher-ng at 10.0.2.2:3142, with the cache filled by one unmeasured build
of the same variant right before.
[Variant matrix](../../matrix-cp4-arm64.json) ·
[amd64/KVM session](../20261208T062909Z-cp4-amd64-kvm-proxy/notes.md) ·
[Summary](summary.md)

Before every build, including the warm-up build, the host passed the same
preflight, free-disk and no-other-VM checks as on amd64. Port 3142 had to be
free before the benchmark started its own proxy. During the proxy builds,
including the warm-up build, the only listener on that port had to be the
benchmark-owned proxy. The cloud
image was cached and checksum-verified before the session, so no timed run
downloaded it.

## Build time and disk usage

Deltas use the checkpoint 3 `c1-a2-batch-apt` run (2709 s, 2.743 GiB
allocated). Main phases in seconds; image staging (`install`) is in the
[summary](summary.md). Sizes in GiB.
[Checkpoint 3 arm64/TCG session](../20261207T121248Z-cp3-arm64-tcg/notes.md)

| Variant | `cloud_boot` | `cloudinit` | `apt_base` | `finalize` | `shutdown` | Total (s) | Delta vs. checkpoint 3 (s) | Delta vs. checkpoint 3 (%) |
|---------|-------------:|------------:|-----------:|-----------:|-----------:|----------:|---------------------------:|---------------------------:|
| `c1-a2-batch-apt` | 136 | 47 | 2292 | 41 | 36 | 2596 | -113 | -4.2 |
| `c1-a2-batch-apt-proxy-warm` | 141 | 48 | 2271 | 45 | 37 | 2583 | -126 | -4.7 |

| Variant | Artifact allocated | Artifact apparent | Run directory peak | Allocated delta vs. checkpoint 3 (%) |
|---------|-------------------:|------------------:|-------------------:|-------------------------------------:|
| `c1-a2-batch-apt` | 2.743 | 2.956 | 2.979 | 0.0 |
| `c1-a2-batch-apt-proxy-warm` | 2.747 | 2.996 | 3.220 | +0.1 |

With the proxy, the run directory peak includes the proxy cache, which lives
in the run directory.

## Findings

`c1-a2-batch-apt` took 2596 s, 113 s (4.2%) less than at checkpoint 3. All of
the difference is in `apt_base` (2292 vs. 2405 s). This is consistent with
the removed Hyper-V wait, but it is a single TCG run and not significant on
its own: single runs have differed by a few hundred seconds before.

With the warm proxy, the build took 13 s (0.5%) less (2596 s → 2583 s).
This comes from one run per variant and is too small to separate from
single-run noise, which was several hundred seconds between earlier TCG
runs. One hypothesis is that the build is CPU-bound in unpacking and
configuring packages under TCG: `apt_base` dominates the total and the
measured build pulled only 4.5 KB from upstream, but CPU use was not
measured.

`c1-a2-batch-apt` allocated 2.743 GiB, the same as at checkpoint 3. The
proxy variant allocated 4263936 B (4.1 MiB, +0.14%) more and its apparent
size was 40.5 MiB (+1.34%) larger. These are observations from one build per
variant and do not establish a size effect of the proxy.

## Noise and limits

Both runs are single measurements under TCG, so neither difference is
significant on its own. Both runs passed validation with 17 of 17 guest
checks.

## Regenerating the summary and plots

Run from the repository root with Matplotlib 3.11.2 in the plotting environment.

```bash
python -m scripts.bench.bench plot \
  --session docs/benchmarks/qemu-linux-build/results/20261208T072548Z-cp4-arm64-tcg-proxy \
  --waterfall-order c1-a2-batch-apt,c1-a2-batch-apt-proxy-warm
```
