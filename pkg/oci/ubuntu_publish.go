package oci

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2"
	"oras.land/oras-go/v2/content"
	"oras.land/oras-go/v2/content/file"
	"oras.land/oras-go/v2/errdef"
	"oras.land/oras-go/v2/registry/remote"
)

const (
	UbuntuPublicationRepository = "csautter/sailwright"
	UbuntuPublicationWorkflow   = ".github/workflows/test-build-linux.yml"
	ubuntuSource                = "https://github.com/" + UbuntuPublicationRepository
	annotBuildWorkflow          = "dev.alchemy.build.workflow"
	annotBuildRun               = "dev.alchemy.build.run_id"
	annotBuildNumber            = "dev.alchemy.build.run_number"
	annotBuildAttempt           = "dev.alchemy.build.run_attempt"
	annotBuildInput             = "dev.alchemy.build.install_source"
	annotUbuntuRelease          = "dev.alchemy.guest.release"
	annotDiskDigest             = "dev.alchemy.build.qcow2_digest"
)

// PublishQualifiedUbuntu publishes a checked artifact to the Ubuntu registry.
// The caller must hold the package's repository-wide publication lock and
// supply a fresh live-main check. Other workflows should use the normal Push.
func PublishQualifiedUbuntu(ctx context.Context, id UbuntuBuildIdentity, variant, arch string, versioned bool, registry RegistryOptions, checkMain func(context.Context) error) error {
	return publishQualifiedUbuntu(ctx, PublishedUbuntuRepository, id, variant, arch, versioned, registry, checkMain)
}

func publishQualifiedUbuntu(ctx context.Context, repository string, id UbuntuBuildIdentity, variant, arch string, versioned bool, registry RegistryOptions, checkMain func(context.Context) error) error {
	if checkMain == nil {
		return errors.New("publication requires a live main check")
	}
	vm, err := ubuntuVM(variant, arch)
	if err != nil {
		return err
	}
	layout, err := resolveArtifactLayout(vm)
	if err != nil {
		return err
	}
	if len(layout.files) != 1 || layout.files[0].MediaType != MediaTypeQCOW2 {
		return errors.New("expected exactly one Ubuntu QCOW2")
	}
	artifact := layout.files[0]
	var q ubuntuQualification
	if err := readOCIJSON(filepath.Join(filepath.Dir(artifact.Path), UbuntuQualificationFile), &q); err != nil {
		return fmt.Errorf("read qualification: %w", err)
	}
	if q.UbuntuBuildIdentity != id || !id.valid() || q.Type != variant || q.Arch != arch ||
		!ubuntuPointRelease.MatchString(q.Release) || q.QualifiedAt.IsZero() || !validUbuntuDigest(q.DiskDigest) {
		return errors.New("qualification does not match the requested source SHA, run, attempt and Ubuntu variant")
	}

	movable := ubuntuMovableTag(variant, arch)
	version := ""
	displayRef := repository + ":" + movable
	if versioned {
		version = fmt.Sprintf("%s-ubuntu-%s-r%d", movable, q.Release, q.RunID)
		displayRef = repository + ":" + version
	}
	annotations := manifestAnnotations(vm, displayRef)
	annotations[ocispec.AnnotationSource] = ubuntuSource
	annotations[ocispec.AnnotationRevision] = q.Revision
	annotations[ocispec.AnnotationCreated] = q.QualifiedAt.Format(time.RFC3339)
	annotations[annotUbuntuRelease] = q.Release
	annotations[annotBuildWorkflow] = UbuntuPublicationWorkflow
	annotations[annotBuildRun] = strconv.FormatUint(q.RunID, 10)
	annotations[annotBuildNumber] = strconv.FormatUint(q.RunNumber, 10)
	annotations[annotBuildAttempt] = strconv.FormatUint(q.Attempt, 10)
	annotations[annotBuildInput] = "cloudimg"
	annotations[annotDiskDigest] = q.DiskDigest.String()

	fs, err := file.New(layout.root)
	if err != nil {
		return err
	}
	defer fs.Close()
	desc, files, err := packArtifact(ctx, fs, layout.files, annotations, nil)
	if err != nil {
		return err
	}
	if files[0].Digest != q.DiskDigest.String() {
		return fmt.Errorf("QCOW2 digest %s differs from qualification %s", files[0].Digest, q.DiskDigest)
	}
	ref, err := parsePushReference(displayRef)
	if err != nil {
		return err
	}
	repo, err := newRepository(ref, registry)
	if err != nil {
		return err
	}
	repo.TagListMaxPages = 1000
	target := ubuntuPromotion{
		repo: repo, candidate: desc, q: q, artifact: artifact, movable: movable, version: version, checkMain: checkMain,
	}
	// Refuse collisions, stale runs and unauthorized reads before transferring a large disk.
	if _, _, err := target.preflight(ctx); err != nil {
		return err
	}
	fmt.Printf("Staging %s (%s, disk %s) by manifest digest\n", displayRef, desc.Digest, q.DiskDigest)
	if err := oras.CopyGraph(ctx, fs, repo, desc, oras.DefaultCopyGraphOptions); err != nil {
		return fmt.Errorf("stage Ubuntu OCI artifact: %w", err)
	}
	if err := target.verify(ctx, desc.Digest.String()); err != nil {
		return fmt.Errorf("verify staging: %w", err)
	}
	return target.promote(ctx)
}

type ubuntuPromotion struct {
	repo      *remote.Repository
	candidate ocispec.Descriptor
	q         ubuntuQualification
	artifact  ArtifactFile
	movable   string
	version   string
	checkMain func(context.Context) error
}

func (p ubuntuPromotion) preflight(ctx context.Context) (alias, permanent digest.Digest, err error) {
	if err := p.checkMain(ctx); err != nil {
		return "", "", err
	}
	// A version revision belongs to one run, even if a rerun measures a different point release.
	if p.version != "" {
		suffix := "-r" + strconv.FormatUint(p.q.RunID, 10)
		if err := p.repo.Tags(ctx, "", func(tags []string) error {
			for _, tag := range tags {
				if strings.HasPrefix(tag, p.movable+"-ubuntu-") && strings.HasSuffix(tag, suffix) && tag != p.version {
					return fmt.Errorf("Ubuntu version revision already reserved by %s", tag)
				}
			}
			return nil
		}); err != nil {
			return "", "", fmt.Errorf("check Ubuntu version revision: %w", err)
		}
		d, err := p.repo.Resolve(ctx, p.version)
		if err != nil && !errors.Is(err, errdef.ErrNotFound) {
			return "", "", err
		}
		if err == nil && d.Digest != p.candidate.Digest {
			return "", "", fmt.Errorf("immutable version collision at %s: %s vs %s", p.version, d.Digest, p.candidate.Digest)
		}
		permanent = d.Digest
	}
	d, err := p.repo.Resolve(ctx, p.movable)
	if errors.Is(err, errdef.ErrNotFound) {
		return "", permanent, nil
	}
	if err != nil {
		return "", "", err
	}
	manifest, err := fetchUbuntuManifest(ctx, p.repo, d)
	if err != nil {
		return "", "", err
	}
	if err := p.checkAlias(manifest, d.Digest); err != nil {
		return "", "", fmt.Errorf("cannot move %s: %w", p.movable, err)
	}
	return d.Digest, permanent, nil
}

func (p ubuntuPromotion) checkAlias(manifest ocispec.Manifest, d digest.Digest) error {
	if !matchesUbuntuVariant(manifest, p.q.Type, p.q.Arch, p.artifact) {
		return errors.New("current alias has incompatible OCI metadata")
	}
	id, legacy, err := ubuntuManifestIdentity(manifest)
	if err != nil || legacy {
		return err
	}
	if (id.RunID == p.q.RunID) != (id.RunNumber == p.q.RunNumber) {
		return errors.New("current alias has contradictory workflow run identity")
	}
	if id.RunNumber > p.q.RunNumber || (id.RunNumber == p.q.RunNumber && id.Attempt > p.q.Attempt) {
		return fmt.Errorf("current alias is from newer run %d attempt %d", id.RunID, id.Attempt)
	}
	if id.RunNumber == p.q.RunNumber && (id.Revision != p.q.Revision || (id.Attempt == p.q.Attempt && d != p.candidate.Digest)) {
		return errors.New("current alias disagrees with this run or attempt")
	}
	return nil
}

func (p ubuntuPromotion) promote(ctx context.Context) error {
	alias, permanent, err := p.preflight(ctx)
	if err != nil {
		return err
	}
	// Check main again after preflight network requests and before any public change.
	if err := p.checkMain(ctx); err != nil {
		return err
	}
	if p.version != "" {
		if permanent == "" {
			if err := p.repo.Tag(ctx, p.candidate, p.version); err != nil {
				return fmt.Errorf("publish permanent version %s: %w", p.version, err)
			}
		}
		if err := p.verify(ctx, p.version); err != nil {
			return err
		}
		if err := p.checkMain(ctx); err != nil {
			return err
		}
	}
	if alias != p.candidate.Digest {
		if err := p.repo.Tag(ctx, p.candidate, p.movable); err != nil {
			return fmt.Errorf("publish movable tag %s: %w", p.movable, err)
		}
	}
	return p.verify(ctx, p.movable)
}

func (p ubuntuPromotion) verify(ctx context.Context, reference string) error {
	d, err := p.repo.Resolve(ctx, reference)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", reference, err)
	}
	if d.Digest != p.candidate.Digest || d.Size != p.candidate.Size {
		return fmt.Errorf("%s resolved to %s, expected %s", reference, d.Digest, p.candidate.Digest)
	}
	manifest, err := fetchUbuntuManifest(ctx, p.repo, d)
	if err != nil {
		return err
	}
	id, legacy, err := ubuntuManifestIdentity(manifest)
	if err != nil || legacy || id != p.q.UbuntuBuildIdentity || manifest.Annotations[annotUbuntuRelease] != p.q.Release ||
		manifest.Annotations[annotDiskDigest] != p.q.DiskDigest.String() || !matchesUbuntuVariant(manifest, p.q.Type, p.q.Arch, p.artifact) {
		return fmt.Errorf("%s does not contain expected Ubuntu qualification metadata", reference)
	}
	for _, blob := range []ocispec.Descriptor{manifest.Config, manifest.Layers[0]} {
		if exists, err := p.repo.Blobs().Exists(ctx, blob); err != nil || !exists {
			return fmt.Errorf("blob %s for %s is unavailable: %v", blob.Digest, reference, err)
		}
	}
	fmt.Printf("Verified %s -> %s (%s %s-%s, revision %s, run %d attempt %d, disk %s)\n",
		reference, d.Digest, p.q.Release, p.q.Type, p.q.Arch, p.q.Revision, p.q.RunID, p.q.Attempt, p.q.DiskDigest)
	return nil
}

func fetchUbuntuManifest(ctx context.Context, repo *remote.Repository, d ocispec.Descriptor) (ocispec.Manifest, error) {
	var manifest ocispec.Manifest
	if !validUbuntuDigest(d.Digest) || d.Size <= 0 || d.Size > 4<<20 || d.MediaType != ocispec.MediaTypeImageManifest {
		return manifest, fmt.Errorf("unexpected Ubuntu manifest descriptor %s", d.Digest)
	}
	body, err := content.FetchAll(ctx, repo, d)
	if err != nil {
		return manifest, err
	}
	if err := json.Unmarshal(body, &manifest); err != nil {
		return manifest, err
	}
	return manifest, nil
}

func validUbuntuDigest(d digest.Digest) bool {
	return d.Validate() == nil && d.Algorithm() == digest.SHA256
}

func matchesUbuntuVariant(manifest ocispec.Manifest, variant, arch string, artifact ArtifactFile) bool {
	vm, err := ubuntuVM(variant, arch)
	if err != nil {
		return false
	}
	return manifest.SchemaVersion == 2 && manifest.MediaType == ocispec.MediaTypeImageManifest &&
		manifest.ArtifactType == ArtifactType && manifest.Subject == nil &&
		validateManifestTarget(manifest, vm) == nil &&
		validateManifestLayers(manifest, []ArtifactFile{artifact}) == nil &&
		validUbuntuDigest(manifest.Config.Digest) && manifest.Config.Size > 0 &&
		validUbuntuDigest(manifest.Layers[0].Digest) && manifest.Layers[0].Size > 0
}

func ubuntuManifestIdentity(manifest ocispec.Manifest) (id UbuntuBuildIdentity, legacy bool, err error) {
	a := manifest.Annotations
	legacy = true
	for _, key := range []string{ocispec.AnnotationRevision, annotUbuntuRelease, annotBuildWorkflow, annotBuildInput, annotBuildRun, annotBuildNumber, annotBuildAttempt, annotDiskDigest} {
		if _, ok := a[key]; ok {
			legacy = false
		}
	}
	if legacy {
		return id, true, nil
	}
	id = UbuntuBuildIdentity{a[ocispec.AnnotationRevision], positiveUint(a[annotBuildRun]), positiveUint(a[annotBuildNumber]), positiveUint(a[annotBuildAttempt])}
	_, dateErr := time.Parse(time.RFC3339, a[ocispec.AnnotationCreated])
	if !id.valid() || dateErr != nil || a[ocispec.AnnotationSource] != ubuntuSource ||
		a[annotBuildWorkflow] != UbuntuPublicationWorkflow || a[annotBuildInput] != "cloudimg" ||
		!ubuntuPointRelease.MatchString(a[annotUbuntuRelease]) || len(manifest.Layers) != 1 ||
		manifest.Layers[0].Digest.String() != a[annotDiskDigest] {
		return id, false, errors.New("invalid or incomplete Ubuntu build provenance")
	}
	return id, false, nil
}

func positiveUint(s string) uint64 {
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil || strconv.FormatUint(n, 10) != s {
		return 0
	}
	return n
}
