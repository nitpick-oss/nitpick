package insights

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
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
	ts, c := newHub(t)
	var sb strings.Builder
	for i := 0; i < 7; i++ {
		fmt.Fprintf(&sb, `{"path":"pkg/f%d.go","line":1,"severity":"error","class":"bug","title":"t%d"},`, i, i)
	}
	body := `{"repo":"acme/api","commit":"c1","at":"2026-10-31T10:00:00Z","report":{"result":"findings","complete":true,"findings":[` + strings.TrimSuffix(sb.String(), ",") + `]}}`
	if code, out := do(t, "POST", ts.URL+"/v1/reviews", writeSecret, body); code/100 != 2 {
		t.Fatalf("seed: %d %s", code, out)
	}
	_ = c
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
	for _, cursor := range []string{"not-a-cursor", enc([]byte("x5")), enc([]byte("o-1")), enc([]byte("o")), enc([]byte("o5x"))} {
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
	rows, end := cutPage([]int{1, 2, 3}, 99, 2)
	if len(rows) != 0 || end.cursor != "" || end.total != 3 {
		t.Fatalf("rows=%v end=%+v, want none, no cursor and total 3", rows, end)
	}
}
