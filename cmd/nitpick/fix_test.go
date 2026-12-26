package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/autofix"
	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/converse"
	"github.com/nitpick-oss/nitpick/internal/fix"
	"github.com/nitpick-oss/nitpick/internal/review"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

func TestRunFixRefusesClosedFixBranchAndDeniedPaths(t *testing.T) {
	const repoRoute = "/api/v3/repos/owner/repo"
	const pullRoute = repoRoute + "/pulls/1"
	for _, tc := range []struct {
		name, state, branch, path, want string
		wantThread, wantRead            bool
	}{
		{name: "closed", state: "closed", branch: "feature", want: "pull request is closed"},
		{name: "fix branch", state: "open", branch: "nitpick/fix/1-example", want: "itself a fix"},
		{name: "denied path", state: "open", branch: "feature", path: "scripts/fixture.txt", want: "not eligible", wantThread: true},
		{name: "invalid path", state: "open", branch: "feature", path: ".", want: "not eligible", wantThread: true},
		{name: "oversized file", state: "open", branch: "feature", path: "fixture.txt", want: "not eligible", wantThread: true, wantRead: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			threadCalls, reads, replies := 0, 0, 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.Method + " " + r.URL.Path {
				case "GET " + repoRoute + "/collaborators/asker/permission":
					_, _ = io.WriteString(w, `{"permission":"write"}`)
				case "GET " + pullRoute:
					_, _ = fmt.Fprintf(w, `{"state":%q,"head":{"ref":%q,"sha":"abc123","repo":{"full_name":"owner/repo"}},"base":{"repo":{"full_name":"owner/repo"}}}`, tc.state, tc.branch)
				case "GET " + repoRoute + "/commits/abc123":
					_, _ = io.WriteString(w, `{}`)
				case "GET /api/v3/user":
					_, _ = io.WriteString(w, `{"id":42}`)
				case "GET " + pullRoute + "/comments":
					threadCalls++
					_, _ = io.WriteString(w, `[{"id":1,"user":{"id":42},"body":"Fixture finding <!-- open-nitpick -->"}]`)
				case "GET " + repoRoute + "/contents/fixture.txt":
					reads++
					content := strings.Repeat("x", autofix.DefaultGuards().MaxFileBytes+1)
					_, _ = fmt.Fprintf(w, `{"type":"file","encoding":"base64","content":%q}`, base64.StdEncoding.EncodeToString([]byte(content)))
				case "POST " + pullRoute + "/comments":
					replies++
					var msg struct{ Body string }
					if err := json.NewDecoder(r.Body).Decode(&msg); err != nil || !strings.Contains(msg.Body, tc.want) {
						t.Errorf("reply = %q, decode error = %v; want %q", msg.Body, err, tc.want)
					}
					_, _ = io.WriteString(w, `{}`)
				default:
					t.Errorf("unexpected forge request: %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			gh, err := vcs.NewGitHub(vcs.GitHubOptions{BaseURL: server.URL, Token: "fixture"})
			if err != nil {
				t.Fatal(err)
			}
			cfg := &config.Config{}
			cfg.Models.Fix = &config.ModelSpec{Provider: "unexpected-model-build", Model: "fixture"}
			ref := vcs.Ref{Owner: "owner", Repo: "repo", Number: 1}
			ev := &converse.Event{Author: "asker", Association: "OWNER", Inline: true, RootID: 1, Path: tc.path, Line: 1}
			if err := runFix(t.Context(), gh, cfg, ref, ev, false, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
				t.Fatalf("runFix: %v", err)
			}
			if (threadCalls == 1) != tc.wantThread || (reads == 1) != tc.wantRead || threadCalls > 1 || reads > 1 || replies != 1 {
				t.Errorf("thread calls = %d (want one: %t), reads = %d (want one: %t), replies = %d (want one)", threadCalls, tc.wantThread, reads, tc.wantRead, replies)
			}
		})
	}
}

func TestFixAllLeavesOutAFindingNoCheckSettledAndCountsIt(t *testing.T) {
	comments := []vcs.PriorComment{
		{Path: "a.go", Line: 3, Fingerprint: "ok", Body: "A real finding"},
		{Path: "b.go", Line: 4, Fingerprint: "doubt", Body: "Another\n\n> [!NOTE]\n> " + review.NotSettled + " The validation check could not decide: expert validation did not run"},
		{Path: "", Line: 0, Fingerprint: "gone", Body: "No longer on the diff"},
	}
	got, leftOut := findingsToApply(comments)
	if len(got) != 1 || got[0].Path != "a.go" || leftOut != 1 {
		t.Errorf("findings = %+v, left out %d, want only a.go and one left out", got, leftOut)
	}
}

func TestTheReplyToAFixSaysWhenFindingsWereLeftOutOrTheOneAskedForWasUnsettled(t *testing.T) {
	settled := []fix.Finding{{Path: "a.go", Line: 1, Body: "fine"}}
	unsettled := []fix.Finding{{Path: "a.go", Line: 1, Body: "x\n> " + review.NotSettled + " could not decide"}}
	if got := unsettledNote(settled, 0); got != "" {
		t.Errorf("a settled finding got a note: %q", got)
	}
	if got := unsettledNote(settled, 2); !strings.Contains(got, "2 findings") || !strings.Contains(got, "left out") {
		t.Errorf("left-out findings are not counted: %q", got)
	}
	if got := unsettledNote(unsettled, 0); !strings.Contains(got, "no check settled") {
		t.Errorf("an unsettled finding applied on request was not flagged: %q", got)
	}
}

func TestAFixAskedForOnAPartialConfirmationSaysWhatTheExpertDidNotSeeAndNotThatNothingSettledIt(t *testing.T) {
	partial := []fix.Finding{{Path: "a.go", Line: 1, Body: "x\n\n> [!NOTE]\n> " + review.NotSettled + " An expert confirmed it against part of the evidence (3 file(s) left out for length)."}}
	got := unsettledNote(partial, 0)
	if !strings.Contains(got, "part of the evidence only") || strings.Contains(got, "no check settled") {
		t.Errorf("a partial confirmation applied on request was described as one nobody checked: %q", got)
	}
	// A bulk request still leaves it out: only a request on its own thread applies it.
	comments := []vcs.PriorComment{{Path: "a.go", Line: 3, Fingerprint: "p", Body: partial[0].Body}}
	if kept, leftOut := findingsToApply(comments); len(kept) != 0 || leftOut != 1 {
		t.Errorf("a bulk fix applied a partial confirmation: kept=%+v leftOut=%d", kept, leftOut)
	}
}
