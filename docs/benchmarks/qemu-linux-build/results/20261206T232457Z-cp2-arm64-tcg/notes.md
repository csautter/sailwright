# Checkpoint 2 arm64/TCG night session

**n = 1 per variant.** Single measurements give no run-to-run spread, so
differences of a few percent are too small to interpret.

Ubuntu Server 24.04 ran as an arm64 guest under TCG on an amd64 Linux
container host, with 4 vCPUs and 4096 MiB of RAM. The session used a fixed
priority order of C1, C1+A2+D1, A2+D1, then baseline, so the highest-priority
runs had the best chance to finish within the overnight window. Seed 1215
was chosen to produce that order. Before each build, the host passed the
KVM preflight, free-disk, no-other-VM and free-port checks. The deadline
gate skipped any run estimated to finish after 07:00 UTC.

The baseline uses the installer with default switches. C1 uses the pinned
Ubuntu cloud image with the apt proxy off. A2 sets `perf_disk_cache=unsafe`
and D1 enables guest `fstrim` with `perf_fstrim=true`. A2+D1 uses the
installer. The live QEMU command lines showed the arm64 drive defaults
`discard=unmap` and `detect-zeroes=unmap` in all three builds. A2 added
`cache=unsafe`. [Variant matrix](../../matrix-cp2-arm64.json)

## Run outcomes

| Run | Outcome | Reason |
|-----|---------|--------|
| `0001-c1-cloudimg-r1` | Valid | All 16 guest checks passed, and the verifier passed. |
| `0002-c1-a2-d1-r1` | Invalid | `guest.systemd` failed because `fwupd-refresh.service`, a network-dependent firmware metadata refresh, failed. |
| `0003-a2-d1-r1` | Invalid | `guest.dns` failed because one apt mirror lookup failed at validation time. |
| `0004-baseline-r1` | Skipped (invalid row) | The deadline gate skipped the run before the build because the estimated duration exceeded the time left. |

Both invalid builds otherwise completed and ran `fstrim`. The failures
came from network-dependent guest checks unrelated to the switches. The
validity gate excluded both builds from the results, and the overnight
window left no time for a retry.

No QEMU command ran for the skipped baseline row, so its accelerator is
`unknown`. The generated summary therefore lists it in its own
`arm64-unknown` group, with the checks that a build which never started
fails. That group's waterfall plot is empty.

## Build time

C1 took 9889 s versus 7797 s for the checkpoint 1 arm64/TCG baseline, an
increase of 2092 s (26.8%). The deadline skip makes checkpoint 1 the
reference for both time and allocated artifact size.
[Checkpoint 1 baseline](../20261205T195533Z-baseline/summary.md)

| Phase | Checkpoint 1 baseline (s) | C1 (s) |
|-------|--------------------------:|-------:|
| `boot` | 12 | – |
| `install` (image staging for C1) | 7185 | 156 |
| `cloud_boot` (boot to SSH) | – | 163 |
| `cloudinit` | 32 | 49 |
| `apt_base` | 491 | 9542 |
| `finalize` | 0 | 33 |
| `shutdown` | 29 | 37 |
| **Total** | **7797** | **9889** |

C1 bypassed roughly 7200 s in the emulated installer and shifted work
into `apt_base`, which also ran under TCG. The security-update step,
`unattended-upgrade`, took about 8300 s of the 9542 s in `apt_base`. It
upgraded about 100 packages in small steps and triggered roughly 40
restarts of the unattended-upgrades service.

C1 was about 5% faster in the amd64/KVM re-measurement. In this
arm64/TCG configuration, C1 increased build time by about 27%. This is a
single run compared with a run from an earlier session. Most of the added
time is in the security-update step; a newer cloud image serial or a
different update strategy are possible levers to examine.
[amd64/KVM re-measurement](../20261206T204407Z-cp2-amd64-kvm-rerun/notes.md)

## Disk usage

C1's allocated artifact was 2.790 GiB versus 4.889 GiB for the checkpoint 1
baseline, a reduction of 2.099 GiB (42.9%). C1's apparent artifact size
was 3.220 GiB, and its sampled run directory peak was 3.217 GiB. The
checkpoint 1 baseline recorded only allocated artifact size. The cached
C1 cloud image occupied 0.574 GiB, compared with 3.563 GiB for the
installer ISO used by the A2+D1 build.

## Open measurements

Valid A2+D1 and C1+A2+D1 runs and a baseline re-run with disk metrics
remain open.

## Regenerating the summary and plots

Run from the repository root with Matplotlib 3.11.2 in the plotting environment.

```bash
python -m scripts.bench.bench plot \
  --session docs/benchmarks/qemu-linux-build/results/20261206T232457Z-cp2-arm64-tcg
```
