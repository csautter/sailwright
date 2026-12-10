# Checkpoint 4 amd64/KVM build defaults

Ubuntu 24.04 ran as an amd64 guest with KVM on a Linux amd64 container host.
The session interleaved three variants with three repetitions each using seed
3030. It measures the build defaults that `sailwright build ubuntu` now uses
on Linux hosts against the historical defaults that `--legacy-defaults`
restores. All variants ran at the harness size of 4 CPUs and 4096 MiB.

- `defaults-server`: the new Ubuntu Server default. The pinned Ubuntu cloud
  image (C1) with A2, A3, upgrade mode `batch` and the apt accelerators
  `perf_unsafe_dpkg_io`, `perf_batch_apt` and `perf_mask_apt_timers`.
- `legacy-server`: the historical Ubuntu Server default. The installer with
  every applicable switch pinned to its historical template default.
- `defaults-desktop`: the new Ubuntu Desktop default on amd64. The installer
  with A1, A2, A3 and D1 and no apt accelerators.

The apt proxy was off in every run. The benchmark adapter pins every
applicable switch that a variant leaves unset to its template default, so no
row depends on the build defaults resolved in Go.
[Variant matrix](../../matrix-cp4-defaults.json) ·
[Build defaults decision](../../../../adr/0011-linux-qemu-ubuntu-build-defaults.md) ·
[Summary](summary.md)

Before every build the host passed the KVM preflight, free-disk, free-port
3142 and no-other-VM checks. The cloud image and the ISO were cached and
checksum-verified before the session, so no timed run downloaded them.

## Build time

Spread is max minus min. Server deltas use this session's `legacy-server`
median (582 s). For context, the last column compares with the checkpoint 4
apt proxy session: its installer `baseline` (500 s) for `legacy-server` and
its `c1-a-batch-apt` (146 s) for `defaults-server`. The desktop variant has
no baseline in this session.
[Checkpoint 4 amd64/KVM apt proxy session](../20261208T062909Z-cp4-amd64-kvm-proxy/notes.md)

| Variant | Median (s) | Min (s) | Max (s) | Spread (s) | `install` median (s) | `apt_base` median (s) | Delta vs. `legacy-server` (s) | Delta vs. `legacy-server` (%) | Delta vs. apt proxy session (s) |
|---------|-----------:|--------:|--------:|-----------:|---------------------:|----------------------:|------------------------------:|------------------------------:|--------------------------------:|
| `legacy-server` | 582 | 486 | 704 | 218 | 499 | 28 | 0 | 0.0 | +82 |
| `defaults-server` | 153 | 153 | 157 | 4 | 7 | 107 | -429 | -73.7 | +7 |
| `defaults-desktop` | 543 | 515 | 565 | 50 | 361 | 42 | – | – | – |

The `defaults-desktop` median of `apt_desktop` was 81 s.

## Disk usage

Allocated and apparent artifact sizes and the run directory peak are
medians.

| Variant | Artifact allocated (GiB) | Artifact allocated (MiB) | Artifact apparent (GiB) | Run directory peak (GiB) | Allocated range (MiB) |
|---------|-------------------------:|-------------------------:|------------------------:|-------------------------:|----------------------:|
| `legacy-server` | 4.404 | 4509 | 4.404 | 7.305 | 4445–4693 |
| `defaults-server` | 2.508 | 2568 | 2.736 | 2.570 | 2568–2568 |
| `defaults-desktop` | 4.415 | 4521 | 4.415 | 5.455 | 4516–4734 |

## Findings

**Server default.** The new default built Ubuntu Server in a median of 153 s,
against 582 s with the historical defaults: 429 s (73.7%) less, a speedup of
3.80. The three `defaults-server` runs took 153–157 s, all below the fastest
`legacy-server` run (486 s). The allocated artifact was 2568 MiB, against
4509 MiB.

**Against the apt proxy session.** `defaults-server` is `c1-a-batch-apt` of
the checkpoint 4 apt proxy session plus `perf_mask_apt_timers`. It took 7 s
(4.8%) longer than that session's 146 s; its `apt_base` median was 107 s
against 99 s. The two sessions ran at different times, so this difference
is not attributed to the extra switch.

**Desktop default.** The new desktop default took a median of 543 s
(515–565 s) and allocated 4521 MiB. The only earlier amd64 desktop
measurement is the checkpoint 1 baseline (686 s, n = 1). That run still had
the Hyper-V guest tools and the earlier build steps, so the 143 s difference
is context, not an effect of the new switches.

## Noise and limits

`legacy-server` varied the most: 486, 582 and 704 s, a spread of 218 s,
almost all in `install` (405–621 s). Its fastest run is close to the 500 s
installer baseline of the apt proxy session, its median 82 s (16.4%) above
it. With three runs this session cannot say whether the slower runs came
from the host or from the interleaving with the desktop builds, which also
use the installer. The `defaults-server` spread was 4 s and the
`defaults-desktop` spread 50 s, mostly in `apt_base` (18–44 s) and
`apt_desktop` (78–105 s).

These are amd64/KVM results at the harness size; arm64 and other host
types were not measured in this session.

All 9 runs passed validation: 11 of 11 guest checks for the installer
server, 13 of 13 for the desktop and 17 of 17 for the cloud image. No run
was repeated.

## Regenerating the summary and plots

Run from the repository root with Matplotlib 3.11.2 in the plotting environment.

```bash
python -m scripts.bench.bench plot \
  --session docs/benchmarks/qemu-linux-build/results/20261208T122522Z-cp4-amd64-kvm-defaults \
  --baseline legacy-server \
  --waterfall-order legacy-server,defaults-server,defaults-desktop
```
