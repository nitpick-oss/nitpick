package insights

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type callerKey struct{}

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
		h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), callerKey{}, who)))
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

func (c *Component) mcpServer(who caller) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "nitpick-insights", Title: "nitpick insights", Version: "1"}, &mcp.ServerOptions{
		Instructions: "Findings that nitpick reviews reported, by repository and file.\n" +
			"- Where do bugs keep appearing: list_hotspots.\n" +
			"- What are the findings in a file, class or severity: list_findings.\n" +
			"- How is a repository doing overall, or how many reviews did not finish: get_overview.\n" +
			"- Everything one run found and why it stopped: get_review, with an id from list_findings.\n" +
			"Lists carry total and next_cursor; pass next_cursor back as cursor for the next page.",
	})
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
			return nil, OverviewOutput{Overview: v.Overview(q), Series: v.Series(q)}, nil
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
			off, err := readCursor(in.Cursor)
			if err != nil {
				return nil, HotspotsOutput{}, err
			}
			v, err := c.store.View(ctx, q)
			if err != nil {
				return nil, HotspotsOutput{}, err
			}
			rows, next := cutPage(v.Hotspots(q), off, n)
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
			off, err := readCursor(in.Cursor)
			if err != nil {
				return nil, FindingsOutput{}, err
			}
			if in.MinSeverity != "" && rank(in.MinSeverity) < 0 {
				return nil, FindingsOutput{}, fmt.Errorf("min_severity must be one of %s", strings.Join(Severities, ", "))
			}
			v, err := c.store.View(ctx, q)
			if err != nil {
				return nil, FindingsOutput{}, err
			}
			rows, next := cutPage(v.AllFindings(FindingQuery{Query: q, Path: in.Path, Class: in.Class, MinSeverity: in.MinSeverity}), off, n)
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

// cutPage cuts one page from a fully sorted list. The cursor is the offset of
// the next row, opaque to the caller. A cursor read after the list changed
// still yields a page, because the hub's list is recomputed per call and a
// stale offset only shifts the window, never errors.
func cutPage[T any](all []T, off, n int) ([]T, pageTail) {
	end := pageTail{total: len(all)}
	if off > len(all) {
		off = len(all)
	}
	rows := all[off:]
	if len(rows) > n {
		rows = rows[:n]
		end.cursor = writeCursor(off + n)
	}
	return rows, end
}

func writeCursor(off int) string {
	return base64.RawURLEncoding.EncodeToString([]byte("o" + strconv.Itoa(off)))
}

func readCursor(c string) (int, error) {
	if c == "" {
		return 0, nil
	}
	b, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil || len(b) < 2 || b[0] != 'o' {
		return 0, errors.New("cursor is not one this server returned: use next_cursor from the previous page")
	}
	off, err := strconv.Atoi(string(b[1:]))
	if err != nil || off < 0 {
		return 0, errors.New("cursor is not one this server returned: use next_cursor from the previous page")
	}
	return off, nil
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
