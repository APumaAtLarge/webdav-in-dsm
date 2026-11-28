package contorller

import (
	"context"
	"errors"
	"io"
	"log"
	"math/rand"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	randomFileLimit = 300
	randomFileTTL   = 5 * time.Minute
)

type randomFileCache struct {
	dataRoot  string
	mu        sync.Mutex
	lists     map[string]*randomFileList
	nextSweep time.Time
}

type randomFileList struct {
	ready     chan struct{}
	files     []string
	err       error
	expiresAt time.Time // Zero while the scan is in progress.
}

type randomFilesResponse struct {
	Files []string `json:"files"`
	Total int      `json:"total"`
}

func newRandomFileCache(dataRoot string) *randomFileCache {
	return &randomFileCache{dataRoot: dataRoot, lists: make(map[string]*randomFileList)}
}

func (cache *randomFileCache) serveHTTP(w http.ResponseWriter, r *http.Request) {
	username, suffix, found := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if !found || suffix != "random" || !isSafeLinkName(username) || strings.ContainsRune(username, 0) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	files, err := cache.files(r.Context(), username)
	if r.Context().Err() != nil {
		return
	}
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeError(w, http.StatusNotFound, "random directory not found")
			return
		}
		log.Printf("scan random files for %q: %v", username, err)
		writeError(w, http.StatusInternalServerError, "could not list random files")
		return
	}

	sample := sampleRandomFiles(files)
	prefix := "/" + username + "/random/"
	if username == "api" || username == "link-api" {
		// Nginx reserves these prefixes. Its /api/ alias also serves files.
		prefix = "/api" + prefix
	}
	for i, file := range sample {
		fileURL := url.URL{Path: prefix + file}
		sample[i] = fileURL.EscapedPath()
	}
	writeJSON(w, http.StatusOK, randomFilesResponse{Files: sample, Total: len(files)})
}

func (cache *randomFileCache) files(ctx context.Context, username string) ([]string, error) {
	cache.mu.Lock()
	now := time.Now()
	if !now.Before(cache.nextSweep) {
		for user, list := range cache.lists {
			if !list.expiresAt.IsZero() && !now.Before(list.expiresAt) {
				delete(cache.lists, user)
			}
		}
		cache.nextSweep = now.Add(randomFileTTL)
	}
	if list := cache.lists[username]; list != nil && (list.expiresAt.IsZero() || now.Before(list.expiresAt)) {
		cache.mu.Unlock()
		select {
		case <-list.ready:
			return list.files, list.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	list := &randomFileList{ready: make(chan struct{})}
	cache.lists[username] = list
	cache.mu.Unlock()

	list.files, list.err = scanRandomFiles(cache.dataRoot, username)
	cache.mu.Lock()
	if list.err != nil {
		delete(cache.lists, username)
	} else {
		list.expiresAt = time.Now().Add(randomFileTTL)
	}
	close(list.ready)
	cache.mu.Unlock()
	return list.files, list.err
}

func scanRandomFiles(dataRoot, username string) ([]string, error) {
	root, err := os.Open(dataRoot)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	user, err := openRandomSubdir(root, username)
	if err != nil {
		return nil, err
	}
	defer user.Close()
	dir, err := openRandomSubdir(user, "random")
	if err != nil {
		return nil, err
	}
	defer dir.Close()

	var files []string
	err = collectRandomFiles(dir, "", &files)
	return files, err
}

func openRandomSubdir(parent *os.File, name string) (*os.File, error) {
	// Open relative to the scanned directory without following directory links.
	fd, err := syscall.Openat(int(parent.Fd()), name, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if errors.Is(err, syscall.ENOTDIR) {
		return nil, os.ErrNotExist
	}
	path := filepath.Join(parent.Name(), name)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(fd), path), nil
}

func collectRandomFiles(dir *os.File, prefix string, files *[]string) error {
	for {
		entries, readErr := dir.ReadDir(256)
		for _, entry := range entries {
			rel := prefix + entry.Name()
			if entry.IsDir() {
				child, err := openRandomSubdir(dir, entry.Name())
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				if err != nil {
					return err
				}
				err = collectRandomFiles(child, rel+"/", files)
				child.Close()
				if err != nil {
					return err
				}
			} else if entry.Type().IsRegular() || randomFileSymlink(dir, entry) {
				*files = append(*files, rel)
			}
		}
		if readErr == io.EOF {
			return nil
		}
		if readErr != nil {
			return readErr
		}
	}
}

func randomFileSymlink(dir *os.File, entry os.DirEntry) bool {
	if entry.Type()&os.ModeSymlink == 0 {
		return false
	}
	path := filepath.Join(dir.Name(), entry.Name())
	if checkAllowed(path) != nil {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func sampleRandomFiles(files []string) []string {
	count := len(files)
	if count > randomFileLimit {
		count = randomFileLimit
	}
	sample := make([]string, count)
	// A partial Fisher–Yates shuffle stores only the swapped positions.
	swaps := make(map[int]int, count)
	for i := range sample {
		last := len(files) - 1 - i
		pick := rand.Intn(last + 1)
		index, ok := swaps[pick]
		if !ok {
			index = pick
		}
		sample[i] = files[index]
		tail, ok := swaps[last]
		if !ok {
			tail = last
		}
		swaps[pick] = tail
	}
	return sample
}
