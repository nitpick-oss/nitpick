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

const defaultBitbucketBaseURL = "https://api.bitbucket.org/2.0"

// BitbucketOptions configures a Bitbucket Cloud REST 2.0 provider.
type BitbucketOptions struct {
	// Token is a Bitbucket repository/workspace/project access token (Bearer).
	Token string

	// Username and AppPassword support Bitbucket HTTP Basic authentication
	// when Token is empty.
	Username    string
	AppPassword string

	// BaseURL overrides the API root (default: https://api.bitbucket.org/2.0).
	BaseURL string

	HTTPClient *http.Client
}

// Bitbucket implements Provider and BaseResolver against Bitbucket Cloud REST 2.0.
type Bitbucket struct {
	baseURL  string
	token    string
	username string
	password string
	bot      string
	client   *http.Client
}

// NewBitbucket builds a Bitbucket Cloud provider from opts.
func NewBitbucket(opts BitbucketOptions) (*Bitbucket, error) {
	tok := strings.TrimSpace(opts.Token)
	user := strings.TrimSpace(opts.Username)
	pass := strings.TrimSpace(opts.AppPassword)
	if tok == "" && (user == "" || pass == "") {
		return nil, errors.New("bitbucket: set NITPICK_BITBUCKET_TOKEN or NITPICK_BITBUCKET_USERNAME + NITPICK_BITBUCKET_APP_PASSWORD")
	}
	base := strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	if base == "" {
		base = defaultBitbucketBaseURL
	}
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	return &Bitbucket{
		baseURL:  base,
		token:    tok,
		username: user,
		password: pass,
		bot:      DefaultBotMarker,
		client:   client,
	}, nil
}

// Name implements Provider.
func (b *Bitbucket) Name() string { return "bitbucket" }

// BitbucketRefFromEnv derives a pull-request Ref from Bitbucket Pipelines env vars.
func BitbucketRefFromEnv(getenv func(string) string) (Ref, bool) {
	if getenv == nil {
		getenv = os.Getenv
	}
	ws := strings.TrimSpace(getenv("BITBUCKET_WORKSPACE"))
	slug := strings.TrimSpace(getenv("BITBUCKET_REPO_SLUG"))
	prStr := strings.TrimSpace(getenv("BITBUCKET_PR_ID"))
	if ws == "" || slug == "" || prStr == "" {
		return Ref{}, false
	}
	num, err := strconv.Atoi(prStr)
	if err != nil || num <= 0 {
		return Ref{}, false
	}
	return Ref{
		Owner:  ws,
		Repo:   slug,
		Number: num,
		Head:   strings.TrimSpace(getenv("BITBUCKET_COMMIT")),
	}, true
}

func (b *Bitbucket) do(ctx context.Context, method, apiPath string, body any) ([]byte, int, error) {
	var r io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, 0, fmt.Errorf("bitbucket: encode request: %w", err)
		}
		r = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, b.baseURL+apiPath, r)
	if err != nil {
		return nil, 0, fmt.Errorf("bitbucket: build request: %w", err)
	}
	if b.token != "" {
		req.Header.Set("Authorization", "Bearer "+b.token)
	} else {
		req.SetBasicAuth(b.username, b.password)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := b.client.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("bitbucket: %s %s: %w", method, apiPath, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 20<<20))
	if err != nil {
		return nil, resp.StatusCode, fmt.Errorf("bitbucket: read %s %s: %w", method, apiPath, err)
	}
	return data, resp.StatusCode, nil
}

func bitbucketStatusErr(op string, status int, body []byte) error {
	switch status {
	case http.StatusNotFound:
		return fmt.Errorf("bitbucket: %s: %w", op, ErrNotFound)
	case http.StatusForbidden, http.StatusUnauthorized:
		return fmt.Errorf("bitbucket: %s: %w", op, ErrForbidden)
	default:
		msg := strings.TrimSpace(string(body))
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return fmt.Errorf("bitbucket: %s: HTTP %d: %s", op, status, msg)
	}
}

type bitbucketPR struct {
	ID          int    `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	State       string `json:"state"`
	Draft       bool   `json:"draft"`
	Author      struct {
		Nickname    string `json:"nickname"`
		DisplayName string `json:"display_name"`
	} `json:"author"`
	Source struct {
		Branch     struct{ Name string } `json:"branch"`
		Commit     struct{ Hash string } `json:"commit"`
		Repository struct {
			FullName string `json:"full_name"`
		} `json:"repository"`
	} `json:"source"`
	Destination struct {
		Branch     struct{ Name string } `json:"branch"`
		Commit     struct{ Hash string } `json:"commit"`
		Repository struct {
			FullName string `json:"full_name"`
		} `json:"repository"`
	} `json:"destination"`
}

func (b *Bitbucket) fetchPR(ctx context.Context, ref Ref) (*bitbucketPR, error) {
	p := fmt.Sprintf("/repositories/%s/%s/pullrequests/%d",
		url.PathEscape(ref.Owner), url.PathEscape(ref.Repo), ref.Number)
	data, status, err := b.do(ctx, http.MethodGet, p, nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, bitbucketStatusErr("get pull request", status, data)
	}
	var pr bitbucketPR
	if err := json.Unmarshal(data, &pr); err != nil {
		return nil, fmt.Errorf("bitbucket: decode pull request: %w", err)
	}
	return &pr, nil
}

// PullRequest implements Provider.
func (b *Bitbucket) PullRequest(ctx context.Context, ref Ref) (*PullRequest, error) {
	pr, err := b.fetchPR(ctx, ref)
	if err != nil {
		return nil, err
	}
	author := pr.Author.Nickname
	if author == "" {
		author = pr.Author.DisplayName
	}
	baseRepo := pr.Destination.Repository.FullName
	if baseRepo == "" {
		baseRepo = ref.Owner + "/" + ref.Repo
	}
	headRepo := pr.Source.Repository.FullName
	if headRepo == "" {
		headRepo = baseRepo
	}
	return &PullRequest{
		Number:   pr.ID,
		Title:    pr.Title,
		Body:     pr.Description,
		Author:   author,
		BaseRef:  pr.Destination.Branch.Name,
		BaseSHA:  pr.Destination.Commit.Hash,
		HeadRef:  pr.Source.Branch.Name,
		HeadSHA:  pr.Source.Commit.Hash,
		BaseRepo: baseRepo,
		HeadRepo: headRepo,
		Draft:    pr.Draft,
		Closed:   pr.State != "" && pr.State != "OPEN",
	}, nil
}

// BaseRevision implements BaseResolver.
func (b *Bitbucket) BaseRevision(ctx context.Context, ref Ref) (string, error) {
	if base := strings.TrimSpace(ref.Base); base != "" {
		return base, nil
	}
	pr, err := b.fetchPR(ctx, ref)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(pr.Destination.Commit.Hash) == "" {
		return "", fmt.Errorf("bitbucket: %w", ErrNoBaseRevision)
	}
	return pr.Destination.Commit.Hash, nil
}

// Diff implements Provider.
func (b *Bitbucket) Diff(ctx context.Context, ref Ref) ([]byte, error) {
	p := fmt.Sprintf("/repositories/%s/%s/pullrequests/%d/diff",
		url.PathEscape(ref.Owner), url.PathEscape(ref.Repo), ref.Number)
	data, status, err := b.do(ctx, http.MethodGet, p, nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, bitbucketStatusErr("get diff", status, data)
	}
	return data, nil
}

// FileContent implements Provider.
func (b *Bitbucket) FileContent(ctx context.Context, ref Ref, filePath string) ([]byte, error) {
	rev := strings.TrimSpace(ref.Head)
	if rev == "" {
		pr, err := b.fetchPR(ctx, ref)
		if err != nil {
			return nil, err
		}
		rev = pr.Source.Commit.Hash
	}
	trimmed := strings.TrimLeft(filePath, "/")
	parts := strings.Split(trimmed, "/")
	for i, seg := range parts {
		parts[i] = url.PathEscape(seg)
	}
	p := fmt.Sprintf("/repositories/%s/%s/src/%s/%s",
		url.PathEscape(ref.Owner), url.PathEscape(ref.Repo), url.PathEscape(rev), strings.Join(parts, "/"))
	data, status, err := b.do(ctx, http.MethodGet, p, nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, bitbucketStatusErr("get file content", status, data)
	}
	return data, nil
}

// PublishReview implements Provider.
func (b *Bitbucket) PublishReview(ctx context.Context, ref Ref, review Review) error {
	basePath := fmt.Sprintf("/repositories/%s/%s/pullrequests/%d",
		url.PathEscape(ref.Owner), url.PathEscape(ref.Repo), ref.Number)

	for _, c := range review.Comments {
		body := stripMarkers(c.Body)
		if fp := fingerprintMarker(c.Fingerprint, c.Class); fp != "" {
			body += "\n\n" + fp
		}
		if sev := severityMarker(c.Severity); sev != "" {
			body += "\n" + sev
		}
		body += "\n" + b.bot

		inline := map[string]any{"path": c.Path}
		if c.Side == SideLeft {
			inline["from"] = c.Line
		} else {
			inline["to"] = c.Line
		}
		data, status, err := b.do(ctx, http.MethodPost, basePath+"/comments", map[string]any{
			"content": map[string]string{"raw": body},
			"inline":  inline,
		})
		if err != nil {
			return err
		}
		if status < 200 || status >= 300 {
			return bitbucketStatusErr("post inline comment", status, data)
		}
	}

	if summary := strings.TrimSpace(stripMarkers(review.Summary)); summary != "" {
		data, status, err := b.do(ctx, http.MethodPost, basePath+"/comments", map[string]any{
			"content": map[string]string{"raw": summary + "\n" + b.bot},
		})
		if err != nil {
			return err
		}
		if status < 200 || status >= 300 {
			return bitbucketStatusErr("post summary comment", status, data)
		}
	}

	if review.Event == EventApprove {
		want := strings.TrimSpace(review.Head)
		if want == "" {
			want = strings.TrimSpace(ref.Head)
		}
		if want == "" {
			return errors.New("bitbucket: approval requires a reviewed commit")
		}
		pr, err := b.fetchPR(ctx, ref)
		if err != nil {
			return err
		}
		if strings.TrimSpace(pr.Source.Commit.Hash) == "" || !strings.EqualFold(pr.Source.Commit.Hash, want) {
			return fmt.Errorf("bitbucket: approval: %w", ErrHeadMoved)
		}
		data, status, err := b.do(ctx, http.MethodPost, basePath+"/approve", nil)
		if err != nil {
			return err
		}
		if status < 200 || status >= 300 {
			return bitbucketStatusErr("approve pull request", status, data)
		}
	}
	return nil
}
