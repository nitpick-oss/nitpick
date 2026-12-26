package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/insights"
	"github.com/nitpick-oss/nitpick/internal/learnings"
	"github.com/nitpick-oss/nitpick/internal/vcs"
	"github.com/nitpick-oss/nitpick/internal/wire"
)

// EnvInsightsToken carries the credential for the insights server, so it never
// appears in argv or a process listing.
const EnvInsightsToken = "NITPICK_INSIGHTS_TOKEN"

// insightsFlags are the client side of the insights component: where the server
// is and which repository this review is of.
type insightsFlags struct {
	url          string
	repo         string
	oidcAudience string
	repoDir      string
	token        string
	tokenSource  func(context.Context) (string, error)
	timeout      time.Duration
	// stored is the token nitpick login kept, used only when useServer chose the server.
	stored string
}

func (i *insightsFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&i.url, "insights", "", "nitpick-server URL: report this review's findings so the server can track hotspots over time (token in "+EnvInsightsToken+")")
	fs.StringVar(&i.repo, "insights-repo", "", "repository name to report under (default: the pull request's, GITHUB_REPOSITORY, git remote, or directory name)")
	fs.StringVar(&i.oidcAudience, "insights-oidc-audience", "", "authenticate to the insights server with a GitHub Actions identity token for this audience instead of "+EnvInsightsToken)
}

// check refuses a combination that would do nothing and say nothing, and takes
// the token from the environment or configures GitHub Actions OIDC.
func (i *insightsFlags) check() error {
	if i.url == "" {
		if i.repo != "" {
			return errors.New("-insights-repo needs -insights")
		}
		if i.oidcAudience != "" {
			return errors.New("-insights-oidc-audience needs -insights")
		}
		return nil
	}
	if _, err := url.ParseRequestURI(i.url); err != nil {
		return fmt.Errorf("-insights: %w", err)
	}
	i.token = strings.TrimSpace(os.Getenv(EnvInsightsToken))
	if i.token == "" {
		i.token = i.stored
	}
	if i.token != "" {
		return nil
	}
	if i.oidcAudience != "" {
		i.tokenSource = wire.GitHubOIDCToken(i.oidcAudience)
		return nil
	}
	return fmt.Errorf("-insights needs a credential: set %s or pass -insights-oidc-audience", EnvInsightsToken)
}

func (i *insightsFlags) repoName(ref vcs.Ref) string {
	switch {
	case i.repo != "":
		return i.repo
	case ref.Owner != "" && ref.Repo != "":
		return ref.Owner + "/" + ref.Repo
	}
	if env := strings.TrimSpace(os.Getenv("GITHUB_REPOSITORY")); env != "" {
		return env
	}
	if i.repoDir != "" {
		if remote := gitRemoteRepo(i.repoDir); remote != "" {
			return remote
		}
		if name := localRepoFallback(i.repoDir); name != "" {
			return name
		}
	}
	return ""
}

// gitRemoteRepo derives owner/repo (or a nested group/repo path) from the local
// repository's origin remote, falling back to upstream or the first remote.
func gitRemoteRepo(dir string) string {
	for _, name := range []string{"origin", "upstream"} {
		if raw := gitOutput(dir, "config", "--get", "remote."+name+".url"); raw != "" {
			if parsed := parseGitRemoteRepo(raw); parsed != "" {
				return parsed
			}
		}
	}
	if list := gitOutput(dir, "remote"); list != "" {
		first := strings.TrimSpace(strings.Split(list, "\n")[0])
		if first != "" && first != "origin" && first != "upstream" {
			if raw := gitOutput(dir, "config", "--get", "remote."+first+".url"); raw != "" {
				return parseGitRemoteRepo(raw)
			}
		}
	}
	return ""
}

// parseGitRemoteRepo extracts the repository path from an SSH, HTTPS, HTTP, or
// git remote URL without credentials or local filesystem paths.
func parseGitRemoteRepo(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var p string
	switch {
	case strings.Contains(raw, "://"):
		u, err := url.Parse(raw)
		if err != nil || u.Scheme == "file" || u.Host == "" {
			return ""
		}
		p = u.Path
	default:
		host, rest, ok := strings.Cut(raw, ":")
		if !ok || len(host) <= 1 || strings.ContainsAny(host, "/\\") {
			return ""
		}
		p = rest
	}
	p = strings.Trim(p, "/")
	p = strings.TrimSuffix(p, ".git")
	p = strings.Trim(p, "/")
	if p == "" || strings.Contains(p, "..") || strings.ContainsFunc(p, unicode.IsControl) {
		return ""
	}
	return p
}

func localRepoFallback(dir string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	base := strings.TrimSpace(filepath.Base(abs))
	if base == "" || base == "." || base == "/" || base == string(filepath.Separator) || strings.ContainsFunc(base, unicode.IsControl) {
		return ""
	}
	return base
}

func gitOutput(dir string, args ...string) string {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func newInsightsHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// post sends the JSON report to the server. The review is already done and
// printed when this runs, so the caller treats a failure as a warning: losing a
// data point must not turn a clean review into a failed build.
func (i *insightsFlags) post(ctx context.Context, report []byte, ref vcs.Ref, at time.Time) error {
	timeout := i.timeout
	if timeout == 0 {
		timeout = 15 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	repo := i.repoName(ref)
	if repo == "" {
		return errors.New("no repository name: pass -insights-repo")
	}
	commit := ref.Head
	if (commit == "" || commit == vcs.Worktree) && i.repoDir != "" {
		commit = gitOutput(i.repoDir, "rev-parse", "HEAD")
	}
	submission := struct {
		Repo   string          `json:"repo"`
		Ref    string          `json:"ref,omitempty"`
		Commit string          `json:"commit,omitempty"`
		At     time.Time       `json:"at"`
		Report json.RawMessage `json:"report"`
	}{Repo: repo, Commit: commit, At: at.UTC(), Report: report}
	if ref.Number > 0 {
		submission.Ref = fmt.Sprintf("pull/%d", ref.Number)
	} else if i.repoDir != "" {
		submission.Ref = gitOutput(i.repoDir, "symbolic-ref", "--short", "HEAD")
	}
	body, err := json.Marshal(submission)
	if err != nil {
		return fmt.Errorf("encode the report: %w", err)
	}
	bearer := i.token
	if bearer == "" && i.tokenSource != nil {
		tok, err := i.tokenSource(ctx)
		if err != nil {
			return fmt.Errorf("insights: %w", err)
		}
		bearer = tok
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(i.url, "/")+"/v1/reviews", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := newInsightsHTTPClient(timeout).Do(req)
	if err != nil {
		// The error text of net/http names the URL, which holds no secret.
		return fmt.Errorf("insights: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusCreated {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("insights: the server answered %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return nil
}

// fetchAutoLearnings reads active operator-owned automatic learnings for
// repository from the insights server so review.learnings.mode: auto can apply
// them beside the trusted-base manifest.
func (i *insightsFlags) fetchAutoLearnings(ctx context.Context, repository string) ([]learnings.Entry, error) {
	if strings.TrimSpace(i.url) == "" || strings.TrimSpace(repository) == "" {
		return nil, nil
	}
	timeout := i.timeout
	if timeout == 0 {
		timeout = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	bearer := i.token
	if bearer == "" && i.tokenSource != nil {
		tok, err := i.tokenSource(ctx)
		if err != nil {
			return nil, fmt.Errorf("insights auto-learnings token: %w", err)
		}
		bearer = tok
	}
	endpoint := strings.TrimRight(i.url, "/") + "/v1/insights/auto-learnings?repo=" + url.QueryEscape(strings.TrimSpace(repository))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := newInsightsHTTPClient(timeout).Do(req)
	if err != nil {
		return nil, fmt.Errorf("insights auto-learnings: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("insights auto-learnings: server answered %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	var payload struct {
		Items []insights.AutoLearning `json:"items"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&payload); err != nil {
		return nil, fmt.Errorf("insights auto-learnings: decode response: %w", err)
	}
	entries := make([]learnings.Entry, 0, len(payload.Items))
	for _, al := range payload.Items {
		if al.Status != "active" || strings.TrimSpace(al.ID) == "" || strings.TrimSpace(al.Title) == "" {
			continue
		}
		var classes []config.Class
		if cls := config.Class(strings.TrimSpace(al.Class)); cls != "" {
			classes = []config.Class{cls}
		}
		var paths []string
		if p := strings.TrimSpace(al.Path); p != "" {
			paths = []string{p}
		}
		classification := "convention"
		if al.Kind == "exception" {
			classification = "false_positive"
		}
		entries = append(entries, learnings.Entry{
			ID:             "auto:" + al.ID,
			Repository:     al.Repo,
			Title:          al.Title,
			Body:           al.Guidance,
			Paths:          paths,
			Classes:        classes,
			Classification: classification,
			ApprovedBy:     "auto:" + al.Kind,
		})
	}
	return entries, nil
}
