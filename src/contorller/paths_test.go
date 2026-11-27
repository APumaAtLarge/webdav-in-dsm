package contorller

import (
	"errors"
	"io/ioutil"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// sandbox gives a test an allowed root, data, inside a directory that also
// holds outside, which is not allowed.
func sandbox(t *testing.T) (data, outside string, cleanup func()) {
	t.Helper()
	dir, err := ioutil.TempDir("", "link-api-paths-")
	if err != nil {
		t.Fatal(err)
	}
	data = filepath.Join(dir, "data")
	outside = filepath.Join(dir, "outside")
	for _, d := range []string{data, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	previousRoots := allowedRoots
	allowedRoots = []string{data}
	return data, outside, func() {
		allowedRoots = previousRoots
		os.RemoveAll(dir)
	}
}

func writeTestFile(t *testing.T, path string) {
	t.Helper()
	if err := ioutil.WriteFile(path, []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRootsFromListDefaultsToData(t *testing.T) {
	if got := rootsFromList(""); len(got) != 1 || got[0] != "/var/www/data" {
		t.Fatalf("rootsFromList(\"\") = %v", got)
	}
	got := rootsFromList("/var/www/data/:/var/www/source")
	if len(got) != 2 || got[0] != "/var/www/data" || got[1] != "/var/www/source" {
		t.Fatalf("rootsFromList() = %v", got)
	}
}

func TestLinksRejectSourceOutsideRoots(t *testing.T) {
	data, outside, cleanup := sandbox(t)
	defer cleanup()
	secret := filepath.Join(outside, "secret")
	writeTestFile(t, secret)

	for name, create := range map[string]func(string, string, string) (string, string, error){
		"symlink":  CreateNginxSymlink,
		"hardlink": CreateNginxHardlink,
	} {
		_, _, err := create(secret, filepath.Join(data, "dist"), "")
		if !errors.Is(err, errPathNotAllowed) {
			t.Fatalf("%s error = %v, want errPathNotAllowed", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(data, "dist")); !os.IsNotExist(err) {
		t.Fatalf("dist was created for a refused request: %v", err)
	}
}

func TestLinksRejectDistOutsideRoots(t *testing.T) {
	data, outside, cleanup := sandbox(t)
	defer cleanup()
	src := filepath.Join(data, "source")
	writeTestFile(t, src)

	for _, dist := range []string{
		filepath.Join(outside, "new"),
		filepath.Join(data, "..", "outside", "new"),
	} {
		_, _, err := CreateNginxSymlink(src, dist, "")
		if !errors.Is(err, errPathNotAllowed) {
			t.Fatalf("dist %s error = %v, want errPathNotAllowed", dist, err)
		}
	}
	if _, err := os.Stat(filepath.Join(outside, "new")); !os.IsNotExist(err) {
		t.Fatalf("directory created outside the roots: %v", err)
	}
}

func TestLinksRejectEscapeThroughExistingSymlink(t *testing.T) {
	data, outside, cleanup := sandbox(t)
	defer cleanup()
	src := filepath.Join(data, "source")
	writeTestFile(t, src)
	secret := filepath.Join(outside, "secret")
	writeTestFile(t, secret)
	// A link inside the tree that leads out of it.
	if err := os.Symlink(outside, filepath.Join(data, "door")); err != nil {
		t.Fatal(err)
	}

	_, _, err := CreateNginxSymlink(src, filepath.Join(data, "door", "new"), "")
	if !errors.Is(err, errPathNotAllowed) {
		t.Fatalf("dist through link error = %v, want errPathNotAllowed", err)
	}
	_, _, err = CreateNginxSymlink(filepath.Join(data, "door", "secret"), filepath.Join(data, "dist"), "")
	if !errors.Is(err, errPathNotAllowed) {
		t.Fatalf("src through link error = %v, want errPathNotAllowed", err)
	}
}

func TestLinksAcceptSymlinkWithinRoots(t *testing.T) {
	data, _, cleanup := sandbox(t)
	defer cleanup()
	writeTestFile(t, filepath.Join(data, "source"))
	if err := os.Symlink(filepath.Join(data, "source"), filepath.Join(data, "alias")); err != nil {
		t.Fatal(err)
	}

	if _, _, err := CreateNginxSymlink(filepath.Join(data, "alias"), filepath.Join(data, "dist"), ""); err != nil {
		t.Fatalf("CreateNginxSymlink() error = %v", err)
	}
}

func TestNewDistDirectoriesTakeTheParentsPermissions(t *testing.T) {
	data, _, cleanup := sandbox(t)
	defer cleanup()
	src := filepath.Join(data, "source")
	writeTestFile(t, src)
	// What the container's entrypoint leaves: everything 0777.
	if err := os.Chmod(data, 0o777); err != nil {
		t.Fatal(err)
	}

	dist := filepath.Join(data, "thumb", "a", "b")
	if _, _, err := CreateNginxHardlink(src, dist, "cover.jpg"); err != nil {
		t.Fatalf("CreateNginxHardlink() error = %v", err)
	}
	for _, dir := range []string{
		filepath.Join(data, "thumb"),
		filepath.Join(data, "thumb", "a"),
		dist,
	} {
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o777 {
			t.Fatalf("%s mode = %v, want 0777 like its parent", dir, info.Mode().Perm())
		}
	}
}

func TestExistingDistKeepsItsPermissions(t *testing.T) {
	data, _, cleanup := sandbox(t)
	defer cleanup()
	src := filepath.Join(data, "source")
	writeTestFile(t, src)
	dist := filepath.Join(data, "dist")
	if err := os.Mkdir(dist, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(data, 0o777); err != nil {
		t.Fatal(err)
	}

	if _, _, err := CreateNginxSymlink(src, dist, ""); err != nil {
		t.Fatalf("CreateNginxSymlink() error = %v", err)
	}
	info, err := os.Stat(dist)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o750 {
		t.Fatalf("existing dist mode = %v, want it left at 0750", info.Mode().Perm())
	}
}

func TestNewDistDirectoriesTakeTheParentsOwnerAsRoot(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("only root can hand directories to another user")
	}
	data, _, cleanup := sandbox(t)
	defer cleanup()
	src := filepath.Join(data, "source")
	writeTestFile(t, src)
	// davuser's uid and gid in the image.
	if err := os.Chown(data, 1111, 100); err != nil {
		t.Fatal(err)
	}

	dist := filepath.Join(data, "thumb", "a")
	if _, _, err := CreateNginxHardlink(src, dist, "cover.jpg"); err != nil {
		t.Fatalf("CreateNginxHardlink() error = %v", err)
	}
	for _, dir := range []string{filepath.Join(data, "thumb"), dist} {
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		stat := info.Sys().(*syscall.Stat_t)
		if stat.Uid != 1111 || stat.Gid != 100 {
			t.Fatalf("%s owner = %d:%d, want 1111:100", dir, stat.Uid, stat.Gid)
		}
	}
}

func TestHandlersAnswerForbiddenOutsideRoots(t *testing.T) {
	data, outside, cleanup := sandbox(t)
	defer cleanup()
	secret := filepath.Join(outside, "secret")
	writeTestFile(t, secret)

	for _, endpoint := range []string{"/symlink", "/hardlink"} {
		body := `{"src":"` + secret + `","dist":"` + filepath.Join(data, "dist") + `"}`
		request := httptest.NewRequest(http.MethodPost, endpoint, strings.NewReader(body))
		response := httptest.NewRecorder()
		NewMux().ServeHTTP(response, request)
		if response.Code != http.StatusForbidden {
			t.Fatalf("%s status = %d, want 403: %s", endpoint, response.Code, response.Body.String())
		}
	}
}
