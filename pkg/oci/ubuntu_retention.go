package oci

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/opencontainers/go-digest"
)

const UbuntuRetentionAge = 14 * 24 * time.Hour

// packageVersionsURL is a var rather than a const so that unit tests can point
// PreviewUbuntuRetention's inventory read at a local fixture server. The
// production value is fixed.
var packageVersionsURL = "https://api.github.com/users/csautter/packages/container/ubuntu-24/versions?per_page=100&state=active"

// packageInventoryClient reads the numbered package version pages. It never
// follows redirects, so readInventoryPages sees any 3xx and rejects it instead
// of accepting another page's body under the requested page number.
var packageInventoryClient = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type UbuntuRetentionReport struct {
	Repository string                    `json:"repository"`
	ObservedAt time.Time                 `json:"observed_at"`
	Versions   []UbuntuRetentionDecision `json:"versions"`
}

type UbuntuRetentionDecision struct {
	ID        int64         `json:"id"`
	Digest    digest.Digest `json:"digest"`
	Variant   string        `json:"variant"`
	CreatedAt time.Time     `json:"created_at"`
	UpdatedAt time.Time     `json:"updated_at"`
	Tags      []string      `json:"tags"`
	Candidate bool          `json:"candidate"`
	Reasons   []string      `json:"reasons"`
}

type githubPackageVersion struct {
	ID        int64         `json:"id"`
	Name      digest.Digest `json:"name"`
	CreatedAt time.Time     `json:"created_at"`
	UpdatedAt time.Time     `json:"updated_at"`
	Metadata  struct {
		Type      string `json:"package_type"`
		Container struct {
			Tags []string `json:"tags"`
		} `json:"container"`
	} `json:"metadata"`
}

type ubuntuInventoryVersion struct {
	UbuntuRetentionDecision
	related []digest.Digest
}

type ubuntuInventory map[digest.Digest]*ubuntuInventoryVersion

// PreviewUbuntuRetention only reads package and OCI data. The optional
// baseline must come from an earlier successful inventory made by the same
// workflow and be accompanied by its GitHub artifact creation time.
func PreviewUbuntuRetention(ctx context.Context, packageToken string, opts RegistryOptions, baselinePath string, baselineCreatedAt time.Time) (UbuntuRetentionReport, error) {
	if packageToken == "" {
		return UbuntuRetentionReport{}, errors.New("missing token for the GitHub package versions API")
	}
	var baseline *UbuntuRetentionReport
	if baselinePath != "" {
		baseline = new(UbuntuRetentionReport)
		if err := readOCIJSON(baselinePath, baseline); err != nil {
			return UbuntuRetentionReport{}, fmt.Errorf("read prior Ubuntu inventory: %w", err)
		}
	}
	ref, err := parsePullReference(PublishedUbuntuRepository + ":server-amd64-linux-build")
	if err != nil {
		return UbuntuRetentionReport{}, err
	}
	repo, err := newRepository(ref, opts)
	if err != nil {
		return UbuntuRetentionReport{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	start := time.Now().UTC()
	inventory, tags, err := readPackageInventory(ctx, packageVersionsURL, packageToken, packageInventoryClient, start)
	if err != nil {
		return UbuntuRetentionReport{}, fmt.Errorf("package versions inventory unavailable or incomplete: %w", err)
	}
	if err := inventory.readRegistry(ctx, repo, tags); err != nil {
		return UbuntuRetentionReport{}, fmt.Errorf("cannot corroborate the package inventory with GHCR: %w", err)
	}
	return inventory.preview(start, baseline, baselineCreatedAt)
}

func readPackageInventory(ctx context.Context, endpoint, token string, client httpDoer, now time.Time) (ubuntuInventory, map[string]digest.Digest, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, nil, err
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return nil, nil, err
	}
	size, err := strconv.Atoi(query.Get("per_page"))
	if err != nil || len(query["per_page"]) != 1 || size < 1 || size > 100 {
		return nil, nil, errors.New("invalid package inventory page size")
	}
	if page, ok := query["page"]; ok && !slices.Equal(page, []string{"1"}) {
		return nil, nil, errors.New("package inventory must start at page 1")
	}
	query.Del("page")
	pagination := packagePagination{selection: query.Encode(), size: size, current: 1}
	headers := make(http.Header)
	headers.Set("Accept", "application/vnd.github+json")
	headers.Set("X-GitHub-Api-Version", "2022-11-28")
	headers.Set("Authorization", "Bearer "+token)
	inventory := make(ubuntuInventory)
	tags := make(map[string]digest.Digest)
	ids := make(map[int64]bool)
	err = readInventoryPages(ctx, client, u, headers, pagination.next, func(versions []githubPackageVersion) error {
		if versions == nil {
			return errors.New("missing package version list")
		}
		for _, v := range versions {
			if v.ID <= 0 || !validUbuntuDigest(v.Name) || v.CreatedAt.IsZero() || v.UpdatedAt.Before(v.CreatedAt) ||
				v.UpdatedAt.After(now) || v.Metadata.Type != "container" || v.Metadata.Container.Tags == nil {
				return fmt.Errorf("missing or invalid package version metadata for ID %d (%s)", v.ID, v.Name)
			}
			if inventory[v.Name] != nil || ids[v.ID] {
				return fmt.Errorf("duplicate package version ID or digest %d (%s)", v.ID, v.Name)
			}
			ids[v.ID] = true
			for _, tag := range v.Metadata.Container.Tags {
				if tags[tag] != "" || tag == "" {
					return fmt.Errorf("missing or duplicate package version tag %q", tag)
				}
				tags[tag] = v.Name
			}
			inventory[v.Name] = &ubuntuInventoryVersion{UbuntuRetentionDecision: UbuntuRetentionDecision{
				ID: v.ID, Digest: v.Name, Tags: v.Metadata.Container.Tags, CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt,
			}}
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	if len(inventory) == 0 {
		return nil, nil, errors.New("empty package version listing")
	}
	return inventory, tags, nil
}

type packagePagination struct {
	selection string
	size      int
	current   int
	last      int
	probing   bool
}

func (p *packagePagination) next(current *url.URL, links map[string]*url.URL, versions []githubPackageVersion) (*url.URL, error) {
	for rel, link := range links {
		query, err := url.ParseQuery(link.RawQuery)
		page, pageErr := strconv.Atoi(query.Get("page"))
		if !sameInventoryEndpoint(current, link) || err != nil || pageErr != nil || page < 1 ||
			len(query["page"]) != 1 || query.Get("page") != strconv.Itoa(page) {
			return nil, fmt.Errorf("invalid %s package pagination link on page %d", rel, p.current)
		}
		query.Del("page")
		if query.Encode() != p.selection {
			return nil, fmt.Errorf("%s package pagination link changed selection parameters on page %d", rel, p.current)
		}
		switch rel {
		case "first":
			if page == 1 {
				continue
			}
		case "prev":
			if page == p.current-1 {
				continue
			}
		case "next":
			if page == p.current+1 {
				continue
			}
		case "last":
			if (p.last == 0 && page >= p.current) || p.last == page {
				p.last = page
				continue
			}
		}
		return nil, fmt.Errorf("contradictory %s package pagination link from page %d to %d", rel, p.current, page)
	}

	next := links["next"]
	switch {
	case p.probing:
		if len(versions) != 0 || next != nil {
			return nil, fmt.Errorf("package inventory continued on page %d after a terminal page", p.current)
		}
		return nil, nil
	case (p.last > p.current && next == nil) || (p.last == p.current && next != nil):
		return nil, fmt.Errorf("package pagination links disagree about the last page on page %d", p.current)
	case len(versions) > p.size || (next != nil && len(versions) < p.size) || (p.current > 1 && len(versions) == 0):
		return nil, fmt.Errorf("unexpected package inventory size on page %d: %d versions", p.current, len(versions))
	case next != nil:
		p.current++
		return next, nil
	case len(versions) == p.size:
		// A full page without a next link may have hidden a continuation.
		p.last = p.current
		p.current++
		p.probing = true
		probe := *current
		query := probe.Query()
		query.Set("page", strconv.Itoa(p.current))
		probe.RawQuery = query.Encode()
		return &probe, nil
	default:
		return nil, nil
	}
}

func (inventory ubuntuInventory) preview(now time.Time, baseline *UbuntuRetentionReport, baselineCreatedAt time.Time) (UbuntuRetentionReport, error) {
	cutoff := now.Add(-UbuntuRetentionAge)
	previous := make(map[digest.Digest]UbuntuRetentionDecision)
	if baseline != nil {
		if baseline.Repository != PublishedUbuntuRepository || baseline.ObservedAt.IsZero() || baseline.ObservedAt.After(baselineCreatedAt) ||
			baselineCreatedAt.After(cutoff) || len(baseline.Versions) == 0 {
			return UbuntuRetentionReport{}, errors.New("prior Ubuntu inventory is invalid or too recent")
		}
		ids := make(map[int64]bool)
		for _, v := range baseline.Versions {
			if v.ID <= 0 || ids[v.ID] || previous[v.Digest].ID != 0 || !validUbuntuDigest(v.Digest) ||
				v.Tags == nil || v.CreatedAt.IsZero() || v.UpdatedAt.Before(v.CreatedAt) || v.UpdatedAt.After(baseline.ObservedAt) {
				return UbuntuRetentionReport{}, fmt.Errorf("invalid prior inventory entry %d (%s)", v.ID, v.Digest)
			}
			ids[v.ID] = true
			previous[v.Digest] = v
		}
	}

	untagged := make(map[string][]*ubuntuInventoryVersion)
	digests := slices.Sorted(maps.Keys(inventory))
	for _, d := range digests {
		v := inventory[d]
		v.Reasons = nil
		v.Candidate = false
		switch {
		case len(v.Tags) > 0:
			v.Reasons = append(v.Reasons, "tagged")
		case v.Variant == "":
			v.Reasons = append(v.Reasons, "no verified Ubuntu variant")
		default:
			untagged[v.Variant] = append(untagged[v.Variant], v)
		}
	}
	for _, versions := range untagged {
		slices.SortFunc(versions, func(a, b *ubuntuInventoryVersion) int { return b.CreatedAt.Compare(a.CreatedAt) })
		// Also keep any ties at the rollback cutoff rather than using ID as a clock.
		rollbackCutoff := versions[min(2, len(versions))-1].CreatedAt
		for _, v := range versions {
			if !v.CreatedAt.Before(rollbackCutoff) {
				v.Reasons = append(v.Reasons, "among the two newest untagged builds of this variant")
			}
			if v.UpdatedAt.After(cutoff) {
				v.Reasons = append(v.Reasons, "package version created or updated within 14 days")
			}
			p := previous[v.Digest]
			if p.ID != v.ID || p.Variant != v.Variant || !p.CreatedAt.Equal(v.CreatedAt) ||
				!p.UpdatedAt.Equal(v.UpdatedAt) || len(p.Tags) != 0 {
				v.Reasons = append(v.Reasons, "no matching untagged observation at least 14 days old")
			}
		}
	}

	// Any retained object may depend on further package versions, including an
	// untagged index child or a subject needed by a retained referrer.
	var queue []digest.Digest
	seen := make(map[digest.Digest]bool)
	for _, d := range digests {
		v := inventory[d]
		if len(v.Reasons) > 0 {
			queue = append(queue, d)
			seen[d] = true
		}
	}
	for i := 0; i < len(queue); i++ {
		for _, d := range inventory[queue[i]].related {
			v := inventory[d]
			if v == nil {
				return UbuntuRetentionReport{}, fmt.Errorf("reference outside the package inventory: %s", d)
			}
			if !seen[d] {
				v.Reasons = append(v.Reasons, "required by retained manifest "+queue[i].String())
				queue = append(queue, d)
				seen[d] = true
			}
		}
	}

	report := UbuntuRetentionReport{Repository: PublishedUbuntuRepository, ObservedAt: now}
	for _, d := range digests {
		v := inventory[d]
		if len(v.Reasons) == 0 {
			v.Candidate = true
			v.Reasons = []string{"observed untagged at least 14 days apart, outside the rollback reserve, and outside retained OCI references"}
		}
		report.Versions = append(report.Versions, v.UbuntuRetentionDecision)
	}
	return report, nil
}
