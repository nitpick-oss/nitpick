package vcs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	defaultGitLabBaseURL = "https://gitlab.com/api/v4"
	gitlabMaxPages       = 20
)

// GitLabOptions configures a GitLab API v4 provider.
type GitLabOptions struct {
	// Token is a GitLab personal, project, or group access token with api scope.
	Token string

	// BaseURL is the GitLab API v4 base URL (default: https://gitlab.com/api/v4).
	BaseURL string

	// BotLogin is the username this reviewer posts as, used to distinguish
	// nitpick's own notes during incremental runs. When empty, the provider
	// resolves it lazily via GET /user.
	BotLogin string

	// HTTPClient overrides the default HTTP client (for tests or custom TLS).
	HTTPClient *http.Client
}

// GitLab implements Provider, BaseResolver, DirLister, PriorReviewer, and
// IncrementalDiffer against the GitLab REST API v4.
type GitLab struct {
	baseURL  string
	token    string
	botLogin string
	bot      string
	client   *http.Client
}

// NewGitLab constructs a GitLab provider from opts.
func NewGitLab(opts GitLabOptions) (*GitLab, error) {
	tok := strings.TrimSpace(opts.Token)
	if tok == "" {
		return nil, errors.New("gitlab: token is required (set NITPICK_GITLAB_TOKEN or GITLAB_TOKEN)")
	}
	base := strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	if base == "" {
		base = defaultGitLabBaseURL
	}
	client := http.Client{Timeout: 30 * time.Second}
	if opts.HTTPClient != nil {
		client = *opts.HTTPClient
	}
	previousRedirect := client.CheckRedirect
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if err := rejectRedirectDowngrade(req, via); err != nil {
			return err
		}
		if !sameHTTPOrigin(req.URL, via[0].URL) {
			return errors.New("gitlab: cross-origin redirect refused")
		}
		if previousRedirect != nil {
			return previousRedirect(req, via)
		}
		return nil
	}
	return &GitLab{
		baseURL:  base,
		token:    tok,
		botLogin: strings.TrimSpace(opts.BotLogin),
		bot:      DefaultBotMarker,
		client:   &client,
	}, nil
}

// Name implements Provider.
func (g *GitLab) Name() string { return "gitlab" }

func gitlabProjectID(ref Ref) string {
	full := strings.Trim(strings.TrimSpace(ref.Owner), "/") + "/" + strings.Trim(strings.TrimSpace(ref.Repo), "/")
	return url.PathEscape(strings.Trim(full, "/"))
}

// GitLabRefFromEnv derives a merge-request Ref from GitLab CI environment variables.
func GitLabRefFromEnv(getenv func(string) string) (Ref, bool) {
	if getenv == nil {
		getenv = os.Getenv
	}
	proj := strings.Trim(strings.TrimSpace(getenv("CI_PROJECT_PATH")), "/")
	iidStr := strings.TrimSpace(getenv("CI_MERGE_REQUEST_IID"))
	if proj == "" || iidStr == "" {
		return Ref{}, false
	}
	iid, err := strconv.Atoi(iidStr)
	if err != nil || iid <= 0 {
		return Ref{}, false
	}
	slash := strings.LastIndex(proj, "/")
	if slash <= 0 || slash >= len(proj)-1 {
		return Ref{}, false
	}
	owner := proj[:slash]
	repo := proj[slash+1:]
	base := strings.TrimSpace(getenv("CI_MERGE_REQUEST_DIFF_BASE_SHA"))
	if base == "" {
		base = strings.TrimSpace(getenv("CI_MERGE_REQUEST_TARGET_BRANCH_SHA"))
	}
	head := strings.TrimSpace(getenv("CI_COMMIT_SHA"))
	return Ref{Owner: owner, Repo: repo, Number: iid, Base: base, Head: head}, true
}

func (g *GitLab) do(ctx context.Context, method, path string, body any) ([]byte, http.Header, int, error) {
	var r io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, nil, 0, fmt.Errorf("gitlab: encode request: %w", err)
		}
		r = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, g.baseURL+path, r)
	if err != nil {
		return nil, nil, 0, fmt.Errorf("gitlab: build request: %w", err)
	}
	req.Header.Set("PRIVATE-TOKEN", g.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := g.client.Do(req)
	if err != nil {
		return nil, nil, 0, fmt.Errorf("gitlab: %s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 20<<20))
	if err != nil {
		return nil, resp.Header, resp.StatusCode, fmt.Errorf("gitlab: read %s %s: %w", method, path, err)
	}
	return data, resp.Header, resp.StatusCode, nil
}

func gitlabStatusErr(op string, status int, body []byte) error {
	switch status {
	case http.StatusNotFound:
		return fmt.Errorf("gitlab: %s: %w", op, ErrNotFound)
	case http.StatusForbidden, http.StatusUnauthorized:
		return fmt.Errorf("gitlab: %s: %w", op, ErrForbidden)
	default:
		msg := strings.TrimSpace(string(body))
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return fmt.Errorf("gitlab: %s: HTTP %d: %s", op, status, msg)
	}
}

type gitlabMR struct {
	IID             int    `json:"iid"`
	Title           string `json:"title"`
	Description     string `json:"description"`
	State           string `json:"state"`
	Draft           bool   `json:"draft"`
	WorkInProgress  bool   `json:"work_in_progress"`
	SourceBranch    string `json:"source_branch"`
	TargetBranch    string `json:"target_branch"`
	SourceProjectID int64  `json:"source_project_id"`
	TargetProjectID int64  `json:"target_project_id"`
	SHA             string `json:"sha"`
	WebURL          string `json:"web_url"`
	Author          struct {
		Username string `json:"username"`
	} `json:"author"`
	DiffRefs struct {
		BaseSHA  string `json:"base_sha"`
		StartSHA string `json:"start_sha"`
		HeadSHA  string `json:"head_sha"`
	} `json:"diff_refs"`
}

func (g *GitLab) fetchMR(ctx context.Context, ref Ref) (*gitlabMR, error) {
	path := fmt.Sprintf("/projects/%s/merge_requests/%d", gitlabProjectID(ref), ref.Number)
	data, _, status, err := g.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, gitlabStatusErr("get merge request", status, data)
	}
	var mr gitlabMR
	if err := json.Unmarshal(data, &mr); err != nil {
		return nil, fmt.Errorf("gitlab: decode merge request: %w", err)
	}
	return &mr, nil
}

// PullRequest implements Provider.
func (g *GitLab) PullRequest(ctx context.Context, ref Ref) (*PullRequest, error) {
	mr, err := g.fetchMR(ctx, ref)
	if err != nil {
		return nil, err
	}
	baseRepo := ref.Owner + "/" + ref.Repo
	headRepo := baseRepo
	if mr.SourceProjectID != 0 && mr.TargetProjectID != 0 && mr.SourceProjectID != mr.TargetProjectID {
		headRepo = fmt.Sprintf("fork:%d", mr.SourceProjectID)
	}
	headSHA := mr.DiffRefs.HeadSHA
	if headSHA == "" {
		headSHA = mr.SHA
	}
	sourceBase := ""
	if mr.WebURL != "" && headSHA != "" {
		if idx := strings.Index(mr.WebURL, "/-/merge_requests/"); idx > 0 {
			sourceBase = mr.WebURL[:idx] + "/-/blob/" + headSHA + "/"
		}
	}
	return &PullRequest{
		Number:        mr.IID,
		Title:         mr.Title,
		Body:          mr.Description,
		Author:        mr.Author.Username,
		BaseRef:       mr.TargetBranch,
		BaseSHA:       mr.DiffRefs.BaseSHA,
		HeadRef:       mr.SourceBranch,
		HeadSHA:       headSHA,
		BaseRepo:      baseRepo,
		HeadRepo:      headRepo,
		SourceBaseURL: sourceBase,
		Draft:         mr.Draft || mr.WorkInProgress,
		Closed:        mr.State == "closed" || mr.State == "merged",
	}, nil
}

// BaseRevision implements BaseResolver.
func (g *GitLab) BaseRevision(ctx context.Context, ref Ref) (string, error) {
	if strings.TrimSpace(ref.Base) != "" {
		return ref.Base, nil
	}
	mr, err := g.fetchMR(ctx, ref)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(mr.DiffRefs.BaseSHA) == "" {
		return "", fmt.Errorf("gitlab: %w", ErrNoBaseRevision)
	}
	return mr.DiffRefs.BaseSHA, nil
}

type gitlabDiffFile struct {
	OldPath     string `json:"old_path"`
	NewPath     string `json:"new_path"`
	NewFile     bool   `json:"new_file"`
	RenamedFile bool   `json:"renamed_file"`
	DeletedFile bool   `json:"deleted_file"`
	Diff        string `json:"diff"`
}

// Diff implements Provider by assembling a unified diff from GitLab's
// paginated merge request diffs endpoint.
func (g *GitLab) Diff(ctx context.Context, ref Ref) ([]byte, error) {
	var out bytes.Buffer
	proj := gitlabProjectID(ref)
	for page := 1; page <= gitlabMaxPages; page++ {
		p := fmt.Sprintf("/projects/%s/merge_requests/%d/diffs?per_page=100&page=%d", proj, ref.Number, page)
		data, hdr, status, err := g.do(ctx, http.MethodGet, p, nil)
		if err != nil {
			return nil, err
		}
		if status != http.StatusOK {
			return nil, gitlabStatusErr("get merge request diffs", status, data)
		}
		var files []gitlabDiffFile
		if err := json.Unmarshal(data, &files); err != nil {
			return nil, fmt.Errorf("gitlab: decode diffs: %w", err)
		}
		for _, f := range files {
			oldP := f.OldPath
			if oldP == "" {
				oldP = f.NewPath
			}
			newP := f.NewPath
			if newP == "" {
				newP = f.OldPath
			}
			fmt.Fprintf(&out, "diff --git a/%s b/%s\n", oldP, newP)
			switch {
			case f.NewFile:
				out.WriteString("new file mode 100644\n--- /dev/null\n")
				fmt.Fprintf(&out, "+++ b/%s\n", newP)
			case f.DeletedFile:
				out.WriteString("deleted file mode 100644\n")
				fmt.Fprintf(&out, "--- a/%s\n+++ /dev/null\n", oldP)
			default:
				if f.RenamedFile {
					fmt.Fprintf(&out, "rename from %s\nrename to %s\n", oldP, newP)
				}
				fmt.Fprintf(&out, "--- a/%s\n+++ b/%s\n", oldP, newP)
			}
			if f.Diff != "" {
				out.WriteString(f.Diff)
				if !strings.HasSuffix(f.Diff, "\n") {
					out.WriteByte('\n')
				}
			}
		}
		nextPage := strings.TrimSpace(hdr.Get("X-Next-Page"))
		if nextPage == "" || len(files) == 0 {
			return out.Bytes(), nil
		}
	}
	return nil, fmt.Errorf("gitlab: merge request diffs exceeded %d pages", gitlabMaxPages)
}

// FileContent implements Provider.
func (g *GitLab) FileContent(ctx context.Context, ref Ref, filePath string) ([]byte, error) {
	rev := strings.TrimSpace(ref.Head)
	if rev == "" {
		mr, err := g.fetchMR(ctx, ref)
		if err != nil {
			return nil, err
		}
		rev = mr.DiffRefs.HeadSHA
		if rev == "" {
			rev = mr.SHA
		}
	}
	cleanPath := strings.TrimLeft(filePath, "/")
	p := fmt.Sprintf("/projects/%s/repository/files/%s/raw?ref=%s",
		gitlabProjectID(ref), url.PathEscape(cleanPath), url.QueryEscape(rev))
	data, _, status, err := g.do(ctx, http.MethodGet, p, nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, gitlabStatusErr("get file content", status, data)
	}
	return data, nil
}

// ListDir implements DirLister.
func (g *GitLab) ListDir(ctx context.Context, ref Ref, dir string) ([]string, error) {
	rev := strings.TrimSpace(ref.Head)
	if rev == "" {
		mr, err := g.fetchMR(ctx, ref)
		if err != nil {
			return nil, err
		}
		rev = mr.DiffRefs.HeadSHA
		if rev == "" {
			rev = mr.SHA
		}
	}
	cleanDir := strings.Trim(dir, "/")
	if cleanDir == "." {
		cleanDir = ""
	}
	p := fmt.Sprintf("/projects/%s/repository/tree?ref=%s&path=%s&per_page=100",
		gitlabProjectID(ref), url.QueryEscape(rev), url.QueryEscape(cleanDir))
	data, _, status, err := g.do(ctx, http.MethodGet, p, nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, gitlabStatusErr("list directory", status, data)
	}
	var entries []struct {
		Name string `json:"name"`
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, fmt.Errorf("gitlab: decode tree: %w", err)
	}
	if len(entries) == 0 && cleanDir != "" {
		return nil, fmt.Errorf("gitlab: list %s: %w", cleanDir, ErrNotFound)
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.Type == "tree" {
			out = append(out, e.Name+"/")
		} else {
			out = append(out, e.Name)
		}
	}
	return out, nil
}

// PublishReview implements Provider by creating inline diff discussions,
// creating or updating the summary note, and optionally approving the MR.
func (g *GitLab) PublishReview(ctx context.Context, ref Ref, review Review) error {
	mr, err := g.fetchMR(ctx, ref)
	if err != nil {
		return err
	}
	wantHead := strings.TrimSpace(review.Head)
	if wantHead == "" {
		wantHead = strings.TrimSpace(ref.Head)
	}
	liveHead := mr.DiffRefs.HeadSHA
	if liveHead == "" {
		liveHead = mr.SHA
	}
	if review.Event == EventApprove {
		if wantHead == "" {
			return errors.New("gitlab: approval requires a reviewed commit")
		}
		if strings.TrimSpace(liveHead) == "" {
			return fmt.Errorf("gitlab: approval: %w", ErrHeadMoved)
		}
	}
	if wantHead != "" && liveHead != "" && !strings.EqualFold(liveHead, wantHead) {
		return fmt.Errorf("gitlab: head moved from %s to %s: %w", wantHead, liveHead, ErrHeadMoved)
	}
	proj := gitlabProjectID(ref)
	for _, c := range review.Comments {
		body := stripMarkers(c.Body)
		if fp := fingerprintMarker(c.Fingerprint, c.Class); fp != "" {
			body += "\n\n" + fp
		}
		if sev := severityMarker(c.Severity); sev != "" {
			body += "\n" + sev
		}
		body += "\n" + g.bot

		pos := map[string]any{
			"position_type": "text",
			"base_sha":      mr.DiffRefs.BaseSHA,
			"start_sha":     mr.DiffRefs.StartSHA,
			"head_sha":      mr.DiffRefs.HeadSHA,
			"old_path":      c.Path,
			"new_path":      c.Path,
		}
		if c.Side == SideLeft {
			pos["old_line"] = c.Line
		} else {
			pos["new_line"] = c.Line
		}
		p := fmt.Sprintf("/projects/%s/merge_requests/%d/discussions", proj, ref.Number)
		data, _, status, err := g.do(ctx, http.MethodPost, p, map[string]any{
			"body":     body,
			"position": pos,
		})
		if err != nil {
			return err
		}
		if status < 200 || status >= 300 {
			return gitlabStatusErr("post inline discussion", status, data)
		}
	}

	summary := g.formatSummary(review)
	if summary != "" {
		if err := g.publishSummaryNote(ctx, ref, summary, review.Sticky); err != nil {
			return err
		}
	}

	if review.Event == EventApprove {
		p := fmt.Sprintf("/projects/%s/merge_requests/%d/approve", proj, ref.Number)
		approveBody := map[string]string{"sha": wantHead}
		data, _, status, err := g.do(ctx, http.MethodPost, p, approveBody)
		if err != nil {
			return err
		}
		if status < 200 || status >= 300 {
			return gitlabStatusErr("approve merge request", status, data)
		}
	}
	return nil
}

func (g *GitLab) formatSummary(review Review) string {
	body := strings.TrimSpace(stripMarkers(review.Summary))
	var markers []string
	if review.Head != "" {
		if m := headMarker(review.Head); m != "" {
			markers = append(markers, m)
		}
		if !review.Incomplete {
			markers = append(markers, completionMarker(review.Head))
		}
	}
	if review.Round {
		markers = append(markers, roundMarker)
	}
	if m := spendMarker(review.Spend); m != "" {
		markers = append(markers, m)
	}
	if m := progressMarker(review.Progress); m != "" {
		markers = append(markers, m)
	}
	if body == "" && len(markers) == 0 {
		return ""
	}
	if len(markers) > 0 {
		if body != "" {
			body += "\n\n"
		}
		body += strings.Join(markers, "\n")
	}
	return body + "\n" + g.bot
}

func (g *GitLab) publishSummaryNote(ctx context.Context, ref Ref, body string, sticky bool) error {
	proj := gitlabProjectID(ref)
	if sticky {
		actor, err := g.actorUsername(ctx)
		if err != nil {
			return err
		}
		stickyBody := body + "\n" + stickyMarker
		for page := 1; page <= gitlabMaxPages; page++ {
			notesPath := fmt.Sprintf("/projects/%s/merge_requests/%d/notes?per_page=100&page=%d", proj, ref.Number, page)
			data, hdr, status, err := g.do(ctx, http.MethodGet, notesPath, nil)
			if err != nil {
				return err
			}
			if status != http.StatusOK {
				return gitlabStatusErr("list merge request notes", status, data)
			}
			var notes []struct {
				ID     int64  `json:"id"`
				Body   string `json:"body"`
				Author struct {
					Username string `json:"username"`
				} `json:"author"`
			}
			if err := json.Unmarshal(data, &notes); err != nil {
				return fmt.Errorf("gitlab: decode notes: %w", err)
			}
			for _, n := range notes {
				if strings.EqualFold(n.Author.Username, actor) && strings.HasSuffix(strings.TrimSpace(n.Body), stickyMarker) {
					putPath := fmt.Sprintf("/projects/%s/merge_requests/%d/notes/%d", proj, ref.Number, n.ID)
					pdata, _, pstatus, err := g.do(ctx, http.MethodPut, putPath, map[string]string{"body": stickyBody})
					if err != nil {
						return err
					}
					if pstatus < 200 || pstatus >= 300 {
						return gitlabStatusErr("update sticky summary note", pstatus, pdata)
					}
					return nil
				}
			}
			if strings.TrimSpace(hdr.Get("X-Next-Page")) == "" || len(notes) == 0 {
				break
			}
			if page == gitlabMaxPages {
				return fmt.Errorf("gitlab: merge request notes exceeded %d pages", gitlabMaxPages)
			}
		}
		body = stickyBody
	}
	postPath := fmt.Sprintf("/projects/%s/merge_requests/%d/notes", proj, ref.Number)
	data, _, status, err := g.do(ctx, http.MethodPost, postPath, map[string]string{"body": body})
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return gitlabStatusErr("post summary note", status, data)
	}
	return nil
}

func (g *GitLab) actorUsername(ctx context.Context) (string, error) {
	if g.botLogin != "" {
		return g.botLogin, nil
	}
	data, _, status, err := g.do(ctx, http.MethodGet, "/user", nil)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", gitlabStatusErr("get authenticated user", status, data)
	}
	var u struct {
		Username string `json:"username"`
	}
	if err := json.Unmarshal(data, &u); err != nil {
		return "", fmt.Errorf("gitlab: decode authenticated user: %w", err)
	}
	name := strings.TrimSpace(u.Username)
	if name == "" {
		return "", errors.New("gitlab: authenticated user response had empty username")
	}
	g.botLogin = name
	return g.botLogin, nil
}

type gitlabDiscussion struct {
	ID    string `json:"id"`
	Notes []struct {
		ID       int64  `json:"id"`
		Body     string `json:"body"`
		Resolved bool   `json:"resolved"`
		Author   struct {
			Username string `json:"username"`
		} `json:"author"`
		Position *struct {
			NewPath string `json:"new_path"`
			OldPath string `json:"old_path"`
			NewLine int    `json:"new_line"`
			OldLine int    `json:"old_line"`
		} `json:"position"`
	} `json:"notes"`
}

func (g *GitLab) listDiscussions(ctx context.Context, ref Ref) ([]gitlabDiscussion, error) {
	proj := gitlabProjectID(ref)
	var all []gitlabDiscussion
	for page := 1; page <= gitlabMaxPages; page++ {
		p := fmt.Sprintf("/projects/%s/merge_requests/%d/discussions?per_page=100&page=%d", proj, ref.Number, page)
		data, hdr, status, err := g.do(ctx, http.MethodGet, p, nil)
		if err != nil {
			return nil, err
		}
		if status != http.StatusOK {
			return nil, gitlabStatusErr("list merge request discussions", status, data)
		}
		var discussions []gitlabDiscussion
		if err := json.Unmarshal(data, &discussions); err != nil {
			return nil, fmt.Errorf("gitlab: decode discussions: %w", err)
		}
		all = append(all, discussions...)
		if strings.TrimSpace(hdr.Get("X-Next-Page")) == "" || len(discussions) == 0 {
			return all, nil
		}
	}
	return nil, fmt.Errorf("gitlab: merge request discussions exceeded %d pages", gitlabMaxPages)
}

// PriorReview implements PriorReviewer by scanning merge request discussions
// authored by this reviewer for head, spend, round, progress, and finding markers.
func (g *GitLab) PriorReview(ctx context.Context, ref Ref) (*PriorReview, error) {
	actor, err := g.actorUsername(ctx)
	if err != nil {
		return nil, err
	}
	discussions, err := g.listDiscussions(ctx, ref)
	if err != nil {
		return nil, err
	}
	prior := &PriorReview{}
	var bestHeadID, bestProgressID int64
	for _, disc := range discussions {
		for _, note := range disc.Notes {
			if !strings.Contains(note.Body, g.bot) {
				continue
			}
			if !strings.EqualFold(note.Author.Username, actor) {
				continue
			}
			if head, ok := parseHead(note.Body); ok && completionPattern.MatchString(note.Body) && note.ID > bestHeadID {
				bestHeadID = note.ID
				prior.Head = head
			}
			if prog := parseProgress(note.Body); len(prog) > 0 && note.ID > bestProgressID {
				bestProgressID = note.ID
				prior.Progress = prog
			}
			if spend, ok := parseSpend(note.Body); ok {
				prior.Spend += spend
			}
			if roundPattern.MatchString(note.Body) {
				prior.Rounds++
			}
			if fp, cls, ok := parseFingerprint(note.Body); ok && !note.Resolved && note.Position != nil {
				filePath := note.Position.NewPath
				if filePath == "" {
					filePath = note.Position.OldPath
				}
				line := note.Position.NewLine
				if line == 0 {
					line = note.Position.OldLine
				}
				prior.Comments = append(prior.Comments, PriorComment{
					ID:          note.ID,
					Path:        filePath,
					Line:        line,
					Fingerprint: fp,
					Class:       cls,
					Severity:    parseSeverity(note.Body),
					Body:        note.Body,
				})
			}
		}
	}
	return prior, nil
}

// ResolveThreads implements ThreadResolver by resolving the GitLab MR
// discussions containing the given note IDs.
func (g *GitLab) ResolveThreads(ctx context.Context, ref Ref, commentIDs []int64, reply string) ([]int64, error) {
	if len(commentIDs) == 0 {
		return nil, nil
	}
	want := make(map[int64]bool, len(commentIDs))
	for _, id := range commentIDs {
		want[id] = true
	}
	discussions, err := g.listDiscussions(ctx, ref)
	if err != nil {
		return nil, err
	}
	proj := gitlabProjectID(ref)
	var resolved []int64
	for _, disc := range discussions {
		var matched []int64
		for _, n := range disc.Notes {
			if want[n.ID] {
				matched = append(matched, n.ID)
			}
		}
		if len(matched) == 0 {
			continue
		}
		if msg := strings.TrimSpace(reply); msg != "" {
			replyPath := fmt.Sprintf("/projects/%s/merge_requests/%d/discussions/%s/notes",
				proj, ref.Number, url.PathEscape(disc.ID))
			data, _, status, err := g.do(ctx, http.MethodPost, replyPath, map[string]string{"body": msg})
			if err != nil {
				return resolved, err
			}
			if status < 200 || status >= 300 {
				return resolved, gitlabStatusErr("reply to discussion", status, data)
			}
		}
		putPath := fmt.Sprintf("/projects/%s/merge_requests/%d/discussions/%s",
			proj, ref.Number, url.PathEscape(disc.ID))
		data, _, status, err := g.do(ctx, http.MethodPut, putPath, map[string]bool{"resolved": true})
		if err != nil {
			return resolved, err
		}
		if status < 200 || status >= 300 {
			return resolved, gitlabStatusErr("resolve discussion", status, data)
		}
		resolved = append(resolved, matched...)
	}
	return resolved, nil
}

// ChangedSince implements IncrementalDiffer using GitLab's merge-base and
// repository compare endpoints.
func (g *GitLab) ChangedSince(ctx context.Context, ref Ref, since string) ([]string, bool, error) {
	head := strings.TrimSpace(ref.Head)
	if head == "" {
		mr, err := g.fetchMR(ctx, ref)
		if err != nil {
			return nil, false, err
		}
		head = mr.DiffRefs.HeadSHA
		if head == "" {
			head = mr.SHA
		}
	}
	proj := gitlabProjectID(ref)
	// Confirm since is a direct ancestor of head so force-pushed or diverged
	// histories fall back to a full review.
	mbPath := fmt.Sprintf("/projects/%s/repository/merge_base?refs[]=%s&refs[]=%s",
		proj, url.QueryEscape(since), url.QueryEscape(head))
	mbData, _, mbStatus, err := g.do(ctx, http.MethodGet, mbPath, nil)
	if err != nil {
		return nil, false, err
	}
	if mbStatus == http.StatusNotFound || mbStatus == http.StatusBadRequest {
		return nil, false, nil
	}
	if mbStatus != http.StatusOK {
		return nil, false, gitlabStatusErr("resolve merge base", mbStatus, mbData)
	}
	var mb struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(mbData, &mb); err != nil {
		return nil, false, fmt.Errorf("gitlab: decode merge base: %w", err)
	}
	if mb.ID == "" || !strings.HasPrefix(strings.ToLower(mb.ID), strings.ToLower(strings.TrimSpace(since))) {
		return nil, false, nil
	}

	p := fmt.Sprintf("/projects/%s/repository/compare?from=%s&to=%s",
		proj, url.QueryEscape(since), url.QueryEscape(head))
	data, _, status, err := g.do(ctx, http.MethodGet, p, nil)
	if err != nil {
		return nil, false, err
	}
	if status == http.StatusNotFound {
		return nil, false, nil
	}
	if status != http.StatusOK {
		return nil, false, gitlabStatusErr("compare revisions", status, data)
	}
	var cmp struct {
		CompareTimeout bool `json:"compare_timeout"`
		CompareSameRef bool `json:"compare_same_ref"`
		Diffs          []struct {
			NewPath string `json:"new_path"`
			OldPath string `json:"old_path"`
		} `json:"diffs"`
	}
	if err := json.Unmarshal(data, &cmp); err != nil {
		return nil, false, fmt.Errorf("gitlab: decode compare: %w", err)
	}
	if cmp.CompareTimeout {
		return nil, false, nil
	}
	if cmp.CompareSameRef {
		return nil, true, nil
	}
	seen := map[string]bool{}
	var paths []string
	for _, d := range cmp.Diffs {
		for _, candidate := range []string{d.NewPath, d.OldPath} {
			if candidate != "" && !seen[candidate] {
				seen[candidate] = true
				paths = append(paths, candidate)
			}
		}
	}
	return paths, true, nil
}
