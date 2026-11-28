package contorller

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const webDAVDataRoot = "/var/www/data"

// errPathNotAllowed marks a src or dist outside every allowed root. The
// handlers answer it with 403.
var errPathNotAllowed = errors.New("path is outside the allowed roots")

// allowedRoots are the directories that links may point into and be created
// in: LINK_ROOTS, separated by colons, or /var/www/data. The API runs as root,
// so without them any authenticated client could link /etc/nginx/.htpasswd
// into the served tree, or create directories anywhere.
var allowedRoots = rootsFromList(os.Getenv("LINK_ROOTS"))

func rootsFromList(list string) []string {
	var roots []string
	for _, root := range filepath.SplitList(list) {
		if strings.TrimSpace(root) == "" {
			continue
		}
		roots = append(roots, filepath.Clean(root))
	}
	if len(roots) == 0 {
		roots = []string{webDAVDataRoot}
	}
	return roots
}

// resolveExisting resolves the symlinks in path, which need not exist: the
// part that does not exist yet is kept as it is. Returns the deepest existing
// directory of path too.
func resolveExisting(path string) (resolved string, existing string, err error) {
	existing = path
	var missing []string
	for {
		if _, err := os.Lstat(existing); err == nil {
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", "", err
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			break
		}
		missing = append([]string{filepath.Base(existing)}, missing...)
		existing = parent
	}
	real, err := filepath.EvalSymlinks(existing)
	if err != nil {
		return "", "", err
	}
	return filepath.Join(append([]string{real}, missing...)...), existing, nil
}

// checkAllowed fails unless path, with its symlinks resolved, lies in one of
// [allowedRoots]. Resolving first stops a link already in the tree, say one
// to /etc, from carrying a request out of it.
func checkAllowed(path string) error {
	resolved, _, err := resolveExisting(path)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", path, err)
	}
	for _, root := range allowedRoots {
		realRoot, err := filepath.EvalSymlinks(root)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(realRoot, resolved)
		if err != nil {
			continue
		}
		if rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
			return nil
		}
	}
	return fmt.Errorf("%w: %s", errPathNotAllowed, path)
}

// mkdirAllLikeParent creates dir and its missing parents. Each new directory
// takes the permissions of the deepest one that already existed, and, when
// the API runs as root, its owner too.
//
// The API runs as root while nginx serves and writes as davuser, so plain
// MkdirAll would leave root-owned 0755 directories that WebDAV can no longer
// delete from, move into or upload to.
func mkdirAllLikeParent(dir string) error {
	_, existing, err := resolveExisting(dir)
	if err != nil {
		return err
	}
	if existing == dir {
		info, err := os.Stat(dir)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("not a directory: %s", dir)
		}
		return nil
	}
	parent, err := os.Stat(existing)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}

	rel, err := filepath.Rel(existing, dir)
	if err != nil {
		return err
	}
	stat, hasOwner := parent.Sys().(*syscall.Stat_t)
	current := existing
	for _, segment := range strings.Split(rel, string(filepath.Separator)) {
		current = filepath.Join(current, segment)
		// MkdirAll's mode is cut down by the umask; Chmod is not.
		if err := os.Chmod(current, parent.Mode().Perm()); err != nil {
			return err
		}
		if hasOwner && os.Geteuid() == 0 {
			if err := os.Chown(current, int(stat.Uid), int(stat.Gid)); err != nil {
				return err
			}
		}
	}
	return nil
}
