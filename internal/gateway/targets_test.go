package gateway

import (
	"errors"
	"testing"
)

func TestTargetCatalogKeepsLastSuccessfulListing(t *testing.T) {
	catalog := NewTargetCatalog()
	failure := errors.New("listing failed")
	catalog.Set("start", nil, failure)
	if targets := catalog.Targets("start"); len(targets) != 0 || catalog.Errors()["start"] != failure.Error() {
		t.Fatalf("first failure yielded %v and errors %v", targets, catalog.Errors())
	}

	catalog.Set("start", []Target{{Name: "existing"}}, nil)
	if len(catalog.Errors()) != 0 {
		t.Fatalf("first successful listing left errors %v", catalog.Errors())
	}
	catalog.Set("start", []Target{{Name: "partial"}}, failure)
	if targets := catalog.Targets("start"); len(targets) != 1 || targets[0].Name != "existing" || catalog.Errors()["start"] != failure.Error() {
		t.Fatalf("failed refresh yielded %v and errors %v", targets, catalog.Errors())
	}
	catalog.Set("start", nil, nil)
	if targets := catalog.Targets("start"); len(targets) != 0 || len(catalog.Errors()) != 0 {
		t.Fatalf("successful empty refresh yielded %v and errors %v", targets, catalog.Errors())
	}
}

func TestTargetCatalogDropsOutOfOrderResults(t *testing.T) {
	catalog := NewTargetCatalog()
	older, newer := catalog.beginRefresh(), catalog.beginRefresh()
	catalog.setRefresh(newer, "start", []Target{{Name: "newer"}}, nil)
	catalog.setRefresh(older, "start", []Target{{Name: "older"}}, nil)
	catalog.setRefresh(older, "start", nil, errors.New("stale failure"))
	catalog.setRefresh(older, "stop", []Target{{Name: "older"}}, nil)
	if targets := catalog.Targets("start"); len(targets) != 1 || targets[0].Name != "newer" || len(catalog.Errors()) != 0 {
		t.Fatalf("stale results replaced newer data: %v and errors %v", targets, catalog.Errors())
	}
	if targets := catalog.Targets("stop"); len(targets) != 1 || targets[0].Name != "older" {
		t.Fatalf("refresh should be tracked independently for each command, got %v", targets)
	}

	older, newer = catalog.beginRefresh(), catalog.beginRefresh()
	catalog.setRefresh(newer, "start", nil, errors.New("newer failure"))
	catalog.setRefresh(older, "start", []Target{{Name: "stale success"}}, nil)
	if targets := catalog.Targets("start"); len(targets) != 1 || targets[0].Name != "newer" || catalog.Errors()["start"] != "newer failure" {
		t.Fatalf("stale success replaced newer failure: %v and errors %v", targets, catalog.Errors())
	}
}
