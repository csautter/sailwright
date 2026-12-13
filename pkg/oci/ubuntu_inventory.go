package oci

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2/content"
	"oras.land/oras-go/v2/registry/remote"
	"oras.land/oras-go/v2/registry/remote/auth"
)

const (
	dockerImageIndex    = "application/vnd.docker.distribution.manifest.list.v2+json"
	dockerImageManifest = "application/vnd.docker.distribution.manifest.v2+json"
)

type inventoryManifest struct {
	ocispec.Descriptor
	Subject  *ocispec.Descriptor  `json:"subject"`
	Children []ocispec.Descriptor `json:"manifests"`
}

func (inventory ubuntuInventory) readRegistry(ctx context.Context, repo *remote.Repository, expectedTags map[string]digest.Digest) error {
	if err := corroborateTags(ctx, repo, expectedTags); err != nil {
		return err
	}
	manifests := make(map[digest.Digest]inventoryManifest, len(inventory))
	for _, d := range slices.Sorted(maps.Keys(inventory)) {
		desc, err := repo.Resolve(ctx, d.String())
		if err != nil {
			return fmt.Errorf("resolve package version %s: %w", d, err)
		}
		if desc.Digest != d || !validInventoryDescriptor(desc) || desc.Size > 4<<20 {
			return fmt.Errorf("invalid OCI manifest descriptor for package version %s", d)
		}
		body, err := content.FetchAll(ctx, repo, desc)
		if err != nil {
			return err
		}
		manifest, variant, err := decodeInventoryManifest(desc, body, inventory)
		if err != nil {
			return fmt.Errorf("inspect manifest %s: %w", d, err)
		}
		manifests[d] = manifest
		inventory[d].Variant = variant
	}
	if err := inventory.linkManifests(manifests, expectedTags, func(d digest.Digest) ([]ocispec.Descriptor, bool, error) {
		return listInventoryReferrers(ctx, repo, d)
	}); err != nil {
		return err
	}
	return corroborateTags(ctx, repo, expectedTags)
}

func corroborateTags(ctx context.Context, repo *remote.Repository, expected map[string]digest.Digest) error {
	tags := make(map[string]digest.Digest)
	repo.TagListMaxPages = 1000
	err := repo.Tags(ctx, "", func(page []string) error {
		for _, tag := range page {
			if tag == "" || expected[tag] == "" || tags[tag] != "" {
				return fmt.Errorf("missing, unexpected or duplicate registry tag %q", tag)
			}
			d, err := repo.Resolve(ctx, tag)
			if err != nil {
				return err
			}
			tags[tag] = d.Digest
		}
		return nil
	})
	if err != nil {
		return err
	}
	if !maps.Equal(tags, expected) {
		return errors.New("package API and registry disagree about the current tags or their digests")
	}
	return nil
}

func decodeInventoryManifest(desc ocispec.Descriptor, body []byte, inventory ubuntuInventory) (inventoryManifest, string, error) {
	node := inventoryManifest{Descriptor: desc}
	switch desc.MediaType {
	case ocispec.MediaTypeImageIndex, dockerImageIndex:
		var index ocispec.Index
		if err := json.Unmarshal(body, &index); err != nil {
			return node, "", err
		}
		if index.SchemaVersion != 2 || (index.MediaType != "" && index.MediaType != desc.MediaType) || index.Manifests == nil {
			return node, "", errors.New("malformed image index")
		}
		node.Subject = index.Subject
		node.Children = index.Manifests
	case ocispec.MediaTypeImageManifest, dockerImageManifest:
		var manifest ocispec.Manifest
		if err := json.Unmarshal(body, &manifest); err != nil {
			return node, "", err
		}
		if manifest.SchemaVersion != 2 || (manifest.MediaType != "" && manifest.MediaType != desc.MediaType) || manifest.Layers == nil {
			return node, "", errors.New("malformed image manifest")
		}
		node.Subject = manifest.Subject
		for _, blob := range append([]ocispec.Descriptor{manifest.Config}, manifest.Layers...) {
			if !validInventoryDescriptor(blob) {
				return node, "", fmt.Errorf("invalid manifest blob descriptor %s", blob.Digest)
			}
			if inventory[blob.Digest] != nil {
				node.Children = append(node.Children, blob)
			}
		}
		variant, arch := manifest.Annotations[AnnotationVMType], manifest.Annotations[AnnotationVMArch]
		if _, err := ubuntuVM(variant, arch); err == nil {
			layer := ArtifactFile{Name: "ubuntu/qemu-ubuntu-" + variant + "-packer-" + arch + ".qcow2", MediaType: MediaTypeQCOW2}
			if _, _, err := ubuntuManifestIdentity(manifest); err == nil && matchesUbuntuVariant(manifest, variant, arch, layer) {
				return node, variant + "-" + arch, nil
			}
		}
	default:
		return node, "", fmt.Errorf("cannot determine references of unrecognized manifest type %q", desc.MediaType)
	}
	return node, "", nil
}

func validInventoryDescriptor(d ocispec.Descriptor) bool {
	return validUbuntuDigest(d.Digest) && d.Size >= 0 && d.MediaType != ""
}

func (inventory ubuntuInventory) linkManifests(manifests map[digest.Digest]inventoryManifest, tags map[string]digest.Digest, referrers func(digest.Digest) ([]ocispec.Descriptor, bool, error)) error {
	for tag := range tags {
		if encoded, ok := strings.CutPrefix(tag, "sha256-"); ok {
			subject := digest.Digest("sha256:" + encoded)
			if validUbuntuDigest(subject) && inventory[subject] == nil {
				return fmt.Errorf("subject %s for referrers tag %s is missing from inventory", subject, tag)
			}
		}
	}
	link := func(from digest.Digest, to ocispec.Descriptor) error {
		node, ok := manifests[to.Digest]
		if !validInventoryDescriptor(to) || !ok || node.Size != to.Size || node.MediaType != to.MediaType {
			return fmt.Errorf("incomplete or contradictory OCI reference from %s to %s", from, to.Digest)
		}
		inventory[from].related = append(inventory[from].related, to.Digest)
		return nil
	}
	subjectReferrers := make(map[digest.Digest][]digest.Digest)
	for d, node := range manifests {
		for _, child := range node.Children {
			if err := link(d, child); err != nil {
				return err
			}
		}
		if node.Subject != nil {
			if err := link(d, *node.Subject); err != nil {
				return err
			}
			subject := node.Subject.Digest
			subjectReferrers[subject] = append(subjectReferrers[subject], d)
			inventory[subject].related = append(inventory[subject].related, d)
		}
	}
	var nativeSupport *bool
	for _, d := range slices.Sorted(maps.Keys(manifests)) {
		native, supported, err := referrers(d)
		if err != nil {
			return fmt.Errorf("enumerate referrers of %s: %w", d, err)
		}
		if nativeSupport != nil && *nativeSupport != supported {
			return errors.New("inconsistent registry support for the referrers API")
		}
		nativeSupport = &supported
		addReferrers := func(refs []ocispec.Descriptor) error {
			for _, ref := range refs {
				node := manifests[ref.Digest]
				if node.Subject == nil || node.Subject.Digest != d {
					return fmt.Errorf("referrer %s has missing or contradictory subject %s", ref.Digest, d)
				}
				if err := link(d, ref); err != nil {
					return err
				}
			}
			return nil
		}
		if err := addReferrers(native); err != nil {
			return err
		}
		if supported {
			// A fallback index cannot corroborate the completeness of the native API.
			nativeDigests := make(map[digest.Digest]bool, len(native))
			for _, ref := range native {
				nativeDigests[ref.Digest] = true
			}
			for _, ref := range subjectReferrers[d] {
				if !nativeDigests[ref] {
					return fmt.Errorf("referrer %s of %s missing from registry referrers inventory", ref, d)
				}
			}
		}
		if indexDigest := tags["sha256-"+d.Encoded()]; indexDigest != "" {
			index := manifests[indexDigest]
			if index.MediaType != ocispec.MediaTypeImageIndex || index.Children == nil {
				return fmt.Errorf("invalid referrers tag index for %s", d)
			}
			if err := addReferrers(index.Children); err != nil {
				return err
			}
			// A tagged referrers index also retains the subject, even if it is empty.
			inventory[indexDigest].related = append(inventory[indexDigest].related, d)
		}
		// In tag fallback mode the corroborated complete version list still
		// contributes every explicit subject edge, including unindexed ones.
	}
	return nil
}

func listInventoryReferrers(ctx context.Context, repo *remote.Repository, d digest.Digest) ([]ocispec.Descriptor, bool, error) {
	u := &url.URL{
		Scheme: "https", Host: repo.Reference.Registry,
		Path: "/v2/" + repo.Reference.Repository + "/referrers/" + d.String(),
	}
	if repo.PlainHTTP {
		u.Scheme = "http"
	}
	ctx = auth.AppendRepositoryScope(ctx, repo.Reference, auth.ActionPull)
	headers := make(http.Header)
	headers.Set("Accept", ocispec.MediaTypeImageIndex)
	var refs []ocispec.Descriptor
	seen := make(map[digest.Digest]bool)
	err := readInventoryPages(ctx, repo.Client, u, headers, nil, func(index ocispec.Index) error {
		if index.SchemaVersion != 2 || (index.MediaType != "" && index.MediaType != ocispec.MediaTypeImageIndex) || index.Manifests == nil {
			return errors.New("invalid registry referrers index")
		}
		for _, ref := range index.Manifests {
			if seen[ref.Digest] {
				return fmt.Errorf("duplicate registry referrer %s", ref.Digest)
			}
			seen[ref.Digest] = true
			refs = append(refs, ref)
		}
		return nil
	})
	if errors.Is(err, errInitialInventoryNotFound) {
		return nil, false, nil
	}
	return refs, true, err
}

type httpDoer interface {
	Do(*http.Request) (*http.Response, error)
}

var (
	inventoryLink               = regexp.MustCompile(`^\s*<([^>]+)>;\s*rel=(?:"([a-z]+)"|([a-z]+))\s*(,|$)`)
	errInitialInventoryNotFound = errors.New("inventory endpoint returned 404 on first page")
)

func readInventoryPages[T any](ctx context.Context, client httpDoer, start *url.URL, headers http.Header,
	nextPage func(*url.URL, map[string]*url.URL, T) (*url.URL, error), usePage func(T) error,
) error {
	seen := make(map[string]bool)
	for u := start; u != nil; {
		if !sameInventoryEndpoint(start, u) || seen[u.String()] || len(seen) == 1000 {
			return fmt.Errorf("invalid, repeated or excessive pagination link for %s", start.Path)
		}
		seen[u.String()] = true
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return err
		}
		req.Header = headers.Clone()
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		// Each page counts only as one direct response from the exact URL
		// whose position the pagination checks validated. A client that
		// followed a redirect would hand over another page's body.
		if resp.Request == nil || resp.Request.URL == nil || resp.Request.URL.String() != u.String() {
			closeInventoryBody(resp)
			return fmt.Errorf("GET %s: inventory response came from another URL", u.Path)
		}
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			closeInventoryBody(resp)
			return fmt.Errorf("GET %s: refusing HTTP %d redirect for an inventory page", u.Path, resp.StatusCode)
		}
		if resp.StatusCode != http.StatusOK {
			closeInventoryBody(resp)
			if resp.StatusCode == http.StatusNotFound && len(seen) == 1 {
				return fmt.Errorf("%s: %w", u.Path, errInitialInventoryNotFound)
			}
			return fmt.Errorf("GET %s: HTTP %d", u.Path, resp.StatusCode)
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, (4<<20)+1))
		closeInventoryBody(resp)
		if err != nil {
			return err
		}
		mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		if len(body) > 4<<20 || (headers.Get("Accept") == ocispec.MediaTypeImageIndex && mediaType != ocispec.MediaTypeImageIndex) {
			return errors.New("unexpected inventory page size or content type")
		}
		var page T
		if err := json.Unmarshal(body, &page); err != nil {
			return err
		}
		if err := usePage(page); err != nil {
			return err
		}
		links, err := inventoryPageLinks(u, resp.Header.Values("Link"))
		if err != nil {
			return err
		}
		next := links["next"]
		if nextPage != nil {
			next, err = nextPage(u, links, page)
			if err != nil {
				return err
			}
		}
		u = next
	}
	return nil
}

// closeInventoryBody closes a page response body whose outcome is already
// decided. The close error is discarded on purpose: it cannot change the
// rejection or the success this page already returns.
func closeInventoryBody(resp *http.Response) {
	_ = resp.Body.Close()
}

func sameInventoryEndpoint(start, link *url.URL) bool {
	return link.Scheme == start.Scheme && link.Host == start.Host && link.Path == start.Path &&
		link.User == nil && link.Fragment == ""
}

func inventoryPageLinks(current *url.URL, links []string) (map[string]*url.URL, error) {
	pages := make(map[string]*url.URL)
	for _, line := range links {
		for {
			parts := inventoryLink.FindStringSubmatch(line)
			if parts == nil {
				return nil, fmt.Errorf("invalid pagination header on %s", current.Path)
			}
			rel := parts[2] + parts[3]
			if pages[rel] != nil {
				return nil, fmt.Errorf("multiple %s pagination links on %s", rel, current.Path)
			}
			page, err := current.Parse(parts[1])
			if err != nil {
				return nil, err
			}
			pages[rel] = page
			if parts[4] == "" {
				break
			}
			line = line[len(parts[0]):]
		}
	}
	return pages, nil
}
