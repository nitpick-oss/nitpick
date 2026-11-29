package main

import (
	"context"
	"fmt"
	"path"
	"sort"
	"strings"
	"sync"

	"github.com/nitpick-oss/nitpick/internal/vcs"
)

// Bounds on what a search reads. A search has to read file contents, since the forge
// cannot search a pull request's head, so it reads a few files of the same language
// as the finding and no more.
const (
	searchFiles     = 60
	searchFileBytes = 64 << 10
)

// forgeRepo is the agent's read-only view of the pull request's head, read through the
// forge. The Action's checkout is the base branch, so the working tree is not the code
// under review.
type forgeRepo struct {
	gh    autofixForge
	ref   vcs.Ref
	paths []string
	// ext is the extension of the file the finding names. A search reads files of the
	// same kind, nearest the finding first.
	ext, near string

	mu    sync.Mutex
	cache map[string]string
}

// newForgeRepo lists the head revision. It fails when the listing is truncated or cannot
// be read, so the caller can say why no agent ran.
func newForgeRepo(ctx context.Context, gh autofixForge, ref vcs.Ref, findingPath string) (*forgeRepo, error) {
	paths, err := gh.TreePaths(ctx, ref)
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)
	return &forgeRepo{gh: gh, ref: ref, paths: paths, ext: path.Ext(findingPath), near: path.Dir(findingPath), cache: map[string]string{}}, nil
}

func (r *forgeRepo) Read(ctx context.Context, p string) (string, error) {
	r.mu.Lock()
	c, ok := r.cache[p]
	r.mu.Unlock()
	if ok {
		return c, nil
	}
	b, err := r.gh.FileContent(ctx, r.ref, p)
	if err != nil {
		return "", err
	}
	r.mu.Lock()
	r.cache[p] = string(b)
	r.mu.Unlock()
	return string(b), nil
}

// List returns the files and directories directly under dir.
func (r *forgeRepo) List(_ context.Context, dir string) ([]string, error) {
	prefix := ""
	if dir != "" {
		prefix = dir + "/"
	}
	seen := map[string]bool{}
	var out []string
	for _, p := range r.paths {
		rest, ok := strings.CutPrefix(p, prefix)
		if !ok {
			continue
		}
		name, _, nested := strings.Cut(rest, "/")
		if nested {
			name += "/"
		}
		if !seen[name] {
			seen[name] = true
			out = append(out, prefix+name)
		}
	}
	return out, nil
}

// Search finds lines containing text in up to searchFiles files of the finding's own
// kind, the ones nearest its directory first.
func (r *forgeRepo) Search(ctx context.Context, text string) ([]string, error) {
	var pool []string
	for _, p := range r.paths {
		if r.ext == "" || path.Ext(p) == r.ext {
			pool = append(pool, p)
		}
	}
	sort.SliceStable(pool, func(i, j int) bool { return r.distance(pool[i]) < r.distance(pool[j]) })
	if len(pool) > searchFiles {
		pool = pool[:searchFiles]
	}
	var out []string
	for _, p := range pool {
		c, err := r.Read(ctx, p)
		if err != nil || len(c) > searchFileBytes {
			continue
		}
		for i, line := range strings.Split(c, "\n") {
			if strings.Contains(line, text) {
				out = append(out, fmt.Sprintf("%s:%d: %s", p, i+1, strings.TrimSpace(line)))
			}
		}
	}
	return out, nil
}

// distance is how many path elements differ between p's directory and the finding's.
func (r *forgeRepo) distance(p string) int {
	a, b := strings.Split(path.Dir(p), "/"), strings.Split(r.near, "/")
	common := 0
	for common < len(a) && common < len(b) && a[common] == b[common] {
		common++
	}
	return (len(a) - common) + (len(b) - common)
}
