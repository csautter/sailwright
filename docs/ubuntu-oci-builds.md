# Ubuntu OCI publication and retention

`ghcr.io/csautter/ubuntu-24` contains Sailwright QCOW2 build artifacts for
Ubuntu Server and Desktop on amd64 and arm64. The four movable tags use
`<type>-<arch>-linux-build`. Existing Sailwright clients and test workflows
continue using those tags.

## Workflows and consumers

| Workflow or consumer | Events and refs | Inputs, checks and access |
| --- | --- | --- |
| [Linux QEMU build and publish](../.github/workflows/test-build-linux.yml) | Pushes matching the workflow path filters on `main`, pull requests matching the filters, and manual dispatch with `enable_linux_qemu` | Installs and reconciles dependencies, builds the full Ubuntu matrix from pinned cloud images and runs the existing Windows startup probes. Build jobs use repository read and their existing cache access. Upload and publication require an original-repository push or an enabled manual QEMU run on `refs/heads/main`, successful qualification, and artifacts from that workflow attempt. Publication also requires every selected build test job to succeed. The publisher alone has package write access. |
| [Scheduled and installer paths](../.github/workflows/test-build-linux.yml) | Nightly `30 3 * * *`, Sunday `15 4 * * 0`, and opt-in manual installer runs | The nightly cron exercises cold-cache bootstrap. The Sunday cron and `enable_installer_builds` exercise the live-server ISO matrix with dependency checks. Both schedules skip the publishable Linux matrix. Installer jobs have repository read access and no OCI path, including when started alongside the ordinary matrix. |
| [Published image checks](../.github/workflows/test-pull-published-images.yml) | Weekly, manual, and path-filtered PR and `main` push | Checks all four movable manifests anonymously, then downloads and checks the amd64 and arm64 Server disks through Sailwright. The arm64 pull uses the job's package-read token. A rerun pulls the tags as they resolve at rerun time. |
| [Linux quickstart](../.github/workflows/test-quickstart-linux.yml) | Manual for the VM run. Path-filtered PRs and `main` pushes run lint. | With the default `skip_build`, the VM run pulls the selected type and arch from the movable tag with package read access. Disabling `skip_build` builds locally. A rerun with `skip_build` resolves the current tag. |
| [Gateway guest access](../.github/workflows/test-gateway-guest-access.yml) | Weekly, manual, and path-filtered PRs and `main` pushes | The disposable Linux job runs `scripts/ci/gateway-guest-access-linux.sh`, which pulls the movable Server amd64 tag with `--no-docker-credentials` and exercises gateway SSH/SCP. A rerun pulls the tag as it resolves at rerun time. |
| Sailwright CLI and [release kit](release-testing.md) | Interactive local builds and operator-approved release testing | Eligible Linux and macOS builds offer an anonymous pull from the movable tag. The release kit accepts an explicit `RT_PULL_REF`. Use a permanent tag or manifest digest when a rerun must use the same build. |
| [Retention preview](../.github/workflows/ubuntu-oci-retention.yml) | Mondays at 05:30 UTC and manual dispatch from the original repository's `main` | Uses read-only access to the package, registry and prior Actions inventories. Every run inventories current tag and reference information. |

The generic `sailwright push` command still supports operator-selected
registries. Treat any direct push or tag change to this package as an external
writer. The Ansible image workflows publish separate packages.

## Qualification and publication

For each cloud-image variant, Packer boots the staged QCOW2, provisions it and
runs strict guest validation. The validation checks guest health and the
desktop network handoff where applicable. Packer then downloads a fresh
identity report from the same guest. The report checks Ubuntu Noble and reads
the complete point release from the installed `/etc/os-release` `VERSION`
field. It derives architecture from dpkg and the running kernel and identifies
the desktop variant from installed packages. The Packer build only succeeds
after shutdown and completion of the disk build. Sailwright promotes that disk
to the final path and writes its completion marker.

The CI qualifier checks that final disk using `qemu-img info` and
`qemu-img check`, rejecting external data files, backing files, and corruption.
It hashes the QCOW2 and records the guest report, qualification time, source
SHA, workflow run ID, run number and attempt. The publisher requires all four
artifact IDs with attempt-scoped names before starting. It checks the Actions
archive digest, then matches the qualification identity against the job and
checks the actual OCI disk layer digest before uploading.

The publisher waits for the routine build matrix, cold-cache bootstrap, and
installer matrix to settle. The routine matrix must pass on every publishable
run. A push expects the two other jobs to skip. A Linux-enabled manual run
requires the cold-cache bootstrap to pass and, when `enable_installer_builds`
is set, the installer matrix to pass. With that input off, the installer job
must skip. A failure, cancellation, or skip in a selected job prevents
publication.

One job holds the repository-wide `ubuntu-24-oci-mutation` concurrency group
for all four variants. It checks GitHub's live `main` ref before staging and
again before moving tags. A run for an earlier commit can finish its tests
without publishing. For the same commit, the current manifest's workflow run
number and attempt govern ordering, independent of how Actions schedules
waiting jobs. A newer queued publisher or preview can replace a pending job
under GitHub's default concurrency policy. Publication requires valid ordering metadata or a compatible
legacy manifest with no qualification metadata. The qualifiers and writer
use the same source revision as the workflow. [GitHub Actions concurrency](https://docs.github.com/en/actions/how-tos/write-workflows/choose-when-workflows-run/control-workflow-concurrency)

The publisher checks tag eligibility and any permanent tag collision, uploads
the image layers once, and stages the manifest by digest. It verifies the
registry manifest, expected provenance, and referenced blobs before promotion.
It applies and checks the permanent tag first if requested, then applies and
checks the movable tag. All tags from one build resolve to the same manifest.
A failed stage or preflight leaves the previous movable tag in place. OCI
updates tags individually. If a failure occurs during promotion, inspect the
reported digests and current resolutions before retrying. Other variants may
already have finished, and a successfully verified permanent tag can exist
even if its movable tag update fails.

## Permanent Ubuntu build tags

On the Linux workflow's **Run workflow** form, select `main`, enable Linux
QEMU, and check **Publish permanent Ubuntu OCI version tags**. The resulting
format is `<type>-<arch>-linux-build-ubuntu-24.04.<point>-r<run_id>`. The
publisher logs the actual reference and manifest digest. Substitute your
published run ID for the example below.

```bash
sailwright pull ghcr.io/csautter/ubuntu-24:server-amd64-linux-build-ubuntu-24.04.5-r123456789 --os ubuntu --type server --arch amd64 --host-os linux --engine qemu
```

Pushes and ordinary manual runs only update the movable tags. The `r` segment
uses the run ID allocated by GitHub once for the workflow run. A retry of the
same manifest can reuse a permanent tag. A rebuilt artifact with a different
manifest digest or point release collides with that run's reserved version.
The attempt is part of the OCI manifest, so start a fresh dispatch for a new
permanent build. To retry qualification after a workflow failure, rerun all
jobs so that every variant has a qualified artifact from the current attempt.
For a version that was partially promoted, inspect current tag resolutions
and request a new workflow run as needed. Sailwright CLI releases use their
own software version tags and release assets.

Inspect the manifest with ORAS. `org.opencontainers.image.revision` identifies
the source SHA. The `dev.alchemy.build.*` annotations record the publisher
workflow, run ID, run number, attempt, install source and QCOW2 digest.
`dev.alchemy.guest.release` records the point release.
[ORAS manifest fetch](https://oras.land/docs/commands/oras_manifest_fetch/)

```bash
oras manifest fetch ghcr.io/csautter/ubuntu-24:server-amd64-linux-build
oras manifest fetch --descriptor ghcr.io/csautter/ubuntu-24:server-amd64-linux-build
```

## Weekly retention preview

The preview operates only on `csautter/ubuntu-24`. It enumerates active
versions from every page of the GitHub Packages API and matches their tags
and digests with GHCR. It fetches the manifests by digest and follows index
children, subjects, and referrers, including the OCI tag-schema fallback when
the registry lacks the referrers endpoint. Each inventory page must come
directly from the requested URL; a redirected page, or an incomplete,
contradictory or unauthorized inventory, fails the run without saving a
report that a later run could use as its baseline. The report lists each package version
ID, digest, variant when known, and its keep or candidate reasons.

The preview keeps every tagged version, ambiguous builds, and the two
newest untagged builds of each variant, including ties at the cutoff. It also
keeps anything reachable from those or any other retained manifests. A
candidate needs both package timestamps to be at least 14 days old and a
matching untagged observation from a successful inventory artifact at least
14 days old. The GitHub timestamps describe the package version record.
A long-lived version can have an old creation timestamp when an alias moves
away from it. The prior snapshot and current inventory provide two
observations, and repository-wide writer exclusion is needed to rule out
intervening retags. Initial previews with no eligible snapshot keep all
versions. Snapshots are kept for 60 days.

The job tries its `GITHUB_TOKEN` for the
`GET /users/csautter/packages/container/ubuntu-24/versions?state=active`
endpoint. If that token receives 401, 403 or a permissions-related 404, check
the package's **Manage Actions access** for this repository. If the user
package REST endpoint requires a different credential, configure
`UBUNTU_OCI_PACKAGE_READ_TOKEN` with a classic PAT scoped to `read:packages`
from an account with package read access. Check that the job can list all
versions through REST, resolve the same tags and manifests through GHCR, and
inspect referrers or their tag-schema equivalent. Treat a disagreement as an
inventory blocker until explained. [GitHub package access settings](https://docs.github.com/en/packages/learn-github-packages/configuring-a-packages-access-control-and-visibility)

## Rollout

1. Drain running and queued pre-rollout publisher jobs and stop reruns of
   old workflow snapshots. Those snapshots use the original write path and
   the original concurrency settings. Restrict production tag changes to
   the shared publication group. Keep a record of the four legacy alias
   digests before the first publication.
2. Verify a fresh qualified build on `main`. Compare the four movable tags
   with the logged run, source SHA, point release, and disk and manifest
   digests. Check that a PR and a manual branch run perform no OCI upload or
   publication and that the scheduled jobs keep their existing behavior.
   Verify that publication waits for all selected jobs on a Linux-enabled
   manual run and stays skipped if bootstrap or an opted-in installer build
   fails, is cancelled, or skips.
3. In an approved opt-in run, verify the permanent and movable tag digests
   for each variant and pull a permanent tag with Sailwright. Verify the
   permanent tag still resolves to its original digest after a subsequent
   movable publication. The local fixture in `TestQualifiedUbuntuPublication`
   exercises these checks with both success and failure cases.
4. Run the read-only preview and compare totals, IDs and tags with the live
   package and OCI data. Repeat once an eligible baseline exists. Review the
   protected variants, references and reasons before adopting its candidates.
5. Any future delete rollout requires separate approval. Rebuild and compare
   the entire inventory, tags and reference graph under the shared lock
   immediately before any mutation. Exclude every other writer, including
   direct registry and package operations and pre-rollout workflows. Stop
   when inventory, authorization, age evidence or writer exclusion is
   uncertain. The preview has read permissions and no deletion command.
