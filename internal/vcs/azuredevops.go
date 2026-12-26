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
	azureDevOpsAPIVersion = "7.1"
	azureMaxChangePages   = 20
	azureChangePageSize   = 100
)

// AzureDevOpsOptions configures an Azure DevOps Repos Git REST 7.1 provider.
type AzureDevOpsOptions struct {
	// Token is an Azure DevOps PAT or System.AccessToken (OAuth bearer).
	Token string

	// Bearer uses "Authorization: Bearer <token>" (for System.AccessToken)
	// instead of Basic ":<PAT>".
	Bearer bool

	// BaseURL is the organization collection URL, e.g. https://dev.azure.com/myorg.
	BaseURL string

	// Project is the Azure DevOps project name. When empty, Ref.Owner is used.
	Project string

	// ReviewerID is an optional GUID used to submit approval votes (10) on EventApprove.
	ReviewerID string

	HTTPClient *http.Client
}

// AzureDevOps implements Provider and BaseResolver against Azure DevOps Git REST 7.1.
type AzureDevOps struct {
	baseURL    string
	project    string
	token      string
	bearer     bool
	reviewerID string
	bot        string
	client     *http.Client
}

// NewAzureDevOps constructs an Azure DevOps provider from opts.
func NewAzureDevOps(opts AzureDevOpsOptions) (*AzureDevOps, error) {
	tok := strings.TrimSpace(opts.Token)
	if tok == "" {
		return nil, errors.New("azuredevops: token is required (set NITPICK_AZURE_DEVOPS_TOKEN or SYSTEM_ACCESSTOKEN)")
	}
	base := strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	if base == "" {
		return nil, errors.New("azuredevops: base URL is required (e.g. https://dev.azure.com/myorg)")
	}
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	return &AzureDevOps{
		baseURL:    base,
		project:    strings.TrimSpace(opts.Project),
		token:      tok,
		bearer:     opts.Bearer,
		reviewerID: strings.TrimSpace(opts.ReviewerID),
		bot:        DefaultBotMarker,
		client:     client,
	}, nil
}

// Name implements Provider.
func (a *AzureDevOps) Name() string { return "azuredevops" }

// AzureDevOpsRefFromEnv derives a pull-request Ref from Azure Pipelines env vars.
func AzureDevOpsRefFromEnv(getenv func(string) string) (Ref, bool) {
	if getenv == nil {
		getenv = os.Getenv
	}
	proj := strings.TrimSpace(getenv("SYSTEM_TEAMPROJECT"))
	repo := strings.TrimSpace(getenv("BUILD_REPOSITORY_NAME"))
	prStr := strings.TrimSpace(getenv("SYSTEM_PULLREQUEST_PULLREQUESTID"))
	if proj == "" || repo == "" || prStr == "" {
		return Ref{}, false
	}
	num, err := strconv.Atoi(prStr)
	if err != nil || num <= 0 {
		return Ref{}, false
	}
	return Ref{
		Owner:  proj,
		Repo:   repo,
		Number: num,
		Head:   strings.TrimSpace(getenv("SYSTEM_PULLREQUEST_SOURCECOMMITID")),
	}, true
}

func (a *AzureDevOps) projectOf(ref Ref) string {
	if a.project != "" {
		return a.project
	}
	return ref.Owner
}

func (a *AzureDevOps) do(ctx context.Context, method, apiPath string, body any) ([]byte, int, error) {
	var r io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, 0, fmt.Errorf("azuredevops: encode request: %w", err)
		}
		r = bytes.NewReader(raw)
	}
	sep := "?"
	if strings.Contains(apiPath, "?") {
		sep = "&"
	}
	req, err := http.NewRequestWithContext(ctx, method, a.baseURL+apiPath+sep+"api-version="+azureDevOpsAPIVersion, r)
	if err != nil {
		return nil, 0, fmt.Errorf("azuredevops: build request: %w", err)
	}
	if a.bearer {
		req.Header.Set("Authorization", "Bearer "+a.token)
	} else {
		req.SetBasicAuth("", a.token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("azuredevops: %s %s: %w", method, apiPath, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 20<<20))
	if err != nil {
		return nil, resp.StatusCode, fmt.Errorf("azuredevops: read %s %s: %w", method, apiPath, err)
	}
	return data, resp.StatusCode, nil
}

func azureStatusErr(op string, status int, body []byte) error {
	switch status {
	case http.StatusNotFound:
		return fmt.Errorf("azuredevops: %s: %w", op, ErrNotFound)
	case http.StatusForbidden, http.StatusUnauthorized:
		return fmt.Errorf("azuredevops: %s: %w", op, ErrForbidden)
	default:
		msg := strings.TrimSpace(string(body))
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return fmt.Errorf("azuredevops: %s: HTTP %d: %s", op, status, msg)
	}
}

type azurePR struct {
	PullRequestID int    `json:"pullRequestId"`
	Title         string `json:"title"`
	Description   string `json:"description"`
	Status        string `json:"status"`
	IsDraft       bool   `json:"isDraft"`
	SourceRefName string `json:"sourceRefName"`
	TargetRefName string `json:"targetRefName"`
	CreatedBy     struct {
		UniqueName  string `json:"uniqueName"`
		DisplayName string `json:"displayName"`
	} `json:"createdBy"`
	LastMergeSourceCommit struct {
		CommitID string `json:"commitId"`
	} `json:"lastMergeSourceCommit"`
	LastMergeTargetCommit struct {
		CommitID string `json:"commitId"`
	} `json:"lastMergeTargetCommit"`
	ForkSource *struct {
		Repository struct {
			ID      string `json:"id"`
			Project struct {
				Name string `json:"name"`
			} `json:"project"`
		} `json:"repository"`
	} `json:"forkSource"`
}

func (a *AzureDevOps) fetchPR(ctx context.Context, ref Ref) (*azurePR, error) {
	p := fmt.Sprintf("/%s/_apis/git/repositories/%s/pullrequests/%d",
		url.PathEscape(a.projectOf(ref)), url.PathEscape(ref.Repo), ref.Number)
	data, status, err := a.do(ctx, http.MethodGet, p, nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, azureStatusErr("get pull request", status, data)
	}
	var pr azurePR
	if err := json.Unmarshal(data, &pr); err != nil {
		return nil, fmt.Errorf("azuredevops: decode pull request: %w", err)
	}
	return &pr, nil
}

// PullRequest implements Provider.
func (a *AzureDevOps) PullRequest(ctx context.Context, ref Ref) (*PullRequest, error) {
	pr, err := a.fetchPR(ctx, ref)
	if err != nil {
		return nil, err
	}
	author := pr.CreatedBy.UniqueName
	if author == "" {
		author = pr.CreatedBy.DisplayName
	}
	baseRepo := a.projectOf(ref) + "/" + ref.Repo
	headRepo := baseRepo
	if pr.ForkSource != nil && pr.ForkSource.Repository.ID != "" {
		headRepo = "fork:" + pr.ForkSource.Repository.ID
	}
	return &PullRequest{
		Number:   pr.PullRequestID,
		Title:    pr.Title,
		Body:     pr.Description,
		Author:   author,
		BaseRef:  strings.TrimPrefix(pr.TargetRefName, "refs/heads/"),
		BaseSHA:  pr.LastMergeTargetCommit.CommitID,
		HeadRef:  strings.TrimPrefix(pr.SourceRefName, "refs/heads/"),
		HeadSHA:  pr.LastMergeSourceCommit.CommitID,
		BaseRepo: baseRepo,
		HeadRepo: headRepo,
		Draft:    pr.IsDraft,
		Closed:   pr.Status != "" && pr.Status != "active",
	}, nil
}

// BaseRevision implements BaseResolver.
func (a *AzureDevOps) BaseRevision(ctx context.Context, ref Ref) (string, error) {
	if base := strings.TrimSpace(ref.Base); base != "" {
		return base, nil
	}
	pr, err := a.fetchPR(ctx, ref)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(pr.LastMergeTargetCommit.CommitID) == "" {
		return "", fmt.Errorf("azuredevops: %w", ErrNoBaseRevision)
	}
	return pr.LastMergeTargetCommit.CommitID, nil
}

func (a *AzureDevOps) itemContent(ctx context.Context, project, repo, rev, filePath string) ([]byte, error) {
	norm := "/" + strings.TrimLeft(filePath, "/")
	p := fmt.Sprintf("/%s/_apis/git/repositories/%s/items?path=%s&versionDescriptor.version=%s&versionDescriptor.versionType=commit&includeContent=true",
		url.PathEscape(project), url.PathEscape(repo), url.QueryEscape(norm), url.QueryEscape(rev))
	data, status, err := a.do(ctx, http.MethodGet, p, nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, azureStatusErr("get item content", status, data)
	}
	return data, nil
}

// FileContent implements Provider.
func (a *AzureDevOps) FileContent(ctx context.Context, ref Ref, filePath string) ([]byte, error) {
	project := a.projectOf(ref)
	repo := ref.Repo
	rev := strings.TrimSpace(ref.Head)
	if rev == "" && ref.Number > 0 {
		pr, err := a.fetchPR(ctx, ref)
		if err != nil {
			return nil, err
		}
		rev = pr.LastMergeSourceCommit.CommitID
		if pr.ForkSource != nil && pr.ForkSource.Repository.ID != "" {
			repo = pr.ForkSource.Repository.ID
			if pr.ForkSource.Repository.Project.Name != "" {
				project = pr.ForkSource.Repository.Project.Name
			}
		}
	}
	return a.itemContent(ctx, project, repo, rev, filePath)
}

// Diff implements Provider by reading the latest pull request iteration's
// changed entries and assembling unified diff patches from base and head blobs.
func (a *AzureDevOps) Diff(ctx context.Context, ref Ref) ([]byte, error) {
	pr, err := a.fetchPR(ctx, ref)
	if err != nil {
		return nil, err
	}
	proj := url.PathEscape(a.projectOf(ref))
	repo := url.PathEscape(ref.Repo)

	iterPath := fmt.Sprintf("/%s/_apis/git/repositories/%s/pullrequests/%d/iterations", proj, repo, ref.Number)
	iterData, status, err := a.do(ctx, http.MethodGet, iterPath, nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, azureStatusErr("list iterations", status, iterData)
	}
	var iters struct {
		Value []struct {
			ID int `json:"id"`
		} `json:"value"`
	}
	if err := json.Unmarshal(iterData, &iters); err != nil {
		return nil, fmt.Errorf("azuredevops: decode iterations: %w", err)
	}
	if len(iters.Value) == 0 {
		return nil, nil
	}
	lastIter := iters.Value[len(iters.Value)-1].ID

	type changeEntry struct {
		ChangeType   string `json:"changeType"`
		OriginalPath string `json:"originalPath"`
		Item         struct {
			Path          string `json:"path"`
			GitObjectType string `json:"gitObjectType"`
		} `json:"item"`
	}
	var allEntries []changeEntry
	skip := 0
	for page := 0; ; page++ {
		if page >= azureMaxChangePages {
			return nil, fmt.Errorf("azuredevops: iteration changes exceeded %d pages", azureMaxChangePages)
		}
		chPath := fmt.Sprintf("/%s/_apis/git/repositories/%s/pullrequests/%d/iterations/%d/changes?$top=%d&$skip=%d",
			proj, repo, ref.Number, lastIter, azureChangePageSize, skip)
		chData, status, err := a.do(ctx, http.MethodGet, chPath, nil)
		if err != nil {
			return nil, err
		}
		if status != http.StatusOK {
			return nil, azureStatusErr("list iteration changes", status, chData)
		}
		var pageResp struct {
			ChangeEntries []changeEntry `json:"changeEntries"`
			NextTop       int           `json:"nextTop"`
			NextSkip      int           `json:"nextSkip"`
		}
		if err := json.Unmarshal(chData, &pageResp); err != nil {
			return nil, fmt.Errorf("azuredevops: decode iteration changes: %w", err)
		}
		allEntries = append(allEntries, pageResp.ChangeEntries...)
		if pageResp.NextSkip <= skip || pageResp.NextTop <= 0 {
			break
		}
		skip = pageResp.NextSkip
	}

	var out bytes.Buffer
	baseProject := a.projectOf(ref)
	baseRepo := ref.Repo
	baseRev := pr.LastMergeTargetCommit.CommitID

	headProject := baseProject
	headRepo := baseRepo
	headRev := pr.LastMergeSourceCommit.CommitID
	if pr.ForkSource != nil && pr.ForkSource.Repository.ID != "" {
		headRepo = pr.ForkSource.Repository.ID
		if pr.ForkSource.Repository.Project.Name != "" {
			headProject = pr.ForkSource.Repository.Project.Name
		}
	}

	for _, ce := range allEntries {
		if strings.EqualFold(ce.Item.GitObjectType, "tree") {
			continue
		}
		filePath := strings.TrimLeft(ce.Item.Path, "/")
		if filePath == "" {
			continue
		}
		origPath := strings.TrimLeft(ce.OriginalPath, "/")
		if origPath == "" {
			origPath = filePath
		}
		var oldText, newText []byte
		ct := strings.ToLower(ce.ChangeType)
		if ct != "add" && baseRev != "" {
			b, err := a.itemContent(ctx, baseProject, baseRepo, baseRev, origPath)
			if err != nil && !errors.Is(err, ErrNotFound) {
				return nil, fmt.Errorf("azuredevops: fetch base %s: %w", origPath, err)
			}
			oldText = b
		}
		if ct != "delete" && headRev != "" {
			b, err := a.itemContent(ctx, headProject, headRepo, headRev, filePath)
			if err != nil && !errors.Is(err, ErrNotFound) {
				return nil, fmt.Errorf("azuredevops: fetch head %s: %w", filePath, err)
			}
			newText = b
		}
		writeSyntheticUnifiedDiff(&out, origPath, filePath, ct, oldText, newText)
	}
	return out.Bytes(), nil
}

func writeSyntheticUnifiedDiff(out *bytes.Buffer, oldPath, newPath, changeType string, oldBytes, newBytes []byte) {
	oldLines := splitDiffLines(oldBytes)
	newLines := splitDiffLines(newBytes)
	switch changeType {
	case "add":
		fmt.Fprintf(out, "diff --git a/%s b/%s\n", newPath, newPath)
		out.WriteString("new file mode 100644\n--- /dev/null\n")
		fmt.Fprintf(out, "+++ b/%s\n", newPath)
		if len(newLines) > 0 {
			fmt.Fprintf(out, "@@ -0,0 +1,%d @@\n", len(newLines))
			for _, l := range newLines {
				out.WriteByte('+')
				out.WriteString(l)
				out.WriteByte('\n')
			}
		}
	case "delete":
		fmt.Fprintf(out, "diff --git a/%s b/%s\n", oldPath, oldPath)
		out.WriteString("deleted file mode 100644\n")
		fmt.Fprintf(out, "--- a/%s\n+++ /dev/null\n", oldPath)
		if len(oldLines) > 0 {
			fmt.Fprintf(out, "@@ -1,%d +0,0 @@\n", len(oldLines))
			for _, l := range oldLines {
				out.WriteByte('-')
				out.WriteString(l)
				out.WriteByte('\n')
			}
		}
	default:
		// Trim shared prefix/suffix so only the changed span is emitted.
		pre := 0
		for pre < len(oldLines) && pre < len(newLines) && oldLines[pre] == newLines[pre] {
			pre++
		}
		suf := 0
		for suf < len(oldLines)-pre && suf < len(newLines)-pre && oldLines[len(oldLines)-1-suf] == newLines[len(newLines)-1-suf] {
			suf++
		}
		oldMid := oldLines[pre : len(oldLines)-suf]
		newMid := newLines[pre : len(newLines)-suf]
		if len(oldMid) == 0 && len(newMid) == 0 && oldPath == newPath {
			return
		}
		fmt.Fprintf(out, "diff --git a/%s b/%s\n", oldPath, newPath)
		if oldPath != newPath {
			fmt.Fprintf(out, "rename from %s\nrename to %s\n", oldPath, newPath)
		}
		fmt.Fprintf(out, "--- a/%s\n+++ b/%s\n", oldPath, newPath)
		if len(oldMid) == 0 && len(newMid) == 0 {
			return
		}
		fmt.Fprintf(out, "@@ -%d,%d +%d,%d @@\n", pre+1, len(oldMid), pre+1, len(newMid))
		for _, l := range oldMid {
			out.WriteByte('-')
			out.WriteString(l)
			out.WriteByte('\n')
		}
		for _, l := range newMid {
			out.WriteByte('+')
			out.WriteString(l)
			out.WriteByte('\n')
		}
	}
}

func splitDiffLines(b []byte) []string {
	if len(b) == 0 {
		return nil
	}
	s := strings.TrimSuffix(string(b), "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// PublishReview implements Provider by creating inline and summary pull request
// threads, and optionally recording an approval vote when ReviewerID is configured.
func (a *AzureDevOps) PublishReview(ctx context.Context, ref Ref, review Review) error {
	basePath := fmt.Sprintf("/%s/_apis/git/repositories/%s/pullrequests/%d",
		url.PathEscape(a.projectOf(ref)), url.PathEscape(ref.Repo), ref.Number)

	for _, c := range review.Comments {
		body := stripMarkers(c.Body)
		if fp := fingerprintMarker(c.Fingerprint, c.Class); fp != "" {
			body += "\n\n" + fp
		}
		if sev := severityMarker(c.Severity); sev != "" {
			body += "\n" + sev
		}
		body += "\n" + a.bot

		tc := map[string]any{
			"filePath": "/" + strings.TrimLeft(c.Path, "/"),
		}
		startLine := c.StartLine
		if startLine <= 0 {
			startLine = c.Line
		}
		if c.Side == SideLeft {
			tc["leftFileStart"] = map[string]int{"line": startLine, "offset": 1}
			tc["leftFileEnd"] = map[string]int{"line": c.Line, "offset": 1}
		} else {
			tc["rightFileStart"] = map[string]int{"line": startLine, "offset": 1}
			tc["rightFileEnd"] = map[string]int{"line": c.Line, "offset": 1}
		}
		data, status, err := a.do(ctx, http.MethodPost, basePath+"/threads", map[string]any{
			"comments":      []map[string]any{{"parentCommentId": 0, "content": body, "commentType": 1}},
			"status":        1,
			"threadContext": tc,
		})
		if err != nil {
			return err
		}
		if status < 200 || status >= 300 {
			return azureStatusErr("post inline thread", status, data)
		}
	}

	if summary := strings.TrimSpace(stripMarkers(review.Summary)); summary != "" {
		data, status, err := a.do(ctx, http.MethodPost, basePath+"/threads", map[string]any{
			"comments": []map[string]any{{"parentCommentId": 0, "content": summary + "\n" + a.bot, "commentType": 1}},
			"status":   4,
		})
		if err != nil {
			return err
		}
		if status < 200 || status >= 300 {
			return azureStatusErr("post summary thread", status, data)
		}
	}

	if review.Event == EventApprove && a.reviewerID != "" {
		want := strings.TrimSpace(review.Head)
		if want == "" {
			want = strings.TrimSpace(ref.Head)
		}
		if want == "" {
			return errors.New("azuredevops: approval requires a reviewed commit")
		}
		pr, err := a.fetchPR(ctx, ref)
		if err != nil {
			return err
		}
		if strings.TrimSpace(pr.LastMergeSourceCommit.CommitID) == "" || !strings.EqualFold(pr.LastMergeSourceCommit.CommitID, want) {
			return fmt.Errorf("azuredevops: approval: %w", ErrHeadMoved)
		}
		data, status, err := a.do(ctx, http.MethodPut, basePath+"/reviewers/"+url.PathEscape(a.reviewerID), map[string]int{
			"vote": 10,
		})
		if err != nil {
			return err
		}
		if status < 200 || status >= 300 {
			return azureStatusErr("approve pull request", status, data)
		}
	}
	return nil
}
