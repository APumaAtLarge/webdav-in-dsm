package contorller

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"testing"
	"time"
)

func TestRandomFilesSamplesWithoutReplacement(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "alice", "random")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	const total = 400
	valid := make(map[string]bool, total)
	for i := 0; i < total; i++ {
		name := fmt.Sprintf("%03d.txt", i)
		writeTestFile(t, filepath.Join(dir, name))
		valid["/alice/random/"+name] = true
	}

	mux := newMux(root)
	for i := 0; i < 8; i++ {
		t.Run(fmt.Sprintf("request-%d", i), func(t *testing.T) {
			t.Parallel()
			result := getRandomFiles(t, mux, "/alice/random")
			if result.Total != total || len(result.Files) != 300 {
				t.Fatalf("got %d files out of %d, want 300 out of %d", len(result.Files), result.Total, total)
			}
			seen := make(map[string]bool, len(result.Files))
			for _, file := range result.Files {
				if !valid[file] || seen[file] {
					t.Errorf("unexpected or repeated file %q", file)
				}
				seen[file] = true
			}
		})
	}
}

func TestSampleRandomFilesSpreadsAcrossNestedFolders(t *testing.T) {
	files := []string{"root.txt", "large/branch.txt", "small/subfolder/only.txt"}
	for i := 0; i < 1_000; i++ {
		files = append(files, fmt.Sprintf("large/sub%d/%d.txt", i%2, i))
	}
	for i := 0; i < 200; i++ {
		files = append(files, fmt.Sprintf("medium/%d.txt", i))
	}

	sample := sampleRandomFiles(groupRandomFiles(files))
	if len(sample) != randomFileLimit {
		t.Fatalf("got %d files, want %d", len(sample), randomFileLimit)
	}
	want := map[string]int{".": 1, "large": 1, "small/subfolder": 1, "large/sub0": 99, "large/sub1": 99, "medium": 99}
	counts := make(map[string]int)
	for i, file := range sample {
		folder := path.Dir(file)
		counts[folder]++
		if i < len(want) && counts[folder] > 1 {
			t.Errorf("first round repeats folder %q", folder)
		}
	}
	for folder, count := range want {
		if counts[folder] != count {
			t.Errorf("folder %q has %d results, want %d", folder, counts[folder], count)
		}
	}
}

func TestSampleRandomFilesPicksDistinctFoldersAboveLimit(t *testing.T) {
	var files []string
	for i := 0; i < randomFileLimit+10; i++ {
		files = append(files, fmt.Sprintf("shared/%d/nested/a.txt", i), fmt.Sprintf("shared/%d/nested/b.txt", i))
	}
	sample := sampleRandomFiles(groupRandomFiles(files))
	folders := make(map[string]bool)
	for _, file := range sample {
		folders[path.Dir(file)] = true
	}
	if len(sample) != randomFileLimit || len(folders) != randomFileLimit {
		t.Fatalf("got %d files from %d folders, want %d distinct folders", len(sample), len(folders), randomFileLimit)
	}
}

func TestRandomFilesUsesPerUserCacheUntilExpiry(t *testing.T) {
	root := t.TempDir()
	for _, username := range []string{"alice", "bob"} {
		if err := os.MkdirAll(filepath.Join(root, username, "random"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cache := newRandomFileCache(root)
	endpoint := http.HandlerFunc(cache.serveHTTP)
	if result := getRandomFiles(t, endpoint, "/alice/random"); result.Total != 0 || result.Files == nil || len(result.Files) != 0 {
		t.Fatalf("empty directory returned %+v, want an empty JSON array", result)
	}
	writeTestFile(t, filepath.Join(root, "alice", "random", "alice.txt"))
	writeTestFile(t, filepath.Join(root, "bob", "random", "bob.txt"))
	if result := getRandomFiles(t, endpoint, "/alice/random"); result.Total != 0 {
		t.Fatalf("cache hit returned %+v, want the original empty snapshot", result)
	}
	if result := getRandomFiles(t, endpoint, "/bob/random"); result.Total != 1 || len(result.Files) != 1 || result.Files[0] != "/bob/random/bob.txt" {
		t.Fatalf("Bob's request returned %+v", result)
	}
	cache.lists["alice"].expiresAt = time.Now().Add(-time.Second)
	if result := getRandomFiles(t, endpoint, "/alice/random"); result.Total != 1 || len(result.Files) != 1 || result.Files[0] != "/alice/random/alice.txt" {
		t.Fatalf("expired cache returned %+v, want the new file", result)
	}
}

func TestRandomFilesDescendsAndEscapesPaths(t *testing.T) {
	root, outside, cleanup := sandbox(t)
	defer cleanup()
	dir := filepath.Join(root, "alice", "random")
	if err := os.MkdirAll(filepath.Join(dir, "nested dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(dir, "nested dir", "图 #?%.txt"))
	writeTestFile(t, filepath.Join(root, "source.txt"))
	writeTestFile(t, filepath.Join(outside, "private.txt"))
	links := map[string]string{
		filepath.Join(dir, "allowed.txt"):  filepath.Join(root, "source.txt"),
		filepath.Join(dir, "outside.txt"):  filepath.Join(outside, "private.txt"),
		filepath.Join(dir, "linked-dir"):   outside,
		filepath.Join(dir, "missing.txt"):  filepath.Join(root, "missing.txt"),
		filepath.Join(root, "linked-user"): filepath.Join(root, "alice"),
	}
	for link, target := range links {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}

	mux := newMux(root)
	result := getRandomFiles(t, mux, "/alice/random")
	want := map[string]bool{
		"/alice/random/allowed.txt":                            true,
		"/alice/random/nested%20dir/%E5%9B%BE%20%23%3F%25.txt": true,
	}
	if result.Total != len(want) || len(result.Files) != len(want) {
		t.Fatalf("got %+v, want only %v", result, want)
	}
	for _, file := range result.Files {
		if !want[file] {
			t.Errorf("unexpected file %q", file)
		}
		delete(want, file)
	}
	for _, path := range []string{"/unknown/random", "/linked-user/random", "/alice/random/extra", "/alice%2Fnested/random"} {
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusNotFound {
			t.Errorf("GET %s got %d, want 404", path, response.Code)
		}
	}
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/alice/random", nil))
	if response.Code != http.StatusMethodNotAllowed || response.Header().Get("Allow") != http.MethodGet {
		t.Errorf("POST /alice/random got %d with Allow %q", response.Code, response.Header().Get("Allow"))
	}
}

func getRandomFiles(t *testing.T, handler http.Handler, path string) randomFilesResponse {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s got %d: %s", path, response.Code, response.Body.String())
	}
	if response.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("GET %s missing Cache-Control: no-store", path)
	}
	var result randomFilesResponse
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	return result
}
