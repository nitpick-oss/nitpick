package main

import (
	"context"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
	"sync"

	"github.com/nitpick-oss/nitpick/internal/autofix"
	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/fix"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

// roleClients are the model clients of the three roles. They may be one client or three.
type roleClients struct {
	Review, Implement, Critic *llm.Client
}

// rolesFor makes the reviewer, the implementer and the critic of an agentic fix. All three
// read the pull request's head through the forge, through one view, so a file one of them
// reads is cached for the others. They are barred from the paths the write guards refuse,
// since whatever they read goes to a model provider.
//
// When the head cannot be listed, each role says so and returns an error, and the pass
// leaves the findings unfixed with that reason.
func rolesFor(gh autofixForge, atHead vcs.Ref, clients roleClients, ac config.Autofix, denied []string, out io.Writer) *autofix.Roles {
	var (
		once sync.Once
		repo *forgeRepo
		rerr error
	)
	open := func(ctx context.Context, r fix.Request) (*forgeRepo, error) {
		once.Do(func() {
			first := ""
			for _, f := range r.Findings {
				first = f.Path
				break
			}
			repo, rerr = newForgeRepo(ctx, gh, atHead, first, denied)
			if rerr != nil {
				say(out, "autofix: the reviewer, implementer and critic could not run (%v)\n", rerr)
			}
		})
		return repo, rerr
	}
	lim := fix.AgentLimits{MaxTurns: ac.AgentTurns, Deny: func(p string) bool { return vcs.DeniedPathBy(p, denied) }}
	return &autofix.Roles{
		Review: func(ctx context.Context, r fix.Request) (fix.Diagnosis, error) {
			repo, err := open(ctx, r)
			if err != nil {
				return fix.Diagnosis{}, err
			}
			return fix.Diagnose(ctx, clients.Review, repo, r, lim)
		},
		Implement: func(ctx context.Context, r fix.Request) (fix.Result, error) {
			repo, err := open(ctx, r)
			if err != nil {
				return fix.Result{}, err
			}
			return fix.Implement(ctx, clients.Implement, repo, r, lim)
		},
		Critic: func(ctx context.Context, cr fix.CritiqueRequest) (fix.Critique, error) {
			repo, err := open(ctx, cr.Request)
			if err != nil {
				return fix.Critique{}, err
			}
			return fix.Critic(ctx, clients.Critic, repo, cr, lim)
		},
	}
}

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
	// denied is the write guards' bar, applied to every read this view makes. What is read
	// goes to a model provider.
	denied []string

	mu    sync.Mutex
	cache map[string]string
}

// newForgeRepo lists the head revision. It fails when the listing is truncated or cannot
// be read, so the caller can say why no agent ran.
func newForgeRepo(ctx context.Context, gh autofixForge, ref vcs.Ref, findingPath string, denied []string) (*forgeRepo, error) {
	paths, err := gh.TreePaths(ctx, ref)
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)
	var kept []string
	for _, p := range paths {
		if !vcs.DeniedPathBy(p, denied) {
			kept = append(kept, p)
		}
	}
	return &forgeRepo{gh: gh, ref: ref, paths: kept, ext: path.Ext(findingPath), near: path.Dir(findingPath), denied: denied, cache: map[string]string{}}, nil
}

func (r *forgeRepo) Read(ctx context.Context, p string) (string, error) {
	if vcs.DeniedPathBy(p, r.denied) {
		return "", fmt.Errorf("%s is not available to an automatic fix", p)
	}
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
	unread := 0
	for _, p := range pool {
		c, err := r.Read(ctx, p)
		if err != nil {
			unread++
			continue
		}
		if len(c) > searchFileBytes {
			unread++
			continue
		}
		for i, line := range strings.Split(c, "\n") {
			if strings.Contains(line, text) {
				out = append(out, fmt.Sprintf("%s:%d: %s", p, i+1, strings.TrimSpace(line)))
			}
		}
	}
	if unread > 0 {
		// Silence would read as "the cause is not here", which is the one thing a model
		// searching for a cause must not be told when it may be wrong.
		out = append(out, fmt.Sprintf("(%d of the files searched could not be read, so a match may be in one of them)", unread))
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
