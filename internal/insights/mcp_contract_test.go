package insights

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nitpick-oss/nitpick/internal/skillsmcp"
)

func listedTools(t *testing.T, token string) map[string]*mcp.Tool {
	t.Helper()
	ts, _ := newHub(t)
	res, err := connect(t, ts, token).ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*mcp.Tool{}
	for _, tool := range res.Tools {
		out[tool.Name] = tool
	}
	return out
}

func TestEveryHubToolDeclaresATitleAnAnnotationAndAnOutputSchema(t *testing.T) {
	tools := listedTools(t, writeSecret)
	if len(tools) != 5 {
		t.Fatalf("the hub offers %d tools, the contract covers 5", len(tools))
	}
	for name, tool := range tools {
		if tool.Title == "" || tool.Annotations == nil || tool.Annotations.Title == "" {
			t.Errorf("%s has no title or annotation", name)
		}
		if tool.OutputSchema == nil {
			t.Errorf("%s has no output schema", name)
		}
		if tool.Annotations != nil && tool.Annotations.OpenWorldHint == nil {
			t.Errorf("%s leaves openWorldHint unset, which a client reads as open world", name)
		}
	}
}

func TestOnlySubmitReviewIsNotReadOnly(t *testing.T) {
	for name, tool := range listedTools(t, writeSecret) {
		got := tool.Annotations != nil && tool.Annotations.ReadOnlyHint
		if want := name != "submit_review"; got != want {
			t.Errorf("%s readOnlyHint = %v, want %v", name, got, want)
		}
	}
	sub := listedTools(t, writeSecret)["submit_review"]
	if sub.Annotations.DestructiveHint == nil || *sub.Annotations.DestructiveHint || !sub.Annotations.IdempotentHint {
		t.Errorf("submit_review adds and is kept once, so it is idempotent and not destructive: %+v", sub.Annotations)
	}
}

func TestEveryReadToolReturnsStructuredContentThatMatchesItsText(t *testing.T) {
	ts, _ := newHub(t)
	if code, _ := do(t, "POST", ts.URL+"/v1/reviews", writeSecret, goodSubmission); code/100 != 2 {
		t.Fatalf("seed: %d", code)
	}
	cs := connect(t, ts, readSecret)
	for _, name := range []string{"get_overview", "list_hotspots", "list_findings"} {
		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: map[string]any{"days": 365}})
		if err != nil || res.IsError {
			t.Fatalf("%s: %v %+v", name, err, res)
		}
		if res.StructuredContent == nil {
			t.Fatalf("%s returned no structuredContent", name)
		}
		structured, _ := json.Marshal(res.StructuredContent)
		var a, b any
		if json.Unmarshal(structured, &a) != nil || json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &b) != nil || fmt.Sprint(a) != fmt.Sprint(b) {
			t.Errorf("%s: text and structuredContent differ:\n%s\n%v", name, structured, res.Content[0])
		}
	}
}

func TestAListWalksEveryRowOnceThroughItsCursor(t *testing.T) {
	ts, _ := newHub(t)
	var sb strings.Builder
	for i := 0; i < 7; i++ {
		fmt.Fprintf(&sb, `{"path":"pkg/f%d.go","line":1,"severity":"error","class":"bug","title":"t%d"},`, i, i)
	}
	body := `{"repo":"acme/api","commit":"c1","at":"2026-10-31T10:00:00Z","report":{"result":"findings","complete":true,"findings":[` + strings.TrimSuffix(sb.String(), ",") + `]}}`
	if code, out := do(t, "POST", ts.URL+"/v1/reviews", writeSecret, body); code/100 != 2 {
		t.Fatalf("seed: %d %s", code, out)
	}
	cs := connect(t, ts, readSecret)
	seen := map[string]int{}
	cursor, pages := "", 0
	for {
		args := map[string]any{"days": 365, "limit": 3}
		if cursor != "" {
			args["cursor"] = cursor
		}
		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "list_findings", Arguments: args})
		if err != nil || res.IsError {
			t.Fatalf("page %d: %v %+v", pages, err, res)
		}
		var page FindingsOutput
		raw, _ := json.Marshal(res.StructuredContent)
		if err := json.Unmarshal(raw, &page); err != nil {
			t.Fatal(err)
		}
		if page.Total != 7 {
			t.Fatalf("total = %d, want 7 on every page", page.Total)
		}
		for _, f := range page.Findings {
			seen[f.Path]++
		}
		pages++
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
		if pages > 5 {
			t.Fatal("the cursor never ended")
		}
	}
	if pages != 3 || len(seen) != 7 {
		t.Fatalf("pages = %d, rows seen = %v; want 3 pages covering 7 rows", pages, seen)
	}
	for path, n := range seen {
		if n != 1 {
			t.Errorf("%s was returned %d times", path, n)
		}
	}
}

func TestAForgedCursorIsRefusedInTheResultNotAsAProtocolError(t *testing.T) {
	ts, _ := newHub(t)
	cs := connect(t, ts, readSecret)
	enc := base64.RawURLEncoding.EncodeToString
	for _, cursor := range []string{"not-a-cursor", enc([]byte("x5@1")), enc([]byte("o-1@1")), enc([]byte("o")), enc([]byte("o5x@1")), enc([]byte("o5")), enc([]byte("o5@0")), enc([]byte("o5@x"))} {
		for _, name := range []string{"list_findings", "list_hotspots"} {
			res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: map[string]any{"cursor": cursor}})
			if err != nil || !res.IsError {
				t.Fatalf("%s with %q: err=%v res=%+v, want an isError result the model can read", name, cursor, err, res)
			}
			if text := res.Content[0].(*mcp.TextContent).Text; !strings.Contains(text, "next_cursor") {
				t.Errorf("%s: the refusal does not say what to pass instead: %q", name, text)
			}
		}
	}
}

func TestACursorPastTheEndYieldsAnEmptyLastPage(t *testing.T) {
	rows, end := cutPage([]int{1, 2, 3}, 99, 2, t0)
	if len(rows) != 0 || end.cursor != "" || end.total != 3 {
		t.Fatalf("rows=%v end=%+v, want none, no cursor and total 3", rows, end)
	}
}

func seedFiles(t *testing.T, ts *httptest.Server, n int) {
	t.Helper()
	var sb strings.Builder
	for i := 0; i < n; i++ {
		fmt.Fprintf(&sb, `{"path":"pkg/f%d.go","line":1,"severity":"error","class":"bug","title":"t%d"},`, i, i)
	}
	body := `{"repo":"acme/api","commit":"c1","at":"2026-10-31T10:00:00Z","report":{"result":"findings","complete":true,"findings":[` + strings.TrimSuffix(sb.String(), ",") + `]}}`
	if code, out := do(t, "POST", ts.URL+"/v1/reviews", writeSecret, body); code/100 != 2 {
		t.Fatalf("seed: %d %s", code, out)
	}
}

func page(t *testing.T, cs *mcp.ClientSession, tool string, args map[string]any) (rows int, total int, cursor string) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil || res.IsError {
		t.Fatalf("%s %v: %v %+v", tool, args, err, res)
	}
	var out struct {
		Findings   []json.RawMessage `json:"findings"`
		Hotspots   []json.RawMessage `json:"hotspots"`
		Total      int               `json:"total"`
		NextCursor string            `json:"next_cursor"`
	}
	raw, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if tool == "list_findings" {
		if out.Findings == nil {
			t.Fatalf("%s returned null for its list: %s", tool, raw)
		}
		return len(out.Findings), out.Total, out.NextCursor
	}
	if out.Hotspots == nil {
		t.Fatalf("%s returned null for its list: %s", tool, raw)
	}
	return len(out.Hotspots), out.Total, out.NextCursor
}

func TestAnEmptyStoreAnswersEachListWithAnEmptyArrayNotAnError(t *testing.T) {
	ts, _ := newHub(t)
	cs := connect(t, ts, readSecret)
	for _, tool := range []string{"list_findings", "list_hotspots"} {
		if rows, total, cur := page(t, cs, tool, map[string]any{}); rows != 0 || total != 0 || cur != "" {
			t.Errorf("%s on an empty store = %d rows, total %d, cursor %q", tool, rows, total, cur)
		}
	}
}

func TestAPageThatEndsExactlyOnTheLastRowHasNoNextCursor(t *testing.T) {
	ts, _ := newHub(t)
	seedFiles(t, ts, 6)
	cs := connect(t, ts, readSecret)
	for _, tool := range []string{"list_findings", "list_hotspots"} {
		_, _, cur := page(t, cs, tool, map[string]any{"days": 365, "limit": 3})
		if cur == "" {
			t.Fatalf("%s: 6 rows at limit 3 has a second page", tool)
		}
		rows, _, cur := page(t, cs, tool, map[string]any{"days": 365, "limit": 3, "cursor": cur})
		if rows != 3 || cur != "" {
			t.Errorf("%s: second page = %d rows and cursor %q, want 3 rows and no cursor (not an empty third page)", tool, rows, cur)
		}
	}
}

func TestAWalkReadsEveryPageAsOfTheFirstEvenWhenTheClockMovesOn(t *testing.T) {
	ts, c := newHub(t)
	seedFiles(t, ts, 5)
	cs := connect(t, ts, readSecret)
	for _, tool := range []string{"list_findings", "list_hotspots"} {
		c.now = func() time.Time { return t0 }
		rows, total, cur := page(t, cs, tool, map[string]any{"days": 7, "limit": 2})
		if rows != 2 || total != 5 || cur == "" {
			t.Fatalf("%s page 1 = %d rows, total %d, cursor %q", tool, rows, total, cur)
		}
		// A month later the 7-day window holds nothing. A page read at the new
		// clock would report total 0 and end the walk with three rows unread.
		c.now = func() time.Time { return t0.AddDate(0, 1, 0) }
		rows, total, _ = page(t, cs, tool, map[string]any{"days": 7, "limit": 2, "cursor": cur})
		if rows != 2 || total != 5 {
			t.Errorf("%s page 2 = %d rows, total %d, want 2 of 5 as of the first page", tool, rows, total)
		}
	}
	c.now = func() time.Time { return t0 }
}

func TestGetOverviewAndGetReviewReturnEmptyArraysNotNull(t *testing.T) {
	ts, _ := newHub(t)
	cs := connect(t, ts, readSecret)

	ovRes, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "get_overview", Arguments: map[string]any{}})
	if err != nil || ovRes.IsError {
		t.Fatalf("get_overview on empty store: %v %+v", err, ovRes)
	}
	raw, _ := json.Marshal(ovRes.StructuredContent)
	var ov struct {
		Series []json.RawMessage `json:"series"`
	}
	if err := json.Unmarshal(raw, &ov); err != nil || ov.Series == nil {
		t.Fatalf("get_overview returned null series: %s", raw)
	}

	body := `{"repo":"acme/api","commit":"c0","at":"2026-10-31T10:00:00Z","report":{"result":"clean","complete":true,"findings":[]}}`
	code, out := do(t, "POST", ts.URL+"/v1/reviews", writeSecret, body)
	if code/100 != 2 {
		t.Fatalf("seed clean review: %d %s", code, out)
	}
	var posted struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(out), &posted); err != nil {
		t.Fatal(err)
	}
	rvRes, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "get_review", Arguments: map[string]any{"id": posted.ID}})
	if err != nil || rvRes.IsError {
		t.Fatalf("get_review on clean review: %v %+v", err, rvRes)
	}
	raw, _ = json.Marshal(rvRes.StructuredContent)
	var rv struct {
		Findings []json.RawMessage `json:"findings"`
	}
	if err := json.Unmarshal(raw, &rv); err != nil || rv.Findings == nil {
		t.Fatalf("get_review returned null findings: %s", raw)
	}
}

func TestInsightsMCPAdvertisesAndScopesSkillsByTokenRole(t *testing.T) {
	ts, _ := newHub(t)

	// Unauthenticated skills/list must still be refused before skillsmcp runs.
	if code, _ := do(t, "POST", ts.URL+"/mcp", "", `{"jsonrpc":"2.0","id":1,"method":"skills/list"}`); code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated skills/list = %d, want 401", code)
	}

	readCS := connect(t, ts, readSecret)
	if _, ok := readCS.InitializeResult().Capabilities.Extensions[skillsmcp.Extension]; !ok {
		t.Fatalf("read session missing %s capability", skillsmcp.Extension)
	}
	writeCS := connect(t, ts, writeSecret)
	if _, ok := writeCS.InitializeResult().Capabilities.Extensions[skillsmcp.Extension]; !ok {
		t.Fatalf("write session missing %s capability", skillsmcp.Extension)
	}

	listSkills := func(token string) []skillsmcp.Skill {
		t.Helper()
		code, body := do(t, "POST", ts.URL+"/mcp", token, `{"jsonrpc":"2.0","id":1,"method":"skills/list"}`)
		if code != http.StatusOK {
			t.Fatalf("skills/list %d: %s", code, body)
		}
		var env struct {
			Result struct {
				Skills []skillsmcp.Skill `json:"skills"`
			} `json:"result"`
		}
		if err := json.Unmarshal([]byte(body), &env); err != nil {
			t.Fatalf("decode skills/list: %v (%s)", err, body)
		}
		return env.Result.Skills
	}

	names := func(skills []skillsmcp.Skill) []string {
		out := make([]string, len(skills))
		for i, sk := range skills {
			out[i], _ = sk.Frontmatter["name"].(string)
		}
		return out
	}

	readSkills := listSkills(readSecret)
	if got := names(readSkills); !slices.Equal(got, []string{"find-hotspots"}) {
		t.Errorf("read token skills = %v, want [find-hotspots]", got)
	}
	writeSkills := listSkills(writeSecret)
	if got := names(writeSkills); !slices.Equal(got, []string{"find-hotspots", "report-review"}) {
		t.Errorf("write token skills = %v, want [find-hotspots report-review]", got)
	}

	code, body := do(t, "POST", ts.URL+"/mcp", readSecret, `{"jsonrpc":"2.0","id":2,"method":"skills/get","params":{"uri":"skill://report-review/SKILL.md"}}`)
	if code != http.StatusOK || !strings.Contains(body, `"error"`) {
		t.Errorf("read token skills/get report-review = %d %s, want JSON-RPC error", code, body)
	}
	if _, err := readCS.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: "skill://report-review/SKILL.md"}); err == nil {
		t.Error("read token read skill://report-review/SKILL.md, want resource not found")
	}

	// Served resource bytes must match the listed SHA-256 digest.
	res, err := readCS.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: "skill://find-hotspots/SKILL.md"})
	if err != nil || len(res.Contents) == 0 {
		t.Fatalf("read find-hotspots: %v %+v", err, res)
	}
	sum := sha256.Sum256([]byte(res.Contents[0].Text))
	wantDigest := "sha256:" + hex.EncodeToString(sum[:])
	if got := readSkills[0].Resources[0].Digest; got != wantDigest {
		t.Errorf("digest = %s, want %s", got, wantDigest)
	}
}

func TestInsightsMCPInfoEndpointReportsToolsAndSkills(t *testing.T) {
	ts, _ := newHub(t)
	if code, _ := do(t, "GET", ts.URL+"/v1/insights/mcp", "", ""); code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET /v1/insights/mcp = %d, want 401", code)
	}
	code, body := do(t, "GET", ts.URL+"/v1/insights/mcp", readSecret, "")
	if code != http.StatusOK {
		t.Fatalf("GET /v1/insights/mcp = %d: %s", code, body)
	}
	var info MCPInfo
	if err := json.Unmarshal([]byte(body), &info); err != nil {
		t.Fatalf("decode MCPInfo: %v", err)
	}
	if info.Endpoint != "/mcp" || info.Extension != skillsmcp.Extension {
		t.Errorf("endpoint=%q extension=%q", info.Endpoint, info.Extension)
	}
	if len(info.Tools) != 5 {
		t.Errorf("tools = %d, want 5", len(info.Tools))
	}
	if len(info.Skills) != 2 {
		t.Errorf("skills = %d, want 2", len(info.Skills))
	}
}

func TestMCPReturnsSafeErrorsWhenReviewStorageFails(t *testing.T) {
	ts, c := newHub(t)
	cs := connect(t, ts, writeSecret)
	if err := c.store.db.Migrator().DropTable(&storedReview{}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		tool string
		args any
	}{
		{"get_overview", map[string]any{}},
		{"list_hotspots", map[string]any{}},
		{"list_findings", map[string]any{}},
		{"get_review", map[string]any{"id": "missing"}},
		{"submit_review", map[string]any{"repo": "acme/api", "report": map[string]any{"result": "ok", "complete": true, "findings": []Finding{}}}},
	} {
		res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: tc.tool, Arguments: tc.args})
		if err != nil || !res.IsError || len(res.Content) != 1 {
			t.Fatalf("%s returned %+v, %v", tc.tool, res, err)
		}
		if got := res.Content[0].(*mcp.TextContent).Text; got != "insights request could not be completed" {
			t.Errorf("%s returned unexpected error %q", tc.tool, got)
		}
	}
}
