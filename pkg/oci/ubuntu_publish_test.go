package oci

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/csautter/dev-alchemy/pkg/build"
	"github.com/opencontainers/go-digest"
)

func TestQualifiedUbuntuPublication(t *testing.T) {
	ctx := context.Background()
	dirs := build.GetDirectoriesInstance()
	old := *dirs
	t.Cleanup(func() { *dirs = old })
	dirs.CacheDir = t.TempDir()
	vm, err := ubuntuVM("server", "amd64")
	if err != nil {
		t.Fatal(err)
	}
	files, err := ArtifactFiles(vm)
	if err != nil {
		t.Fatal(err)
	}
	disk := files[0].Path
	if err := os.MkdirAll(filepath.Dir(disk), 0700); err != nil {
		t.Fatal(err)
	}

	f := newFixtureRegistry(t)
	registry := RegistryOptions{PlainHTTP: true, DisableDockerCredentials: true}
	const alias = "server-amd64-linux-build"
	const permanent = alias + "-ubuntu-24.04.5-r100"
	identity := UbuntuBuildIdentity{Revision: strings.Repeat("a", 40), RunID: 100, RunNumber: 40, Attempt: 1}
	artifactBytes := []byte("first qualified disk")
	q := ubuntuQualification{
		UbuntuBuildIdentity: identity, UbuntuGuest: UbuntuGuest{"24.04.5", "server", "amd64"},
		QualifiedAt: time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC), DiskDigest: digest.FromBytes(artifactBytes),
	}
	writeArtifact := func(q ubuntuQualification, diskBytes []byte) {
		t.Helper()
		if err := os.WriteFile(disk, diskBytes, 0600); err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(q)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(filepath.Dir(disk), UbuntuQualificationFile), body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	live := func(context.Context) error { return nil }
	publish := func(id UbuntuBuildIdentity, permanent bool, live func(context.Context) error) error {
		return publishQualifiedUbuntu(ctx, f.repository, id, "server", "amd64", permanent, registry, live)
	}
	expectError := func(err error, fragment string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), fragment) {
			t.Fatalf("want error %q, got %v", fragment, err)
		}
	}

	// Legacy manifest using the existing OCI format can hand over the alias.
	writeArtifact(q, []byte("legacy disk"))
	if _, err := Push(ctx, vm, f.repository+":"+alias, PushOptions{RegistryOptions: registry}); err != nil {
		t.Fatal(err)
	}
	legacy := f.tag(alias)
	writeArtifact(q, []byte("wrong disk"))
	expectError(publish(identity, true, live), "differs from qualification")
	writeArtifact(q, artifactBytes)
	for _, invalid := range []UbuntuBuildIdentity{
		{Revision: strings.Repeat("b", 40), RunID: 100, RunNumber: 40, Attempt: 1},
		{Revision: identity.Revision, RunID: 99, RunNumber: 40, Attempt: 1},
		{Revision: identity.Revision, RunID: 100, RunNumber: 40, Attempt: 2},
	} {
		expectError(publish(invalid, true, live), "does not match")
	}
	stale := func(context.Context) error { return errors.New("stale main") }
	expectError(publish(identity, true, stale), "stale main")
	f.failNextStage()
	expectError(publish(identity, true, live), "stage Ubuntu OCI artifact")
	if f.tag(alias) != legacy || f.tag(permanent) != "" {
		t.Fatal("artifact, stale main or staging failure changed public tags")
	}

	// Main can also move while uploading, even though no other publisher holds the lock.
	checks := 0
	expectError(publish(identity, true, func(context.Context) error {
		checks++
		if checks > 1 {
			return errors.New("main moved during staging")
		}
		return nil
	}), "main moved during staging")
	if f.tag(alias) != legacy || f.tag(permanent) != "" {
		t.Fatal("post-stage preflight failure changed public tags")
	}

	if err := publish(identity, true, live); err != nil {
		t.Fatal(err)
	}
	first := f.tag(alias)
	if first == legacy || first == "" || first != f.tag(permanent) {
		t.Fatalf("movable and permanent tags should resolve to the one staged manifest, got %s and %s", first, f.tag(permanent))
	}
	if err := publish(identity, true, live); err != nil {
		t.Fatalf("the same digest must be idempotent: %v", err)
	}
	if count := f.blobWrites(q.DiskDigest); count != 1 {
		t.Fatalf("expected one transfer of disk across both aliases, got %d", count)
	}

	rerun := q
	rerun.Attempt++
	writeArtifact(rerun, artifactBytes)
	expectError(publish(rerun.UbuntuBuildIdentity, true, live), "immutable version collision")
	rerun.Release = "24.04.6"
	writeArtifact(rerun, artifactBytes)
	expectError(publish(rerun.UbuntuBuildIdentity, true, live), "version revision already reserved")
	if f.tag(alias) != first || f.tag(permanent) != first {
		t.Fatal("a version collision changed a public tag")
	}

	newer := q
	newer.RunID++
	newer.RunNumber++
	newBytes := []byte("new qualified disk on same main SHA")
	newer.DiskDigest = digest.FromBytes(newBytes)
	writeArtifact(newer, newBytes)
	if err := publish(newer.UbuntuBuildIdentity, false, live); err != nil {
		t.Fatal(err)
	}
	second := f.tag(alias)
	if second == first || second == "" || f.tag(permanent) != first || f.tag(alias+"-ubuntu-24.04.5-r101") != "" {
		t.Fatal("ordinary publication should move only the movable tag")
	}
	writeArtifact(rerun, artifactBytes)
	expectError(publish(rerun.UbuntuBuildIdentity, false, live), "newer run")
	if f.tag(alias) != second {
		t.Fatal("older rerun moved the latest alias")
	}
	// Use a complete package inventory against the same registry. This fixture
	// has no native referrers endpoint, so it also exercises tag fallback.
	registryRef, err := parsePullReference(f.repository + ":" + permanent)
	if err != nil {
		t.Fatal(err)
	}
	remoteRepo, err := newRepository(registryRef, registry)
	if err != nil {
		t.Fatal(err)
	}
	inventory := ubuntuInventory{
		legacy: {}, first: {}, second: {},
	}
	tags := map[string]digest.Digest{alias: second, permanent: first}
	if err := inventory.readRegistry(ctx, remoteRepo, tags); err != nil {
		t.Fatalf("corroborating published manifests and tags: %v", err)
	}
	for d, v := range inventory {
		if v.Variant != "server-amd64" {
			t.Errorf("manifest %s inventory variant = %q", d, v.Variant)
		}
	}
	tags[alias] = first
	if err := inventory.readRegistry(ctx, remoteRepo, tags); err == nil {
		t.Fatal("accepted a disagreement between the version listing and current OCI tags")
	}

	if err := os.Remove(disk); err != nil {
		t.Fatal(err)
	}
	if _, err := Pull(ctx, vm, f.repository+":"+permanent, PullOptions{RegistryOptions: registry}); err != nil {
		t.Fatalf("permanent build must remain pullable after the alias moves: %v", err)
	}
	got, err := os.ReadFile(disk)
	if err != nil || string(got) != string(artifactBytes) {
		t.Fatalf("pulled disk = %q, %v", got, err)
	}
	if cli := os.Getenv("SAILWRIGHT_TEST_CLI"); cli != "" {
		cliRoot := t.TempDir()
		cmd := exec.CommandContext(ctx, cli, "pull", f.repository+":"+permanent, "--os", "ubuntu", "--type", "server",
			"--arch", "amd64", "--host-os", "linux", "--engine", "qemu", "--plain-http", "--no-docker-credentials")
		cmd.Env = append(os.Environ(), "DEV_ALCHEMY_APP_DATA_DIR="+cliRoot, "DEV_ALCHEMY_CACHE_DIR="+filepath.Join(cliRoot, "cache"))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("sailwright pull failed: %v\n%s", err, out)
		}
		got, err := os.ReadFile(filepath.Join(cliRoot, "cache", filepath.FromSlash(files[0].Name)))
		if err != nil || string(got) != string(artifactBytes) {
			t.Fatalf("CLI pulled disk = %q, %v", got, err)
		}
	}
}

type fixtureRegistry struct {
	mu         sync.Mutex
	repository string
	tags       map[string]digest.Digest
	manifests  map[digest.Digest][]byte
	media      map[digest.Digest]string
	blobs      map[digest.Digest][]byte
	writes     map[digest.Digest]int
	failStage  bool
}

func newFixtureRegistry(t *testing.T) *fixtureRegistry {
	f := &fixtureRegistry{
		tags: make(map[string]digest.Digest), manifests: make(map[digest.Digest][]byte),
		media: make(map[digest.Digest]string), blobs: make(map[digest.Digest][]byte), writes: make(map[digest.Digest]int),
	}
	server := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(server.Close)
	f.repository = strings.TrimPrefix(server.URL, "http://") + "/test/ubuntu-24"
	return f
}

func (f *fixtureRegistry) tag(tag string) digest.Digest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tags[tag]
}

func (f *fixtureRegistry) blobWrites(d digest.Digest) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.writes[d]
}

func (f *fixtureRegistry) failNextStage() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failStage = true
}

func (f *fixtureRegistry) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	const path = "/v2/test/ubuntu-24/"
	ref := strings.TrimPrefix(r.URL.Path, path)
	switch {
	case ref == "tags/list":
		tags := []string{}
		for tag := range f.tags {
			tags = append(tags, tag)
		}
		sort.Strings(tags)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"name": "test/ubuntu-24", "tags": tags})
	case ref == "blobs/uploads/" && r.Method == http.MethodPost:
		w.Header().Set("Location", path+"blobs/uploads/session")
		w.WriteHeader(http.StatusAccepted)
	case ref == "blobs/uploads/session" && r.Method == http.MethodPut:
		data, err := io.ReadAll(r.Body)
		d := digest.FromBytes(data)
		if err != nil || r.URL.Query().Get("digest") != d.String() {
			http.Error(w, "bad blob", http.StatusBadRequest)
			return
		}
		f.blobs[d] = data
		f.writes[d]++
		w.Header().Set("Docker-Content-Digest", d.String())
		w.WriteHeader(http.StatusCreated)
	case strings.HasPrefix(ref, "manifests/"):
		name := strings.TrimPrefix(ref, "manifests/")
		if r.Method == http.MethodPut {
			if f.failStage && strings.HasPrefix(name, "sha256:") {
				f.failStage = false
				http.Error(w, "staging failed", http.StatusBadRequest)
				return
			}
			data, err := io.ReadAll(r.Body)
			d := digest.FromBytes(data)
			if err != nil || (strings.HasPrefix(name, "sha256:") && name != d.String()) {
				http.Error(w, "bad manifest", http.StatusBadRequest)
				return
			}
			if name != d.String() {
				f.tags[name] = d
			}
			f.manifests[d], f.media[d] = data, r.Header.Get("Content-Type")
			w.Header().Set("Docker-Content-Digest", d.String())
			w.WriteHeader(http.StatusCreated)
			return
		}
		d := digest.Digest(name)
		if tagged := f.tags[name]; tagged != "" {
			d = tagged
		}
		f.serveContent(w, d, f.media[d], f.manifests[d])
	case strings.HasPrefix(ref, "blobs/"):
		d := digest.Digest(strings.TrimPrefix(ref, "blobs/"))
		f.serveContent(w, d, "application/octet-stream", f.blobs[d])
	default:
		http.NotFound(w, r)
	}
}

func (f *fixtureRegistry) serveContent(w http.ResponseWriter, d digest.Digest, media string, data []byte) {
	if data == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", media)
	w.Header().Set("Content-Length", fmt.Sprint(len(data)))
	w.Header().Set("Docker-Content-Digest", d.String())
	w.Write(data)
}

func TestCheckStandaloneQCOW2(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img is required for the local disk fixture")
	}
	dir := t.TempDir()
	makeDisk := func(name string, args ...string) string {
		t.Helper()
		disk := filepath.Join(dir, name)
		cmd := exec.Command("qemu-img", append(append([]string{"create", "-f", "qcow2"}, args...), disk, "1M")...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return disk
	}
	ctx := context.Background()
	base := makeDisk("base.qcow2")
	if err := checkStandaloneQCOW2(ctx, base); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		makeDisk("backed.qcow2", "-F", "qcow2", "-b", base),
		makeDisk("external.qcow2", "-o", "data_file="+filepath.Join(dir, "external.raw")),
	} {
		if err := checkStandaloneQCOW2(ctx, path); err == nil {
			t.Errorf("accepted non-standalone QCOW2 %s", path)
		}
	}
	if err := os.Truncate(base, 12); err != nil {
		t.Fatal(err)
	}
	if err := checkStandaloneQCOW2(ctx, base); err == nil {
		t.Fatal("accepted a truncated QCOW2")
	}
}
