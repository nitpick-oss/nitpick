package skillsmcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func fsWith(files map[string]string) fstest.MapFS {
	m := fstest.MapFS{}
	for p, c := range files {
		m["skills/"+p] = &fstest.MapFile{Data: []byte(c)}
	}
	return m
}

const refunds = "---\nname: refunds\ndescription: Process refunds\nlicense: Apache-2.0\n---\n# Refunds\n"

func catalog(t *testing.T) *Catalog {
	t.Helper()
	c, err := New(fsWith(map[string]string{
		"refunds/SKILL.md":         refunds,
		"refunds/examples/mail.md": "hello",
		"audit/SKILL.md":           "---\nname: audit\ndescription: Audit things\n---\nbody",
	}), "skills")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestEveryFileIsListedWithItsDigestAndSizeAndNothingElse(t *testing.T) {
	var got Skill
	for _, s := range catalog(t).Skills() {
		if s.URI == "skill://refunds/SKILL.md" {
			got = s
		}
	}
	if len(got.Resources) != 2 {
		t.Fatalf("resources = %+v, want SKILL.md and examples/mail.md only", got.Resources)
	}
	sum := sha256.Sum256([]byte("hello"))
	byURI := map[string]File{}
	for _, f := range got.Resources {
		byURI[f.URI] = f
	}
	want := File{URI: "skill://refunds/examples/mail.md", Digest: "sha256:" + hex.EncodeToString(sum[:]), Size: 5}
	if byURI[want.URI] != want {
		t.Errorf("mail.md = %+v, want %+v", byURI[want.URI], want)
	}
	if md := byURI["skill://refunds/SKILL.md"]; md.Size != len(refunds) || !strings.HasPrefix(md.Digest, "sha256:") || len(md.Digest) != 71 {
		t.Errorf("SKILL.md entry = %+v", md)
	}
}

func TestFrontmatterIsCopiedVerbatimIncludingFieldsTheServerDoesNotKnow(t *testing.T) {
	for _, s := range catalog(t).Skills() {
		if s.URI == "skill://refunds/SKILL.md" && s.Frontmatter["license"] != "Apache-2.0" {
			t.Fatalf("frontmatter = %v, want license passed through", s.Frontmatter)
		}
	}
}

func TestACatalogIsRefusedWhenASkillBreaksTheExtensionsRules(t *testing.T) {
	cases := map[string]map[string]string{
		"name differs from the directory": {"x/SKILL.md": "---\nname: y\ndescription: d\n---\n"},
		"no description":                  {"x/SKILL.md": "---\nname: x\n---\n"},
		"no frontmatter":                  {"x/SKILL.md": "# x"},
		"unclosed frontmatter":            {"x/SKILL.md": "---\nname: x\ndescription: d\n"},
		"no SKILL.md":                     {"x/other.md": "x"},
	}
	for name, files := range cases {
		if _, err := New(fsWith(files), "skills"); err == nil {
			t.Errorf("%s: built a catalog", name)
		}
	}
	if _, err := New(fsWith(map[string]string{}), "skills"); err == nil {
		t.Error("an empty catalog was built, so a missing embed would serve no skills in silence")
	}
}

func TestSubsetNamesASkillThatDoesNotExistInTheError(t *testing.T) {
	if _, err := catalog(t).Subset("refunds", "nope"); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("err = %v", err)
	}
	sub, err := catalog(t).Subset("audit")
	if err != nil || len(sub.Skills()) != 1 {
		t.Fatalf("subset = %v, %v", sub, err)
	}
	if _, ok := sub.bytes["skill://refunds/SKILL.md"]; ok {
		t.Error("a subset still holds the bytes of a skill it dropped")
	}
}

func call(t *testing.T, method, params string) *jsonrpc.Response {
	t.Helper()
	msg, err := jsonrpc.DecodeMessage([]byte(`{"jsonrpc":"2.0","id":1,"method":"` + method + `","params":` + params + `}`))
	if err != nil {
		t.Fatal(err)
	}
	r, ok := catalog(t).Answer(msg)
	if !ok {
		t.Fatalf("%s was not handled", method)
	}
	return r
}

func TestSkillsGetAnswersForAListedSkillAndRefusesAnUnknownOne(t *testing.T) {
	r := call(t, "skills/get", `{"uri":"skill://audit/SKILL.md"}`)
	var out struct {
		ResultType string `json:"resultType"`
		Skill      Skill  `json:"skill"`
	}
	if r.Error != nil || json.Unmarshal(r.Result, &out) != nil || out.ResultType != "complete" || out.Skill.Frontmatter["name"] != "audit" {
		t.Fatalf("get = %+v %s", r.Error, r.Result)
	}
	if r := call(t, "skills/get", `{"uri":"skill://nope/SKILL.md"}`); r.Error == nil {
		t.Error("an unknown skill was answered as success")
	}
	if r := call(t, "skills/get", `{}`); r.Error == nil {
		t.Error("a request without a uri was answered as success")
	}
}

func TestOnlySkillsRequestsAreAnsweredHere(t *testing.T) {
	c := catalog(t)
	for _, in := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","method":"skills/list"}`, // a notification has no reply
		`{"jsonrpc":"2.0","id":1,"result":{}}`,
	} {
		msg, err := jsonrpc.DecodeMessage([]byte(in))
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := c.Answer(msg); ok {
			t.Errorf("%s was taken from the SDK", in)
		}
	}
}

func TestAServerOverTheWrappedPipeServesSkillsAndStillServesItsTools(t *testing.T) {
	c := catalog(t)
	s := mcp.NewServer(&mcp.Implementation{Name: "t", Version: "1"}, Options(nil))
	c.Register(s)
	mcp.AddTool(s, &mcp.Tool{Name: "ping", Description: "d"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "pong"}}}, nil, nil
	})
	ct, st := mcp.NewInMemoryTransports()
	go func() { _ = s.Run(context.Background(), c.Wrap(st)) }()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "1"}, nil).Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	if _, ok := cs.InitializeResult().Capabilities.Extensions[Extension]; !ok {
		t.Fatalf("the extension is not declared: %+v", cs.InitializeResult().Capabilities.Extensions)
	}
	if res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "ping"}); err != nil || res.Content[0].(*mcp.TextContent).Text != "pong" {
		t.Fatalf("a tool call through the wrapper: %v %+v", err, res)
	}
	read, err := cs.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: "skill://refunds/SKILL.md"})
	if err != nil || read.Contents[0].Text != refunds {
		t.Fatalf("read = %v %+v", err, read)
	}
	// The bytes a host reads are the bytes the listing digested.
	sum := sha256.Sum256([]byte(read.Contents[0].Text))
	for _, sk := range c.Skills() {
		for _, f := range sk.Resources {
			if f.URI == "skill://refunds/SKILL.md" && f.Digest != "sha256:"+hex.EncodeToString(sum[:]) {
				t.Errorf("listed digest %s does not match the bytes served", f.Digest)
			}
		}
	}
}

func TestTheHTTPHandlerAnswersSkillsAndPassesEverythingElseOnWithItsBody(t *testing.T) {
	var seen string
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		seen = string(b)
	})
	h := catalog(t).Handler(next)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":7,"method":"skills/list"}`)))
	var out struct {
		Result struct {
			Skills []Skill `json:"skills"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Result.Skills) != 2 || seen != "" {
		t.Fatalf("list: %v %s (next saw %q)", err, rec.Body, seen)
	}

	body := `{"jsonrpc":"2.0","id":8,"method":"tools/list"}`
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/mcp", strings.NewReader(body)))
	if seen != body {
		t.Fatalf("next saw %q, want the original body", seen)
	}

	seen = ""
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/mcp", nil))
	big := strings.Repeat("x", maxBody+1)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/mcp", strings.NewReader(big)))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("an oversize body got %d", rec.Code)
	}
}
