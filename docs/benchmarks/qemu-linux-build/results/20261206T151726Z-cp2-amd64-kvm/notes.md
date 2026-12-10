# Checkpoint 2 amd64/KVM results

Ubuntu Server 24.04 ran as an amd64 guest with KVM on a Linux container
host. The session interleaved eight variants with three repetitions each
using seed 42. Before every build, the host passed the KVM preflight,
free-disk and no-other-VM checks, plus a free-port check for apt-proxy
builds. An unmeasured functional run confirmed that Subiquity fetched
packages through the benchmark apt proxy during installation and that the
resulting image had no proxy setting.

## Total build times

Spread is max minus min. Deltas use the checkpoint 2 baseline median of
633 s. See the [matrix](../../matrix-cp2.json) for the switch values and the
[generated summary](summary.md) for phase medians and speedups.

| Variant | Setting | Median (s) | Min (s) | Max (s) | Spread (s) | Delta (s) | Delta (%) |
|---------|---------|-----------:|--------:|--------:|-----------:|----------:|----------:|
| `baseline` | Installer defaults | 633 | 571 | 852 | 281 | 0 | 0.0 |
| `a1-virtio-scsi` | A1, virtio-scsi disk in place of IDE | 594 | 582 | 620 | 38 | -39 | -6.2 |
| `a2-cache-unsafe-unmap` | A2, unsafe disk cache with discard and detect-zeroes set to unmap | 535 | 532 | 547 | 15 | -98 | -15.5 |
| `a3-virtio-net-pci` | A3, virtio-net-pci NIC in place of e1000 | 589 | 581 | 595 | 14 | -44 | -7.0 |
| `a1-a2-a3` | A1, A2 and A3 together | 512 | 507 | 550 | 43 | -121 | -19.1 |
| `b9-cold` | B9, benchmark apt proxy with an empty cache | 591 | 589 | 652 | 63 | -42 | -6.6 |
| `b9-warm` | B9, benchmark apt proxy with a prefilled cache | 552 | 531 | 553 | 22 | -81 | -12.8 |
| `c1-cloudimg` | C1, pinned Ubuntu cloud image with the apt proxy off | 543 | 513 | 575 | 62 | -90 | -14.2 |

## Caveat about the baseline median

Runs 6–8 (B9 cold r1, baseline r1 and A1 r1) fell into a slow `install`
window. Baseline r1 was the 633 s median run. Baseline r3 also had an
`apt_base` outlier.

Deltas against the 633 s median overstate gains by up to about 60 s.
Against the undisturbed 571 s baseline run, A1+A2+A3 saves 59 s, A2 saves
36 s, C1 saves 28 s and B9 warm saves 19 s. A1, A3 and B9 cold are slower
than that run. The re-measurement's baseline median is 587 s.
[Re-measurement results](../20261206T204407Z-cp2-amd64-kvm-rerun/notes.md)

## Baseline noise

The baseline totals were 571, 633 and 852 s. The third baseline run took
405 s in `apt_base` versus 122 s in the other two. It installed the same
72 packages and downloaded the same 14.1 MB at normal speed. The extra time
went into unpacking and configuring packages in the guest during a transient
host slowdown. The run passed all validity checks. The session retains it
without a rerun because outliers alone do not justify exclusion.

The other two baseline runs still span 62 s. Deltas of roughly ±60 s,
including A1, A3 and B9 cold, are within that noise. Only A2, A1+A2+A3,
C1 and B9 warm have median totals below the observed baseline range. C1's
slowest run was 575 s, within that range. With n = 3 and this degree of
run-to-run noise, the session supports only coarse conclusions.

## Build phases

Most phase differences among installer variants are in `install`, which
includes Subiquity's package and update downloads. Across those variants,
the `apt_base` medians span 110–126 s and the `export` median is 2 s.

B9 warm's median `install` time was 379 s versus 395 s for baseline (−16 s).
The difference is smaller than the spread of baseline `install` times
(389–455 s). B9 cold's median `install` time was 412 s. With n = 3, the
data do not isolate where B9 warm's lower median total (552 s versus 633 s
for baseline) comes from, so the contribution from `install` is unclear.
The warm-up builds were unmeasured.

C1 replaces about 400 s of baseline boot and installation with 14 s of
`cloud_boot`. Its median `apt_base` takes 497 s because it includes the
package installation and security updates that Subiquity otherwise handles.
The cloud image mainly shifts that work into provisioning. The 7 s
`install` value on C1 runs covers the boot-command step to SSH and is
already part of `cloud_boot`. The phase chart shows both spans and
subtracts both when it calculates `other`. C1 has no separate `export`
phase. The pinned cloud image was downloaded and checksum-verified in
the build cache before the session, so timing excludes that download,
as it does the installer ISO download.

## Regenerating the summary and plots

Run from the repository root with Matplotlib 3.11.2 in the plotting environment.

```bash
python -m scripts.bench.bench plot \
  --session docs/benchmarks/qemu-linux-build/results/20261206T151726Z-cp2-amd64-kvm \
  --waterfall-order baseline,a1-virtio-scsi,a2-cache-unsafe-unmap,a3-virtio-net-pci,a1-a2-a3,b9-cold,b9-warm,c1-cloudimg
```
