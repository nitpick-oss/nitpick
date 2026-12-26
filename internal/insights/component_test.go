package insights

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nitpick-oss/nitpick/internal/server"
)

const (
	writeSecret = "write-secret-value"
	readSecret  = "read-secret-value"
)

func newHub(t *testing.T) (*httptest.Server, *Component) {
	t.Helper()
	store, db := openServerStore(t)
	c := NewComponent(store, []Token{NewToken("ci", RoleWrite, writeSecret), NewToken("agent", RoleRead, readSecret)}, nil)
	c.now = func() time.Time { return t0 }
	h, err := server.New(server.Config{DB: db, Components: []server.Component{c}})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	return ts, c
}

func do(t *testing.T, method, url, token, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

const goodSubmission = `{"repo":"acme/api","commit":"abc1234","at":"2026-10-31T10:00:00Z",
 "report":{"result":"findings","complete":true,"findings":[
  {"path":"pkg/a.go","line":7,"severity":"error","class":"bug","title":"nil deref","rationale":"x may be nil","suggestion":"ignored field","confidence":0.9}],
  "withheld":[{"path":"b.go"}],"usage":{"ignored":1}}}`

func TestPostingAReviewNeedsAWriteToken(t *testing.T) {
	ts, _ := newHub(t)
	for name, tc := range map[string]struct {
		token string
		want  int
	}{"no token": {"", 401}, "wrong token": {"nope", 401}, "read token": {readSecret, 403}, "write token": {writeSecret, 201}} {
		if got, body := do(t, "POST", ts.URL+"/v1/reviews", tc.token, goodSubmission); got != tc.want {
			t.Errorf("%s: status %d (%s), want %d", name, got, body, tc.want)
		}
	}
}

func TestReadRoutesAcceptEitherTokenAndRefuseNone(t *testing.T) {
	ts, _ := newHub(t)
	_, _ = do(t, "POST", ts.URL+"/v1/reviews", writeSecret, goodSubmission)
	for _, path := range []string{"/v1/reviews", "/v1/insights/overview", "/v1/insights/hotspots", "/v1/insights/findings", "/v1/insights/repos", "/v1/insights/facets"} {
		if got, _ := do(t, "GET", ts.URL+path, "", ""); got != 401 {
			t.Errorf("%s without a token: %d", path, got)
		}
		if got, body := do(t, "GET", ts.URL+path, readSecret, ""); got != 200 {
			t.Errorf("%s with a read token: %d %s", path, got, body)
		}
	}
}

func TestPostedReviewIsReadableBackWithItsFindingAndWithheldCount(t *testing.T) {
	ts, _ := newHub(t)
	_, body := do(t, "POST", ts.URL+"/v1/reviews", writeSecret, goodSubmission)
	var made struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(body), &made); err != nil || made.ID == "" {
		t.Fatalf("no id in %q", body)
	}
	code, got := do(t, "GET", ts.URL+"/v1/reviews/"+made.ID, readSecret, "")
	var rv Review
	if code != 200 || json.Unmarshal([]byte(got), &rv) != nil {
		t.Fatalf("%d %s", code, got)
	}
	if rv.Repo != "acme/api" || rv.Withheld != 1 || rv.Source != "ci" {
		t.Fatalf("review = %+v", rv)
	}
	// The review says how many findings it has and leaves them to their own route.
	if len(rv.Findings) != 0 || !strings.Contains(got, `"findings_total":1`) || strings.Contains(got, "nil deref") {
		t.Fatalf("the review carries its findings: %s", got)
	}
	_, list := do(t, "GET", ts.URL+"/v1/reviews/"+made.ID+"/findings", readSecret, "")
	var page FindingsPage
	if json.Unmarshal([]byte(list), &page) != nil || len(page.Items) != 1 || page.Items[0].Path != "pkg/a.go" || page.All != 1 {
		t.Fatalf("findings = %s", list)
	}
	if code, _ := do(t, "GET", ts.URL+"/v1/reviews/"+strings.Repeat("0", 64), readSecret, ""); code != 404 {
		t.Fatalf("an unknown id answered %d", code)
	}
}

// The shape `nitpick review -format json` prints: the finding's own fields, the check that
// dropped it and its reason, and fields the server does not keep.
const withheldSubmission = `{"repo":"acme/api","commit":"abc1234","at":"2026-10-31T10:00:00Z",
 "report":{"result":"clean","complete":true,"findings":[],
  "withheld":[
   {"path":"internal/indent/indent.go","line":80,"severity":"critical","class":"correctness","title":"shared[:n+1] panics",
    "rationale":"the slice runs past the end","suggestion":"ignored","confidence":0.8,"withheld_by":"Correctness reviewer","reason":"n is bounded by len(shared) above","cited":"go-slice"},
   {"path":"b.go","line":3,"severity":"error","class":"race","title":"unsynchronised write","withheld_by":"Security reviewer","reason":"real, but a hardening note","revised":"info"}]}}`

func postWithheld(t *testing.T, ts *httptest.Server, submission string) string {
	t.Helper()
	code, body := do(t, "POST", ts.URL+"/v1/reviews", writeSecret, submission)
	var made struct {
		ID string `json:"id"`
	}
	if code != 201 || json.Unmarshal([]byte(body), &made) != nil || made.ID == "" {
		t.Fatalf("%d %q", code, body)
	}
	return made.ID
}

func TestPostedWithheldFindingsAreReadPageByPageWithTheirCheckAndReason(t *testing.T) {
	ts, _ := newHub(t)
	id := postWithheld(t, ts, withheldSubmission)

	// The review carries the two counts, and not the findings.
	_, review := do(t, "GET", ts.URL+"/v1/reviews/"+id, readSecret, "")
	var rv Review
	if err := json.Unmarshal([]byte(review), &rv); err != nil {
		t.Fatal(err)
	}
	if rv.Withheld != 2 || rv.WithheldListed != 2 {
		t.Fatalf("counted %d, listed %d", rv.Withheld, rv.WithheldListed)
	}
	if strings.Contains(review, "Correctness reviewer") || strings.Contains(review, "withheld_findings") {
		t.Errorf("the review carries what it dropped: %s", review)
	}

	code, got := do(t, "GET", ts.URL+"/v1/reviews/"+id+"/withheld", readSecret, "")
	var page Paged[WithheldFinding]
	if code != 200 || json.Unmarshal([]byte(got), &page) != nil {
		t.Fatalf("%d %s", code, got)
	}
	if page.Total != 2 || page.Page != 1 || page.PageSize != 20 || page.Pages != 1 || len(page.Items) != 2 {
		t.Fatalf("page = %+v", page)
	}
	one, two := page.Items[0], page.Items[1]
	if one.Path != "internal/indent/indent.go" || one.Line != 80 || one.Severity != "critical" || one.By != "Correctness reviewer" || one.Reason != "n is bounded by len(shared) above" || one.Revised != "" {
		t.Errorf("first = %+v", one)
	}
	if two.By != "Security reviewer" || two.Revised != "info" || two.Severity != "error" {
		t.Errorf("second = %+v", two)
	}
	for _, field := range []string{"suggestion", "confidence", "cited"} {
		if strings.Contains(got, `"`+field+`"`) {
			t.Errorf("the page carries %q, which the server does not keep", field)
		}
	}
}

func TestTheWithheldRouteTakesTheSameParametersAsEveryOtherList(t *testing.T) {
	ts, _ := newHub(t)
	id := postWithheld(t, ts, withheldSubmission)
	url := ts.URL + "/v1/reviews/" + id + "/withheld"
	read := func(query string) Paged[WithheldFinding] {
		t.Helper()
		code, body := do(t, "GET", url+query, readSecret, "")
		var page Paged[WithheldFinding]
		if code != 200 || json.Unmarshal([]byte(body), &page) != nil {
			t.Fatalf("%s: %d %s", query, code, body)
		}
		return page
	}
	if p := read("?page_size=1&page=2"); len(p.Items) != 1 || p.Items[0].By != "Security reviewer" || p.Total != 2 || p.Pages != 2 {
		t.Errorf("page 2 of 1 = %+v", p)
	}
	if p := read("?page_size=1&page=3"); len(p.Items) != 0 || p.Total != 2 { // past the end: empty, with the true total
		t.Errorf("past the end = %+v", p)
	}
	if p := read("?sort=severity&order=asc"); p.Items[0].Severity != "error" {
		t.Errorf("least severe first = %+v", p.Items)
	}
	if p := read("?q=indent"); len(p.Items) != 1 || p.Total != 1 {
		t.Errorf("a search = %+v", p)
	}
	for _, bad := range []string{"?page=0", "?page=x", "?page_size=0", "?page_size=101", "?sort=nonsense", "?order=up", "?q=" + strings.Repeat("x", 201)} {
		if code, _ := do(t, "GET", url+bad, readSecret, ""); code != 400 {
			t.Errorf("%s answered %d, want 400", bad, code)
		}
	}
}

func TestTheWithheldRouteNeedsAReadTokenAndSaysWhenThereIsNoSuchReview(t *testing.T) {
	ts, _ := newHub(t)
	id := postWithheld(t, ts, withheldSubmission)
	if code, _ := do(t, "GET", ts.URL+"/v1/reviews/"+id+"/withheld", "", ""); code != 401 {
		t.Errorf("no token: %d", code)
	}
	if code, _ := do(t, "GET", ts.URL+"/v1/reviews/"+id+"/withheld", "nope", ""); code != 401 {
		t.Errorf("wrong token: %d", code)
	}
	if code, _ := do(t, "GET", ts.URL+"/v1/reviews/"+id+"/withheld", writeSecret, ""); code != 200 {
		t.Errorf("a write token reads too: %d", code)
	}
	if code, _ := do(t, "GET", ts.URL+"/v1/reviews/"+strings.Repeat("0", 64)+"/withheld", readSecret, ""); code != 404 {
		t.Errorf("a review that is not there: %d", code)
	}
}

// A withheld entry with a field of the wrong type is one entry. It must not take the
// others with it, and it still counts as a finding that was dropped.
func TestOneUnreadableWithheldEntryDoesNotLoseTheOthers(t *testing.T) {
	ts, _ := newHub(t)
	id := postWithheld(t, ts, `{"repo":"acme/api","at":"2026-10-31T10:00:00Z","report":{"result":"clean","complete":true,"findings":[],
	  "withheld":[{"path":"a.go","line":"not a number","severity":"error","title":"x","withheld_by":"c","reason":"r"},
	              {"path":"b.go","line":2,"severity":"warning","title":"y","withheld_by":"c","reason":"r"}]}}`)
	_, review := do(t, "GET", ts.URL+"/v1/reviews/"+id, readSecret, "")
	var rv Review
	if err := json.Unmarshal([]byte(review), &rv); err != nil {
		t.Fatal(err)
	}
	if rv.Withheld != 2 || rv.WithheldListed != 1 {
		t.Fatalf("counted %d, listed %d", rv.Withheld, rv.WithheldListed)
	}
	_, got := do(t, "GET", ts.URL+"/v1/reviews/"+id+"/withheld", readSecret, "")
	var page Paged[WithheldFinding]
	_ = json.Unmarshal([]byte(got), &page)
	if len(page.Items) != 1 || page.Items[0].Path != "b.go" {
		t.Fatalf("items = %+v", page.Items)
	}
}

// The list is for the page of one review. A table of reviews carries the count and not
// every dropped finding of every row.
func TestAListOfReviewsCarriesTheWithheldCountAndNotTheFindings(t *testing.T) {
	ts, _ := newHub(t)
	_ = postWithheld(t, ts, withheldSubmission)
	_, got := do(t, "GET", ts.URL+"/v1/reviews", readSecret, "")
	if !strings.Contains(got, `"withheld":2`) {
		t.Errorf("the row lacks the count: %s", got)
	}
	if strings.Contains(got, "withheld_findings") || strings.Contains(got, "Correctness reviewer") {
		t.Errorf("the list carries the dropped findings: %s", got)
	}
}

func TestPostRefusesBadInputWithTheRightStatus(t *testing.T) {
	ts, _ := newHub(t)
	for name, tc := range map[string]struct {
		body string
		want int
	}{
		"not json":     {`{`, 400},
		"no repo":      {`{"report":{"result":"clean","complete":true}}`, 400},
		"bad severity": {`{"repo":"r","report":{"findings":[{"path":"a.go","severity":"doom"}]}}`, 400},
		"oversize":     {`{"repo":"r","report":{"result":"` + strings.Repeat("x", maxBody) + `"}}`, 413},
	} {
		if got, body := do(t, "POST", ts.URL+"/v1/reviews", writeSecret, tc.body); got != tc.want {
			t.Errorf("%s: %d (%.80s), want %d", name, got, body, tc.want)
		}
	}
}

func TestQueryParametersAreValidatedNotIgnored(t *testing.T) {
	ts, _ := newHub(t)
	for _, q := range []string{"/v1/insights/hotspots?days=0", "/v1/insights/hotspots?days=9999", "/v1/insights/hotspots?days=x", "/v1/insights/findings?page_size=0", "/v1/insights/findings?min_severity=doom"} {
		if got, _ := do(t, "GET", ts.URL+q, readSecret, ""); got != 400 {
			t.Errorf("%s: %d, want 400", q, got)
		}
	}
}

func TestHotspotsRouteRanksWhatWasPosted(t *testing.T) {
	ts, _ := newHub(t)
	_, _ = do(t, "POST", ts.URL+"/v1/reviews", writeSecret, goodSubmission)
	_, body := do(t, "GET", ts.URL+"/v1/insights/hotspots", readSecret, "")
	var out struct {
		Items []Hotspot `json:"items"`
		Total int       `json:"total"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil || out.Total != 1 || len(out.Items) != 1 || out.Items[0].Path != "pkg/a.go" {
		t.Fatalf("%s", body)
	}
}

func connect(t *testing.T, ts *httptest.Server, token string) *mcp.ClientSession {
	t.Helper()
	hc := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "1"}, nil).
		Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: ts.URL + "/mcp", HTTPClient: hc}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func toolNames(t *testing.T, cs *mcp.ClientSession) map[string]bool {
	t.Helper()
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, tool := range res.Tools {
		out[tool.Name] = true
	}
	return out
}

func TestMCPOffersSubmitOnlyToAWriteToken(t *testing.T) {
	ts, _ := newHub(t)
	if names := toolNames(t, connect(t, ts, readSecret)); names["submit_review"] || !names["list_hotspots"] {
		t.Fatalf("read token tools = %v", names)
	}
	if names := toolNames(t, connect(t, ts, writeSecret)); !names["submit_review"] || !names["list_hotspots"] {
		t.Fatalf("write token tools = %v", names)
	}
}

func TestMCPRefusesACallerWithoutAToken(t *testing.T) {
	ts, _ := newHub(t)
	if code, _ := do(t, "POST", ts.URL+"/mcp", "", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); code != 401 {
		t.Fatalf("status %d", code)
	}
	if code, _ := do(t, "POST", ts.URL+"/mcp", "wrong", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); code != 401 {
		t.Fatalf("status %d", code)
	}
}

func TestAnAgentCanSubmitAReviewAndThenFindItsHotspot(t *testing.T) {
	ts, _ := newHub(t)
	cs := connect(t, ts, writeSecret)
	_, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "submit_review", Arguments: map[string]any{
		"repo": "acme/api", "at": "2026-10-31T10:00:00Z",
		"report": map[string]any{"result": "findings", "complete": true, "findings": []map[string]any{{"path": "pkg/a.go", "line": 3, "severity": "critical", "class": "security", "title": "sql built from input"}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "list_hotspots", Arguments: map[string]any{"days": 30}})
	if err != nil || res.IsError {
		t.Fatalf("%v %+v", err, res)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, `"path":"pkg/a.go"`) || !strings.Contains(text, `"worst":"critical"`) {
		t.Fatalf("hotspots = %s", text)
	}
}

func TestMCPToolErrorsAreReportedToTheAgentNotSwallowed(t *testing.T) {
	ts, _ := newHub(t)
	cs := connect(t, ts, readSecret)
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "list_findings", Arguments: map[string]any{"min_severity": "doom"}})
	if err != nil {
		return // a protocol-level refusal is also a refusal
	}
	if !res.IsError {
		t.Fatalf("a bad severity was answered as success: %+v", res)
	}
	if res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "get_review", Arguments: map[string]any{"id": "nope"}}); err == nil && !res.IsError {
		t.Fatalf("an unknown review was answered as success")
	}
}

func TestTheJSONRoutesUseLowercaseSnakeCaseNamesThroughout(t *testing.T) {
	ts, _ := newHub(t)
	_, _ = do(t, "POST", ts.URL+"/v1/reviews", writeSecret, goodSubmission)
	for _, path := range []string{"/v1/insights/hotspots", "/v1/insights/findings", "/v1/insights/overview", "/v1/insights/repos", "/v1/insights/facets", "/v1/reviews"} {
		_, body := do(t, "GET", ts.URL+path, readSecret, "")
		var v any
		if err := json.Unmarshal([]byte(body), &v); err != nil {
			t.Fatal(err)
		}
		var walk func(any)
		walk = func(x any) {
			switch x := x.(type) {
			case map[string]any:
				for k, child := range x {
					if k != strings.ToLower(k) {
						t.Errorf("%s: field %q is not lower case", path, k)
					}
					walk(child)
				}
			case []any:
				for _, c := range x {
					walk(c)
				}
			}
		}
		walk(v)
	}
}

func TestTheReviewListLeavesOutAReviewDatedAheadThatEveryAnalyticExcludes(t *testing.T) {
	ts, c := newHub(t)
	// The store accepts a little clock skew; the list must agree with the counts.
	c.now = time.Now
	if _, err := c.store.Add(context.Background(), Review{Repo: "r", Commit: "now", At: time.Now().Add(-time.Minute), Result: "clean", Complete: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.store.Add(context.Background(), Review{Repo: "r", Commit: "ahead", At: time.Now().Add(3 * time.Minute), Result: "clean", Complete: true}); err != nil {
		t.Fatalf("a review 3 minutes ahead is within the skew and must be accepted: %v", err)
	}
	_, body := do(t, "GET", ts.URL+"/v1/reviews?days=7", readSecret, "")
	var out struct {
		Items []struct{ Commit string } `json:"items"`
		Total int                       `json:"total"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	if out.Total != 1 || len(out.Items) != 1 || out.Items[0].Commit != "now" {
		t.Fatalf("the list holds %+v: a review dated ahead is in the list but in no count", out)
	}
	_, over := do(t, "GET", ts.URL+"/v1/insights/overview?days=7", readSecret, "")
	var ov struct {
		Overview struct{ Reviews int } `json:"overview"`
	}
	_ = json.Unmarshal([]byte(over), &ov)
	if ov.Overview.Reviews != out.Total {
		t.Fatalf("overview counts %d reviews, the list %d", ov.Overview.Reviews, out.Total)
	}
}

type bucketedOverview struct {
	Bucket string `json:"bucket"`
	Series []struct {
		Days     int `json:"days"`
		Findings int `json:"findings"`
	} `json:"series"`
}

func (o bucketedOverview) findings() int {
	n := 0
	for _, p := range o.Series {
		n += p.Findings
	}
	return n
}

func TestTheOverviewBucketsItsSeriesByTheBucketParameter(t *testing.T) {
	ts, c := newHub(t)
	for _, at := range []time.Time{t0, t0.Add(-24 * time.Hour), t0.Add(-8 * 24 * time.Hour)} {
		if _, err := c.store.Add(context.Background(), review("acme/api", at, finding("a.go", "error"))); err != nil {
			t.Fatal(err)
		}
	}
	read := func(query string) (int, bucketedOverview) {
		code, body := do(t, "GET", ts.URL+"/v1/insights/overview?days=14"+query, readSecret, "")
		var out bucketedOverview
		_ = json.Unmarshal([]byte(body), &out)
		return code, out
	}

	_, daily := read("")
	_, weekly := read("&bucket=week")
	_, monthly := read("&bucket=month")

	if daily.Bucket != "day" || len(daily.Series) != 14 {
		t.Errorf("default = %s, %d points; want day, 14", daily.Bucket, len(daily.Series))
	}
	if weekly.Bucket != "week" || len(weekly.Series) >= len(daily.Series) || len(weekly.Series) < 2 {
		t.Errorf("weekly = %s, %d points; want fewer than the 14 days and more than one", weekly.Bucket, len(weekly.Series))
	}
	if monthly.Bucket != "month" || len(monthly.Series) != 2 {
		t.Errorf("monthly = %s, %d points; want October and November", monthly.Bucket, len(monthly.Series))
	}
	for name, o := range map[string]bucketedOverview{"weekly": weekly, "monthly": monthly} {
		if o.findings() != 3 {
			t.Errorf("%s holds %d findings, want the 3 that were added", name, o.findings())
		}
	}
	if code, _ := read("&bucket=year"); code != http.StatusBadRequest {
		t.Errorf("an unknown bucket got %d, want 400", code)
	}
}

// The poster's reasons survive the trip through the submission, so the hub stores what the runner
// printed. A report with no incomplete_reasons key still yields a stored reason when it is not
// complete.
func TestASubmissionCarriesItsIncompleteReasonsIntoTheReview(t *testing.T) {
	var sub Submission
	body := `{"repo":"acme/api","report":{"result":"error","complete":false,"findings":[],"incomplete_reasons":[{"kind":"stage","name":"triage","detail":"timeout"}]}}`
	if err := json.Unmarshal([]byte(body), &sub); err != nil {
		t.Fatal(err)
	}
	got := sub.Review("ci").Incomplete
	if len(got) != 1 || got[0] != (IncompleteReason{Kind: "stage", Name: "triage", Detail: "timeout"}) {
		t.Fatalf("reasons = %+v, want the stage entry", got)
	}
}

func TestGetReviewReturnsWhyAnIncompleteReviewDidNotFinish(t *testing.T) {
	ts, _ := newHub(t)
	cs := connect(t, ts, writeSecret)
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "submit_review", Arguments: map[string]any{
		"repo": "acme/api", "at": "2026-10-31T10:00:00Z",
		"report": map[string]any{"result": "error", "complete": false, "findings": []map[string]any{}, "incomplete_reasons": []map[string]any{{"kind": "stage", "name": "triage", "detail": "timeout"}}},
	}})
	if err != nil || res.IsError {
		t.Fatalf("submit: %v %+v", err, res)
	}
	var kept struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &kept); err != nil || kept.ID == "" {
		t.Fatalf("no id in %v: %v", res.Content[0], err)
	}
	got, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "get_review", Arguments: map[string]any{"id": kept.ID}})
	if err != nil || got.IsError {
		t.Fatalf("get_review: %v %+v", err, got)
	}
	var rv struct {
		Incomplete []IncompleteReason `json:"incomplete"`
	}
	if err := json.Unmarshal([]byte(got.Content[0].(*mcp.TextContent).Text), &rv); err != nil || len(rv.Incomplete) != 1 || rv.Incomplete[0] != (IncompleteReason{Kind: "stage", Name: "triage", Detail: "timeout"}) {
		t.Fatalf("get_review incomplete = %+v (%v), want the triage timeout", rv.Incomplete, err)
	}
}

func TestInsightsHealthReportsAClosedDatabase(t *testing.T) {
	s := openStore(t)
	c := NewComponent(s, nil, nil)
	if err := c.Health(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := c.Health(t.Context()); err == nil {
		t.Fatal("healthy with the SQL pool closed")
	}
}
