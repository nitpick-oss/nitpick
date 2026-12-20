package insights

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nitpick-oss/nitpick/internal/skillsmcp"
	"github.com/nitpick-oss/nitpick/plugins"
)

type callerKey struct{}

var (
	insightsSkillsOnce  sync.Once
	insightsSkillsFull  *skillsmcp.Catalog
	insightsSkillsRead  *skillsmcp.Catalog
	insightsSkillsError error
)

func loadInsightsSkills() (*skillsmcp.Catalog, *skillsmcp.Catalog, error) {
	insightsSkillsOnce.Do(func() {
		full, err := skillsmcp.New(plugins.InsightsSkills, plugins.InsightsSkillsRoot)
		if err != nil {
			insightsSkillsError = err
			return
		}
		read, err := full.Subset("find-hotspots")
		if err != nil {
			insightsSkillsError = err
			return
		}
		insightsSkillsFull = full
		insightsSkillsRead = read
	})
	return insightsSkillsFull, insightsSkillsRead, insightsSkillsError
}

func (c *Component) skillsFor(who caller) *skillsmcp.Catalog {
	full, read, err := loadInsightsSkills()
	if err != nil {
		c.log.Warn("insights MCP skills could not be loaded", "error", err)
		return nil
	}
	if who.Write {
		return full
	}
	return read
}

// mcpHandler serves the insights tools over streamable HTTP, so an agent can
// ask the server where the bugs are and report a review it ran.
//
// It is stateless on purpose. Each request is authenticated by its own bearer
// token and gets a server built for that caller, so what a caller may do never
// depends on state left by an earlier request, and a read token has no
// submit_review tool to find.
func (c *Component) mcpHandler() http.Handler {
	h := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		who, _ := r.Context().Value(callerKey{}).(caller)
		return c.mcpServer(who)
	}, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		who, ok := c.need(w, r, false)
		if !ok {
			return
		}
		next := http.Handler(h)
		if cat := c.skillsFor(who); cat != nil {
			next = cat.Handler(h)
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), callerKey{}, who)))
	})
}

// Window is what every read tool takes.
type Window struct {
	Repo string `json:"repo,omitempty" jsonschema:"limit to one repository, as the repo field of a review names it"`
	Days int    `json:"days,omitempty" jsonschema:"how many days back to look, 1 to 365; default 30"`
}

// HotspotsInput is the input of list_hotspots.
type HotspotsInput struct {
	Window
	Limit  int    `json:"limit,omitempty" jsonschema:"most files to return, 1 to 500; default 20"`
	Cursor string `json:"cursor,omitempty" jsonschema:"next_cursor from the previous page"`
}

// FindingsInput is the input of list_findings.
type FindingsInput struct {
	Window
	Path        string `json:"path,omitempty" jsonschema:"a file, or a directory when it ends in /"`
	Class       string `json:"class,omitempty" jsonschema:"only findings of this class, such as bug or security"`
	MinSeverity string `json:"min_severity,omitempty" jsonschema:"nit, info, warning, error or critical"`
	Limit       int    `json:"limit,omitempty" jsonschema:"most findings to return, 1 to 500; default 50"`
	Cursor      string `json:"cursor,omitempty" jsonschema:"next_cursor from the previous page"`
}

// ReviewInput is the input of get_review.
type ReviewInput struct {
	ID string `json:"id" jsonschema:"a review id from list_findings"`
}

// Output shapes. Each tool returns one of these, so tools/list publishes an
// outputSchema and a client can read structuredContent without parsing text.

// OverviewOutput is the result of get_overview.
type OverviewOutput struct {
	Overview Overview `json:"overview"`
	Series   []Point  `json:"series"`
}

// HotspotsOutput is the result of list_hotspots. Total counts every matching
// file, so a list cut at the limit is not mistaken for all of them.
type HotspotsOutput struct {
	Hotspots   []Hotspot `json:"hotspots"`
	Total      int       `json:"total"`
	NextCursor string    `json:"next_cursor,omitempty" jsonschema:"pass as cursor to read the next page; absent on the last page"`
}

// FindingsOutput is the result of list_findings.
type FindingsOutput struct {
	Findings   []FindingRow `json:"findings"`
	Total      int          `json:"total"`
	NextCursor string       `json:"next_cursor,omitempty" jsonschema:"pass as cursor to read the next page; absent on the last page"`
}

// SubmittedOutput is the result of submit_review.
type SubmittedOutput struct {
	ID        string `json:"id"`
	Findings  int    `json:"findings"`
	Truncated int    `json:"truncated"`
}

// readOnly marks a tool that changes nothing and reaches nothing outside the
// hub's own store, which lets a host run it without asking.
func readOnly(title string) *mcp.ToolAnnotations {
	closed := false
	return &mcp.ToolAnnotations{Title: title, ReadOnlyHint: true, OpenWorldHint: &closed}
}

const mcpInstructions = "Findings that nitpick reviews reported, by repository and file.\n" +
	"- Where do bugs keep appearing: list_hotspots.\n" +
	"- What are the findings in a file, class or severity: list_findings.\n" +
	"- How is a repository doing overall, or how many reviews did not finish: get_overview.\n" +
	"- Everything one run found and why it stopped: get_review, with an id from list_findings.\n" +
	"Lists carry total and next_cursor; pass next_cursor back as cursor for the next page."

func (c *Component) mcpServer(who caller) *mcp.Server {
	opts := &mcp.ServerOptions{Instructions: mcpInstructions}
	cat := c.skillsFor(who)
	if cat != nil {
		opts = skillsmcp.Options(opts)
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "nitpick-insights", Title: "nitpick insights", Version: "1"}, opts)
	if cat != nil {
		cat.Register(s)
	}
	mcp.AddTool(s, &mcp.Tool{Name: "get_overview", Title: "Overview of a window", Annotations: readOnly("Overview of a window"),
		Description: "Counts of reviews, findings and repositories in a window, how many reviews did not finish, and a per-day series. Start here for a repository's health. To read the findings themselves use list_findings."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in Window) (*mcp.CallToolResult, OverviewOutput, error) {
			q, err := c.window(in)
			if err != nil {
				return nil, OverviewOutput{}, err
			}
			v, err := c.store.View(ctx, q)
			if err != nil {
				return nil, OverviewOutput{}, err
			}
			series := v.Series(q)
			if series == nil {
				series = []Point{}
			}
			return nil, OverviewOutput{Overview: v.Overview(q), Series: series}, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "list_hotspots", Title: "Files where findings cluster", Annotations: readOnly("Files where findings cluster"),
		Description: "Files ranked by how many findings, how severe and how recent. Trend compares the window with the one before it. Use it to choose where to look; it does not return the findings, list_findings does."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in HotspotsInput) (*mcp.CallToolResult, HotspotsOutput, error) {
			q, err := c.window(in.Window)
			if err != nil {
				return nil, HotspotsOutput{}, err
			}
			n, err := capLimit(in.Limit, 20)
			if err != nil {
				return nil, HotspotsOutput{}, err
			}
			off, as, err := readCursor(in.Cursor)
			if err != nil {
				return nil, HotspotsOutput{}, err
			}
			q = asOf(q, as)
			v, err := c.store.View(ctx, q)
			if err != nil {
				return nil, HotspotsOutput{}, err
			}
			rows, next := cutPage(v.Hotspots(q), off, n, q.Now)
			return nil, HotspotsOutput{Hotspots: rows, Total: next.total, NextCursor: next.cursor}, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "list_findings", Title: "Findings from reviews", Annotations: readOnly("Findings from reviews"),
		Description: "Findings from reviews, newest first. total says how many matched, so a cut-short list is not mistaken for all of them. Filter by path, class or min_severity. For the findings of one run use get_review."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in FindingsInput) (*mcp.CallToolResult, FindingsOutput, error) {
			q, err := c.window(in.Window)
			if err != nil {
				return nil, FindingsOutput{}, err
			}
			n, err := capLimit(in.Limit, 50)
			if err != nil {
				return nil, FindingsOutput{}, err
			}
			off, as, err := readCursor(in.Cursor)
			if err != nil {
				return nil, FindingsOutput{}, err
			}
			q = asOf(q, as)
			if in.MinSeverity != "" && rank(in.MinSeverity) < 0 {
				return nil, FindingsOutput{}, fmt.Errorf("min_severity must be one of %s", strings.Join(Severities, ", "))
			}
			v, err := c.store.View(ctx, q)
			if err != nil {
				return nil, FindingsOutput{}, err
			}
			rows, next := cutPage(v.AllFindings(FindingQuery{Query: q, Path: in.Path, Class: in.Class, MinSeverity: in.MinSeverity}), off, n, q.Now)
			return nil, FindingsOutput{Findings: rows, Total: next.total, NextCursor: next.cursor}, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "get_review", Title: "One review", Annotations: readOnly("One review"),
		Description: "One review with all its findings, and why it did not finish if it did not. Takes an id from list_findings; it cannot search."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in ReviewInput) (*mcp.CallToolResult, Review, error) {
			rv, ok, err := c.store.Review(ctx, in.ID)
			if err != nil {
				return nil, Review{}, err
			}
			if !ok {
				return nil, Review{}, errors.New("no such review: pass an id from list_findings")
			}
			if rv.Findings == nil {
				rv.Findings = []Finding{}
			}
			return nil, rv, nil
		})
	if who.Write {
		open, notDestructive := true, false
		mcp.AddTool(s, &mcp.Tool{Name: "submit_review", Title: "Report a review that ran",
			Annotations: &mcp.ToolAnnotations{Title: "Report a review that ran", DestructiveHint: &notDestructive, IdempotentHint: true, OpenWorldHint: &open},
			Description: "Report a review that ran, as `nitpick review -format json` printed it. The same review sent twice is kept once. It adds to the hub's record and changes nothing already there."},
			func(ctx context.Context, _ *mcp.CallToolRequest, in Submission) (*mcp.CallToolResult, SubmittedOutput, error) {
				kept, err := c.store.Add(ctx, in.Review(who.Name))
				if err != nil {
					return nil, SubmittedOutput{}, err
				}
				if in.Report.Packages != nil || in.Report.Vulnerabilities != nil {
					if _, _, invErr := c.store.ReplaceRepoInventory(
						ctx, kept.Repo, kept.ID,
						in.Report.Packages, in.Report.Packages != nil,
						in.Report.Vulnerabilities, in.Report.Vulnerabilities != nil,
						kept.At,
					); invErr != nil {
						c.log.Warn("insights: update inventory from mcp review", "repo", kept.Repo, "error", invErr)
					} else if in.Report.Packages != nil {
						if _, relErr := c.store.DeriveAndStoreRelationships(ctx, kept.Repo, in.Report.Packages, kept.At); relErr != nil {
							c.log.Warn("insights: derive relationships from mcp review", "repo", kept.Repo, "error", relErr)
						}
					}
				}
				if in.Report.Policy != nil {
					pol := *in.Report.Policy
					pol.Repo = kept.Repo
					pol.ReviewID = kept.ID
					if _, polErr := c.store.UpsertRepoPolicy(ctx, pol, kept.At); polErr != nil {
						c.log.Warn("insights: update policy from mcp review", "repo", kept.Repo, "error", polErr)
					}
				}
				return nil, SubmittedOutput{ID: kept.ID, Findings: len(kept.Findings), Truncated: kept.Truncated}, nil
			})
	}
	return s
}

// pageTail is where a page stopped: how many matched, and the cursor to resume.
type pageTail struct {
	total  int
	cursor string
}

// cutPage cuts one page from a fully sorted list. It never returns a nil
// slice, because a nil one is encoded as null and fails the tool's own
// outputSchema, which turns "nothing matched" into an error.
func cutPage[T any](all []T, off, n int, as time.Time) ([]T, pageTail) {
	end := pageTail{total: len(all)}
	if off > len(all) {
		off = len(all)
	}
	rows := all[off:]
	if len(rows) > n {
		rows = rows[:n]
		end.cursor = writeCursor(off+n, as)
	}
	if rows == nil {
		rows = []T{}
	}
	return rows, end
}

// writeCursor encodes where the next page starts and the instant the first
// page was computed at. Hotspot scores decay with age and the window slides
// with the clock, so a page read later at a later "now" could drop a file or
// repeat one. Reading every page as of the first page's instant keeps the walk
// over one list. A review stored after that instant is excluded from the walk.
func writeCursor(off int, as time.Time) string {
	return base64.RawURLEncoding.EncodeToString([]byte("o" + strconv.Itoa(off) + "@" + strconv.FormatInt(as.Unix(), 10)))
}

// readCursor returns the offset a cursor names and the instant to compute the
// list at. The zero time means no cursor, so the caller uses the clock.
func readCursor(c string) (off int, as time.Time, err error) {
	if c == "" {
		return 0, time.Time{}, nil
	}
	bad := errors.New("cursor is not one this server returned: use next_cursor from the previous page")
	b, derr := base64.RawURLEncoding.DecodeString(c)
	rest, ok := strings.CutPrefix(string(b), "o")
	offText, atText, found := strings.Cut(rest, "@")
	if derr != nil || !ok || !found {
		return 0, time.Time{}, bad
	}
	off, oerr := strconv.Atoi(offText)
	at, aerr := strconv.ParseInt(atText, 10, 64)
	if oerr != nil || aerr != nil || off < 0 || at <= 0 {
		return 0, time.Time{}, bad
	}
	return off, time.Unix(at, 0).UTC(), nil
}

// asOf pins a query to the instant a cursor was issued at.
func asOf(q Query, as time.Time) Query {
	if !as.IsZero() {
		q.Now = as
	}
	return q
}

func (c *Component) window(in Window) (Query, error) {
	q := Query{Now: c.now().UTC(), Days: 30, Repo: in.Repo}
	if in.Days != 0 {
		if in.Days < 1 || in.Days > MaxDays {
			return q, fmt.Errorf("days must be a whole number from 1 to %d", MaxDays)
		}
		q.Days = in.Days
	}
	return q, nil
}

func capLimit(n, def int) (int, error) {
	switch {
	case n == 0:
		return def, nil
	case n < 1 || n > 500:
		return 0, errors.New("limit must be a whole number from 1 to 500")
	}
	return n, nil
}

// MCPToolInfo describes one insights MCP tool for the hub UI.
type MCPToolInfo struct {
	Name          string `json:"name"`
	Title         string `json:"title"`
	Description   string `json:"description"`
	ReadOnly      bool   `json:"read_only"`
	Idempotent    bool   `json:"idempotent"`
	RequiresWrite bool   `json:"requires_write"`
}

// MCPSkillInfo describes one SEP-2640 skill served by the hub's MCP endpoint.
type MCPSkillInfo struct {
	Name          string   `json:"name"`
	URI           string   `json:"uri"`
	Description   string   `json:"description"`
	RequiresWrite bool     `json:"requires_write"`
	Resources     []string `json:"resources"`
}

// MCPInfo is returned by GET /v1/insights/mcp so the hub UI displays live
// endpoint metadata, tools and skills without duplicating them in TypeScript.
type MCPInfo struct {
	Endpoint     string         `json:"endpoint"`
	Extension    string         `json:"extension"`
	Instructions string         `json:"instructions"`
	Tools        []MCPToolInfo  `json:"tools"`
	Skills       []MCPSkillInfo `json:"skills"`
}

func (c *Component) mcpInfo(w http.ResponseWriter, r *http.Request) {
	if _, ok := c.need(w, r, false); !ok {
		return
	}
	tools := []MCPToolInfo{
		{
			Name:        "get_overview",
			Title:       "Overview of a window",
			Description: "Counts of reviews, findings and repositories in a window, how many reviews did not finish, and a per-day series.",
			ReadOnly:    true,
		},
		{
			Name:        "list_hotspots",
			Title:       "Files where findings cluster",
			Description: "Files ranked by how many findings, how severe and how recent, with trend and cursor pagination.",
			ReadOnly:    true,
		},
		{
			Name:        "list_findings",
			Title:       "Findings from reviews",
			Description: "Findings from reviews, newest first, filtered by path, class or min_severity with cursor pagination.",
			ReadOnly:    true,
		},
		{
			Name:        "get_review",
			Title:       "One review",
			Description: "One review with all its findings, and why it did not finish if it did not.",
			ReadOnly:    true,
		},
		{
			Name:          "submit_review",
			Title:         "Report a review that ran",
			Description:   "Report a review that ran, as `nitpick review -format json` printed it. Idempotent per review.",
			Idempotent:    true,
			RequiresWrite: true,
		},
	}
	skills := []MCPSkillInfo{}
	if full, read, err := loadInsightsSkills(); err == nil {
		readURIs := map[string]bool{}
		for _, sk := range read.Skills() {
			readURIs[sk.URI] = true
		}
		for _, sk := range full.Skills() {
			name, _ := sk.Frontmatter["name"].(string)
			desc, _ := sk.Frontmatter["description"].(string)
			res := make([]string, len(sk.Resources))
			for i, f := range sk.Resources {
				res[i] = f.URI
			}
			skills = append(skills, MCPSkillInfo{
				Name:          name,
				URI:           sk.URI,
				Description:   desc,
				RequiresWrite: !readURIs[sk.URI],
				Resources:     res,
			})
		}
	}
	writeJSON(w, http.StatusOK, MCPInfo{
		Endpoint:     "/mcp",
		Extension:    skillsmcp.Extension,
		Instructions: mcpInstructions,
		Tools:        tools,
		Skills:       skills,
	})
}
