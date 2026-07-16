package terminal

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// errEscape is returned when a requested path would resolve outside the
// allowlisted base directory.
var errEscape = errors.New("path escapes base directory")

// resolve joins a browser-supplied relative path onto base and confirms the
// result stays inside base. filepath.Join cleans any ".." segments, so the
// post-clean Rel check catches every traversal attempt (e.g. "../etc").
//
// ponytail: no symlink resolution — base is an owner-chosen allowlist, so a
// symlink under it that points elsewhere is the owner's own doing. Add
// filepath.EvalSymlinks here if base ever holds untrusted links.
func resolve(base, rel string) (string, error) {
	base = filepath.Clean(base)
	target := filepath.Join(base, filepath.FromSlash(rel))
	rp, err := filepath.Rel(base, target)
	if err != nil || rp == ".." || strings.HasPrefix(rp, ".."+string(os.PathSeparator)) {
		return "", errEscape
	}
	return target, nil
}

// launchDir resolves the working directory for a spawned session. An absolute
// path is accepted verbatim (anywhere on the machine): the interactive shell is
// already unconfined and the caller is the authenticated owner, so a session the
// owner cd'd into and launched Claude from must be reachable. A relative path is
// still confined under base (the folder-browser path).
func launchDir(base, dir string) (string, error) {
	if filepath.IsAbs(dir) {
		return filepath.Clean(dir), nil
	}
	return resolve(base, dir)
}

// listDirs returns the immediate subdirectory names of base/rel (sorted),
// confined to base. rel is a forward-slash relative path ("" = base itself).
func listDirs(base, rel string) ([]string, error) {
	target, err := resolve(base, rel)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(target)
	if err != nil {
		return nil, err
	}
	dirs := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			dirs = append(dirs, e.Name())
		}
	}
	sort.Strings(dirs)
	return dirs, nil
}
