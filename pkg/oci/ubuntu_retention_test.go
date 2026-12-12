package oci

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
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
				if r.URL.Query().Get("page") == "2" {
					w.WriteHeader(tc.secondCode)
					if tc.secondCode == 200 {
						json.NewEncoder(w).Encode([]githubPackageVersion{tc.second})
					}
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
		{name: "tag fallback", fallback: true},
		{name: "fallback without explicit index"},
		{name: "missing index child", dropChild: true, wantErr: true},
		{name: "incomplete native inventory", supported: true, dropNative: true, wantErr: true},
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
				return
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
