package oci

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2/registry/remote"
)

func TestUbuntuRetentionPreview(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	inventory := make(ubuntuInventory)
	prior := &UbuntuRetentionReport{Repository: PublishedUbuntuRepository, ObservedAt: now.Add(-15 * 24 * time.Hour)}
	add := func(id int64, variant string, days int, tags []string, seen bool) *ubuntuInventoryVersion {
		t.Helper()
		if tags == nil {
			tags = []string{}
		}
		d := digest.FromString(fmt.Sprint(id))
		created := now.Add(-time.Duration(days) * 24 * time.Hour)
		v := &ubuntuInventoryVersion{UbuntuRetentionDecision: UbuntuRetentionDecision{
			ID: id, Digest: d, Variant: variant, CreatedAt: created, UpdatedAt: created, Tags: tags,
		}}
		inventory[d] = v
		if seen {
			prior.Versions = append(prior.Versions, v.UbuntuRetentionDecision)
		}
		return v
	}
	tagged := add(1, "", 90, []string{"unknown-tag"}, true)
	recent := add(2, "server-amd64", 1, nil, false)
	second := add(3, "server-amd64", 20, nil, true)
	tied := add(4, "server-amd64", 20, nil, true)
	legacyRecentlyDisplaced := add(5, "server-amd64", 90, nil, false)
	dependent := add(6, "server-amd64", 37, nil, true)
	transitive := add(7, "server-amd64", 50, nil, true)
	old := add(8, "server-amd64", 60, nil, true)
	ambiguous := add(9, "", 90, nil, true)
	updated := add(10, "server-amd64", 45, nil, true)
	updated.UpdatedAt = now.Add(-12 * time.Hour)
	wasTagged := add(11, "server-amd64", 75, nil, true)
	prior.Versions[len(prior.Versions)-1].Tags = []string{"server-amd64-linux-build"}
	otherVariant := add(12, "server-arm64", 100, nil, true)
	tagged.related = []digest.Digest{dependent.Digest}
	dependent.related = []digest.Digest{transitive.Digest}

	report, err := inventory.preview(now, prior, prior.ObservedAt.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	decisions := make(map[int64]UbuntuRetentionDecision)
	for _, v := range report.Versions {
		decisions[v.ID] = v
	}
	if !decisions[old.ID].Candidate {
		t.Errorf("eligible predecessor was kept: %+v", decisions[old.ID])
	}
	for _, v := range []*ubuntuInventoryVersion{tagged, recent, second, tied, legacyRecentlyDisplaced, dependent, transitive, ambiguous, updated, wasTagged, otherVariant} {
		if decision := decisions[v.ID]; decision.Candidate || len(decision.Reasons) == 0 {
			t.Errorf("retained version missing a keep decision: %+v", decision)
		}
	}
	if _, err := inventory.preview(now, prior, now.Add(-13*24*time.Hour)); err == nil {
		t.Fatal("accepted a baseline artifact younger than the retention window")
	}
}

func TestUbuntuRetentionIncompleteInventory(t *testing.T) {
	old := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	makeVersion := func(id int64, tags []string) githubPackageVersion {
		var v githubPackageVersion
		v.ID, v.Name, v.CreatedAt, v.UpdatedAt = id, digest.FromString(fmt.Sprint(id)), old, old
		v.Metadata.Type, v.Metadata.Container.Tags = "container", tags
		return v
	}
	for _, tc := range []struct {
		name        string
		secondCode  int
		second      githubPackageVersion
		badNextLink bool
		expectError string
	}{
		{name: "both pages", secondCode: 200, second: makeVersion(2, []string{})},
		{name: "permission denied", secondCode: 403, expectError: "HTTP 403"},
		{name: "missing next page", secondCode: 404, expectError: "HTTP 404"},
		{name: "missing tags", secondCode: 200, second: makeVersion(2, nil), expectError: "missing or invalid"},
		{name: "duplicate version", secondCode: 200, second: makeVersion(1, []string{}), expectError: "duplicate"},
		{name: "off-site pagination", badNextLink: true, expectError: "pagination link"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer read-only-fixture" {
					t.Errorf("unexpected package inventory request %s %s", r.Method, r.URL)
				}
				switch r.URL.Query().Get("page") {
				case "2":
					w.WriteHeader(tc.secondCode)
					if tc.secondCode == 200 {
						json.NewEncoder(w).Encode([]githubPackageVersion{tc.second})
					}
					return
				case "3":
					json.NewEncoder(w).Encode([]githubPackageVersion{})
					return
				}
				next := "</versions?per_page=1&page=2>; rel=\"next\""
				if tc.badNextLink {
					next = "<https://example.invalid/versions>; rel=\"next\""
				}
				w.Header().Set("Link", next)
				json.NewEncoder(w).Encode([]githubPackageVersion{makeVersion(1, []string{"server-amd64-linux-build"})})
			}))
			defer server.Close()
			got, tags, err := readPackageInventory(context.Background(), server.URL+"/versions?per_page=1", "read-only-fixture", server.Client(), old.Add(time.Hour))
			if tc.expectError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.expectError) || got != nil || tags != nil {
					t.Fatalf("want empty failed inventory with %q, got %v %v %v", tc.expectError, got, tags, err)
				}
				return
			}
			if err != nil || len(got) != 2 || !reflect.DeepEqual(tags, map[string]digest.Digest{"server-amd64-linux-build": makeVersion(1, nil).Name}) {
				t.Fatalf("incorrect paginated inventory: %v, %v, %v", got, tags, err)
			}
		})
	}
}

func TestUbuntuRetentionPackagePagination(t *testing.T) {
	const (
		next2 = `</versions?page=2&state=active&per_page=1>; rel="next"`
		last1 = `</versions?page=1&per_page=1&state=active>; rel="last"`
		last3 = `</versions?page=3&per_page=1&state=active>; rel="last"`
	)
	for _, tc := range []struct {
		name        string
		firstLink   string
		secondLink  string
		secondEmpty bool
		pages       []int
		wantCount   int
		wantError   string
	}{
		{name: "last without next", firstLink: last3, pages: []int{1}, wantError: "disagree about the last page"},
		{name: "skipped next", firstLink: `</versions?per_page=1&state=active&page=3>; rel="next"`, pages: []int{1}, wantError: "contradictory next"},
		{name: "next past last", firstLink: next2 + ", " + last1, pages: []int{1}, wantError: "disagree about the last page"},
		{name: "missing next before advertised last", firstLink: next2 + ", " + last3, pages: []int{1, 2}, wantError: "disagree about the last page"},
		{name: "last changes", firstLink: next2 + ", " + last3, secondLink: `</versions?per_page=1&state=active&page=2>; rel="last"`, pages: []int{1, 2}, wantError: "contradictory last"},
		{name: "wrong prev", firstLink: next2, secondLink: `</versions?per_page=1&state=active&page=2>; rel="prev"`, pages: []int{1, 2}, wantError: "contradictory prev"},
		{name: "state changes", firstLink: `</versions?per_page=1&state=deleted&page=2>; rel="next"`, pages: []int{1}, wantError: "changed selection parameters"},
		{name: "page size changes", firstLink: `</versions?per_page=2&state=active&page=2>; rel="next"`, pages: []int{1}, wantError: "changed selection parameters"},
		{name: "duplicate page parameter", firstLink: `</versions?per_page=1&state=active&page=2&page=3>; rel="next"`, pages: []int{1}, wantError: "invalid next"},
		{name: "full terminal page", secondEmpty: true, pages: []int{1, 2}, wantCount: 1},
		{name: "full declared terminal page", firstLink: last1, secondEmpty: true, secondLink: last1, pages: []int{1, 2}, wantCount: 1},
		{name: "nonempty probe after full page", pages: []int{1, 2}, wantError: "after a terminal page"},
		{name: "empty advertised next page", firstLink: next2, secondEmpty: true, pages: []int{1, 2}, wantError: "unexpected package inventory size"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now().UTC()
			requests := make(chan int, 10)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				query := r.URL.Query()
				if query.Get("state") != "active" || query.Get("per_page") != "1" {
					t.Errorf("unstable package inventory request: %s", r.URL)
				}
				page := 1
				if query.Has("page") {
					page, _ = strconv.Atoi(query.Get("page"))
				}
				requests <- page
				if link := map[int]string{1: tc.firstLink, 2: tc.secondLink}[page]; link != "" {
					w.Header().Set("Link", link)
				}
				reply := []githubPackageVersion{}
				if page == 1 || (page == 2 && !tc.secondEmpty) {
					v := githubPackageVersion{
						ID: int64(page), Name: digest.FromString(fmt.Sprint(page)),
						CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour),
					}
					v.Metadata.Type, v.Metadata.Container.Tags = "container", []string{}
					reply = append(reply, v)
				}
				json.NewEncoder(w).Encode(reply)
			}))
			defer server.Close()
			got, tags, err := readPackageInventory(context.Background(), server.URL+"/versions?per_page=1&state=active", "fixture", server.Client(), now)
			var pages []int
			for len(requests) > 0 {
				pages = append(pages, <-requests)
			}
			if !slices.Equal(pages, tc.pages) {
				t.Errorf("requested pages = %v, want %v", pages, tc.pages)
			}
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) || got != nil || tags != nil {
					t.Fatalf("want empty failed inventory with %q, got %v %v %v", tc.wantError, got, tags, err)
				}
			} else if err != nil || len(got) != tc.wantCount {
				t.Fatalf("inventory = %v, %v, want %d versions", got, err, tc.wantCount)
			}
		})
	}
}

// TestUbuntuRetentionInventoryRefusesRedirects reproduces a page 2 that
// redirects to page 3 on the same origin and path. Only page 1 and page 3
// would carry records, so accepting page 3's body as page 2 would silently
// drop page 2's versions from an apparently complete inventory.
func TestUbuntuRetentionInventoryRefusesRedirects(t *testing.T) {
	for _, tc := range []struct {
		name      string
		client    func(*httptest.Server) httpDoer
		wantPages []int
		wantError string
	}{
		// The client PreviewUbuntuRetention uses in production.
		{name: "production client", client: func(*httptest.Server) httpDoer { return packageInventoryClient }, wantPages: []int{1, 2}, wantError: "refusing HTTP 307 redirect"},
		// A client that follows redirects must still be rejected by the reader.
		{name: "redirect-following client", client: func(s *httptest.Server) httpDoer { return s.Client() }, wantPages: []int{1, 2, 3}, wantError: "came from another URL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now().UTC()
			requests := make(chan int, 10)
			version := func(id int64) githubPackageVersion {
				v := githubPackageVersion{
					ID: id, Name: digest.FromString(fmt.Sprint(id)),
					CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour),
				}
				v.Metadata.Type, v.Metadata.Container.Tags = "container", []string{}
				return v
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				page := 1
				if r.URL.Query().Has("page") {
					page, _ = strconv.Atoi(r.URL.Query().Get("page"))
				}
				requests <- page
				switch page {
				case 1:
					w.Header().Set("Link", `</versions?page=2&state=active&per_page=2>; rel="next"`)
					json.NewEncoder(w).Encode([]githubPackageVersion{version(1), version(2)})
				case 2:
					http.Redirect(w, r, "/versions?page=3&state=active&per_page=2", http.StatusTemporaryRedirect)
				case 3:
					w.Header().Set("Link", `</versions?page=2&state=active&per_page=2>; rel="prev"`)
					json.NewEncoder(w).Encode([]githubPackageVersion{version(5)})
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			got, tags, err := readPackageInventory(context.Background(), server.URL+"/versions?per_page=2&state=active", "fixture", tc.client(server), now)
			var pages []int
			for len(requests) > 0 {
				pages = append(pages, <-requests)
			}
			if !slices.Equal(pages, tc.wantPages) {
				t.Errorf("requested pages = %v, want %v", pages, tc.wantPages)
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantError) || got != nil || tags != nil {
				t.Fatalf("want empty failed inventory with %q, got %v %v %v", tc.wantError, got, tags, err)
			}
		})
	}
}

// TestUbuntuRetentionPreviewUsesRefusingInventoryClient pins that
// PreviewUbuntuRetention reads the package inventory through the production
// redirect-refusing packageInventoryClient. A redirect-following client such
// as http.DefaultClient would follow the page-2 redirect, fetch page 3, and
// fail with "came from another URL" instead, so both assertions below would
// fail.
func TestUbuntuRetentionPreviewUsesRefusingInventoryClient(t *testing.T) {
	now := time.Now().UTC()
	requests := make(chan int, 10)
	version := func(id int64) githubPackageVersion {
		v := githubPackageVersion{
			ID: id, Name: digest.FromString(fmt.Sprint(id)),
			CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour),
		}
		v.Metadata.Type, v.Metadata.Container.Tags = "container", []string{}
		return v
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page := 1
		if r.URL.Query().Has("page") {
			page, _ = strconv.Atoi(r.URL.Query().Get("page"))
		}
		requests <- page
		switch page {
		case 1:
			w.Header().Set("Link", `</versions?page=2&state=active&per_page=2>; rel="next"`)
			json.NewEncoder(w).Encode([]githubPackageVersion{version(1), version(2)})
		case 2:
			http.Redirect(w, r, "/versions?page=3&state=active&per_page=2", http.StatusTemporaryRedirect)
		case 3:
			w.Header().Set("Link", `</versions?page=2&state=active&per_page=2>; rel="prev"`)
			json.NewEncoder(w).Encode([]githubPackageVersion{version(5)})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	// No t.Parallel(): this test overrides the package-level endpoint URL.
	originalURL := packageVersionsURL
	packageVersionsURL = server.URL + "/versions?per_page=2&state=active"
	t.Cleanup(func() { packageVersionsURL = originalURL })
	_, err := PreviewUbuntuRetention(context.Background(), "fixture", RegistryOptions{DisableDockerCredentials: true}, "", time.Time{})
	if err == nil || !strings.Contains(err.Error(), "refusing HTTP 307 redirect") {
		t.Fatalf("want the production client to refuse the page-2 redirect, got %v", err)
	}
	var pages []int
	for len(requests) > 0 {
		pages = append(pages, <-requests)
	}
	if !slices.Equal(pages, []int{1, 2}) {
		t.Errorf("requested pages = %v, want [1 2]: a redirect-following client would have fetched page 3", pages)
	}
}

func TestUbuntuRetentionReferrerPaginationRefusesRedirects(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ref := digest.FromString(r.URL.RawQuery)
		switch r.URL.RawQuery {
		case "":
			w.Header().Set("Link", `<?last=a>; rel="next"`)
		case "last=a":
			http.Redirect(w, r, r.URL.Path+"?last=b", http.StatusTemporaryRedirect)
			return
		}
		w.Header().Set("Content-Type", ocispec.MediaTypeImageIndex)
		fmt.Fprintf(w, `{"schemaVersion":2,"manifests":[{"digest":%q,"mediaType":%q,"size":1}]}`, ref, ocispec.MediaTypeImageManifest)
	}))
	defer server.Close()
	repo, err := remote.NewRepository(strings.TrimPrefix(server.URL, "http://") + "/ubuntu-24")
	if err != nil {
		t.Fatal(err)
	}
	// The registry client follows redirects (blob downloads rely on that), so
	// the inventory reader itself must reject a redirected referrers page.
	repo.PlainHTTP, repo.Client = true, server.Client()
	if _, _, err := listInventoryReferrers(context.Background(), repo, digest.FromString("subject")); err == nil || !strings.Contains(err.Error(), "came from another URL") {
		t.Fatalf("redirected referrers page was accepted: %v", err)
	}
}

func TestUbuntuRetentionReferrerPaginationUsesOpaqueCursors(t *testing.T) {
	const cursor = "ref,with:punctuation/and+spaces"
	refs := []digest.Digest{digest.FromString("first"), digest.FromString("second")}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d := refs[0]
		switch r.URL.RawQuery {
		case "":
			w.Header().Set("Link", "<?last="+cursor+`>; rel="next"`)
		case "last=" + cursor:
			d = refs[1]
		default:
			t.Errorf("unexpected referrers continuation: %s", r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", ocispec.MediaTypeImageIndex)
		fmt.Fprintf(w, `{"schemaVersion":2,"manifests":[{"digest":%q,"mediaType":%q,"size":1}]}`, d, ocispec.MediaTypeImageManifest)
	}))
	defer server.Close()
	repo, err := remote.NewRepository(strings.TrimPrefix(server.URL, "http://") + "/ubuntu-24")
	if err != nil {
		t.Fatal(err)
	}
	repo.PlainHTTP, repo.Client = true, server.Client()
	got, supported, err := listInventoryReferrers(context.Background(), repo, digest.FromString("subject"))
	if err != nil || !supported || len(got) != 2 || got[0].Digest != refs[0] || got[1].Digest != refs[1] {
		t.Fatalf("referrers = %v, supported = %v, error = %v", got, supported, err)
	}
}

func TestUbuntuRetentionLinksIndicesAndReferrers(t *testing.T) {
	idx := ocispec.Descriptor{Digest: digest.FromString("idx"), MediaType: ocispec.MediaTypeImageIndex, Size: 1}
	tagIndex := ocispec.Descriptor{Digest: digest.FromString("tag index"), MediaType: ocispec.MediaTypeImageIndex, Size: 1}
	child := ocispec.Descriptor{Digest: digest.FromString("child"), MediaType: ocispec.MediaTypeImageManifest, Size: 1}
	ref := ocispec.Descriptor{Digest: digest.FromString("referrer"), MediaType: ocispec.MediaTypeImageManifest, Size: 1}
	nested := ocispec.Descriptor{Digest: digest.FromString("referrer of referrer"), MediaType: ocispec.MediaTypeImageManifest, Size: 1}
	for _, tc := range []struct {
		name        string
		supported   bool
		fallback    bool
		dropChild   bool
		dropNative  bool
		wrongTarget bool
		wantErr     bool
	}{
		{name: "native referrers", supported: true},
		{name: "native and tag fallback agree", supported: true, fallback: true},
		{name: "tag fallback", fallback: true},
		{name: "fallback without explicit index"},
		{name: "missing index child", dropChild: true, wantErr: true},
		{name: "incomplete native inventory", supported: true, dropNative: true, wantErr: true},
		{name: "fallback lists missing native referrer", supported: true, fallback: true, dropNative: true, wantErr: true},
		{name: "referrer lists wrong subject", supported: true, wrongTarget: true, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manifests := map[digest.Digest]inventoryManifest{
				idx.Digest:    {Descriptor: idx, Children: []ocispec.Descriptor{child}},
				child.Digest:  {Descriptor: child},
				ref.Digest:    {Descriptor: ref, Subject: &child},
				nested.Digest: {Descriptor: nested, Subject: &ref},
			}
			tags := map[string]digest.Digest{"kept": idx.Digest}
			if tc.fallback {
				manifests[tagIndex.Digest] = inventoryManifest{Descriptor: tagIndex, Children: []ocispec.Descriptor{ref}}
				tags["sha256-"+child.Digest.Encoded()] = tagIndex.Digest
			}
			if tc.dropChild {
				delete(manifests, child.Digest)
			}
			now := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
			inventory := make(ubuntuInventory)
			baseline := &UbuntuRetentionReport{Repository: PublishedUbuntuRepository, ObservedAt: now.Add(-UbuntuRetentionAge)}
			id := int64(0)
			for d := range manifests {
				id++
				v := UbuntuRetentionDecision{ID: id, Digest: d, CreatedAt: now.Add(-30 * 24 * time.Hour), Tags: []string{}}
				v.UpdatedAt = v.CreatedAt
				for tag, target := range tags {
					if target == d {
						v.Tags = append(v.Tags, tag)
					}
				}
				inventory[d] = &ubuntuInventoryVersion{UbuntuRetentionDecision: v}
				baseline.Versions = append(baseline.Versions, v)
			}
			err := inventory.linkManifests(manifests, tags, func(d digest.Digest) ([]ocispec.Descriptor, bool, error) {
				switch {
				case tc.wrongTarget && d == child.Digest:
					return []ocispec.Descriptor{nested}, true, nil
				case tc.supported && !tc.dropNative && d == child.Digest:
					return []ocispec.Descriptor{ref}, true, nil
				case tc.supported && d == ref.Digest:
					return []ocispec.Descriptor{nested}, true, nil
				default:
					return nil, tc.supported, nil
				}
			})
			if tc.wantErr != (err != nil) {
				t.Fatalf("linkManifests() error = %v, want error %v", err, tc.wantErr)
			}
			if tc.wantErr {
				if tc.dropNative && !strings.Contains(err.Error(), "missing from registry referrers inventory") {
					t.Errorf("want native completeness error, got %v", err)
				}
				return
			}
			if tc.fallback && !slices.Contains(inventory[tagIndex.Digest].related, child.Digest) {
				t.Error("fallback index must retain its subject")
			}
			for _, edge := range [][2]digest.Digest{{idx.Digest, child.Digest}, {child.Digest, ref.Digest}, {ref.Digest, nested.Digest}, {nested.Digest, ref.Digest}} {
				if !strings.Contains(fmt.Sprint(inventory[edge[0]].related), edge[1].String()) {
					t.Errorf("required edge %s -> %s is missing", edge[0], edge[1])
				}
			}
			if _, err := inventory.preview(now, baseline, baseline.ObservedAt); err != nil {
				t.Fatal(err)
			}
		})
	}
}
