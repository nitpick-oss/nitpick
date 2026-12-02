package vcs

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
)

// manifestFake answers the sequence ProposeManifestChange walks and records the writes.
type manifestFake struct {
	defaultBranch string
	head          string
	movedTo       string
	refReads      int
	failSecondRef bool
	refExists     bool
	failCreatePR  bool
	sameTree      bool
	treeEntries   []map[string]any

	treeBody   map[string]any
	commitBody map[string]any
	prBody     map[string]any
	created    string
	deleted    string
	posts      int
}

func (f *manifestFake) handler(t *testing.T) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		// Any owner answers, so a blank one is refused by the guard and not by this fake.
		case r.Method == http.MethodGet && strings.Contains(p, "/repos/") && strings.HasSuffix(p, "/r"):
			_ = json.NewEncoder(w).Encode(map[string]any{"default_branch": f.defaultBranch})
		case r.Method == http.MethodGet && strings.Contains(p, "/git/ref/heads/"):
			f.refReads++
			if f.refReads > 1 && f.failSecondRef {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			sha := f.head
			if f.refReads > 1 && f.movedTo != "" {
				sha = f.movedTo
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ref": "refs/heads/" + f.defaultBranch, "object": map[string]any{"sha": sha}})
		case r.Method == http.MethodGet && strings.Contains(p, "/git/trees/"):
			entries := f.treeEntries
			if entries == nil {
				entries = []map[string]any{{"path": "a.go", "mode": "100644", "type": "blob"}}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"sha": "tree-base", "tree": entries})
		case strings.Contains(p, "/git/commits/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"sha": f.head, "tree": map[string]any{"sha": "tree-base"}})
		case r.Method == http.MethodPost && strings.HasSuffix(p, "/git/trees"):
			f.posts++
			_ = json.NewDecoder(r.Body).Decode(&f.treeBody)
			sha := "tree-new"
			if f.sameTree {
				sha = "tree-base"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"sha": sha})
		case r.Method == http.MethodPost && strings.HasSuffix(p, "/git/commits"):
			f.posts++
			_ = json.NewDecoder(r.Body).Decode(&f.commitBody)
			_ = json.NewEncoder(w).Encode(map[string]any{"sha": "commit99"})
		case r.Method == http.MethodPost && strings.HasSuffix(p, "/git/refs"):
			f.posts++
			if f.refExists {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_ = json.NewEncoder(w).Encode(map[string]any{"message": "Reference already exists"})
				return
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.created, _ = body["ref"].(string)
			_ = json.NewEncoder(w).Encode(map[string]any{"ref": f.created})
		case r.Method == http.MethodPatch && strings.Contains(p, "/git/refs"):
			t.Error("a ref was moved instead of created")
		case r.Method == http.MethodDelete && strings.Contains(p, "/git/refs"):
			f.deleted = p
		case r.Method == http.MethodPost && strings.HasSuffix(p, "/pulls"):
			f.posts++
			if f.failCreatePR {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_ = json.NewEncoder(w).Encode(map[string]any{"message": "refused"})
				return
			}
			_ = json.NewDecoder(r.Body).Decode(&f.prBody)
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 5, "html_url": "https://example/5"})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{})
		}
	}
}

func goodManifestProposal() ManifestProposal {
	return ManifestProposal{Base: "head01", Branch: "nitpick/learn/reply-aa11bb22", Message: "chore: add a learning",
		Title: "chore: add a learning", Body: "reviewed", Content: []byte("{\"version\":1,\"entries\":[]}\n")}
}

func proposeManifest(t *testing.T, f *manifestFake, p ManifestProposal) (*ProposedChange, error) {
	t.Helper()
	if f.defaultBranch == "" {
		f.defaultBranch = "main"
	}
	return newFakeGitHub(t, f.handler(t)).ProposeManifestChange(context.Background(), "o", "r", p)
}

func TestAManifestChangeNeedsAnOwnerAndARepository(t *testing.T) {
	f := &manifestFake{head: "head01", defaultBranch: "main"}
	gh := newFakeGitHub(t, f.handler(t))

	for _, c := range [][2]string{{"", "r"}, {"o", ""}} {
		if _, err := gh.ProposeManifestChange(context.Background(), c[0], c[1], goodManifestProposal()); err == nil || f.posts != 0 {
			t.Errorf("%q/%q: err=%v writes=%d, want a refusal", c[0], c[1], err, f.posts)
		}
	}
}

func TestAManifestChangeIsRefusedWhenTheRepositoryReportsNoDefaultBranch(t *testing.T) {
	f := &manifestFake{head: "head01"}
	gh := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/repos/o/r") {
			_ = json.NewEncoder(w).Encode(map[string]any{})
			return
		}
		f.handler(t)(w, r)
	})

	if _, err := gh.ProposeManifestChange(context.Background(), "o", "r", goodManifestProposal()); err == nil || f.posts != 0 {
		t.Errorf("err=%v writes=%d, want a refusal naming the missing default branch", err, f.posts)
	}
}

func TestAManifestChangeWritesOnePathOntoTheDefaultBranchAsADraft(t *testing.T) {
	f := &manifestFake{head: "head01"}

	got, err := proposeManifest(t, f, goodManifestProposal())

	if err != nil || got == nil || got.Number != 5 {
		t.Fatalf("change = %+v, %v", got, err)
	}
	entries, _ := f.treeBody["tree"].([]any)
	if len(entries) != 1 {
		t.Fatalf("tree entries = %v, want exactly the manifest", f.treeBody["tree"])
	}
	if entry, _ := entries[0].(map[string]any); entry["path"] != ManifestPath || entry["mode"] != "100644" || entry["content"] != string(goodManifestProposal().Content) {
		t.Errorf("entry = %v, want the manifest path as a regular file holding the content given", entry)
	}
	if parents, _ := f.commitBody["parents"].([]any); len(parents) != 1 || parents[0] != "head01" {
		t.Errorf("parents = %v, want the revision the manifest was read at", f.commitBody["parents"])
	}
	if f.created != "refs/heads/nitpick/learn/reply-aa11bb22" {
		t.Errorf("created %q", f.created)
	}
	if base, _ := f.prBody["base"].(string); base != "main" {
		t.Errorf("pull request base = %q, want the default branch", base)
	}
	if draft, _ := f.prBody["draft"].(bool); !draft {
		t.Error("the manifest change was opened as a ready pull request")
	}
}

func TestAManifestChangeIntoANonMainDefaultBranchTargetsIt(t *testing.T) {
	f := &manifestFake{head: "head01", defaultBranch: "trunk"}

	if _, err := proposeManifest(t, f, goodManifestProposal()); err != nil {
		t.Fatal(err)
	}
	if base, _ := f.prBody["base"].(string); base != "trunk" {
		t.Errorf("base = %q, want the repository's default branch", base)
	}
}

func TestAManifestChangeIsRefusedWhenTheDefaultBranchMovedSinceTheRead(t *testing.T) {
	f := &manifestFake{head: "head02"}

	_, err := proposeManifest(t, f, goodManifestProposal())

	if !errors.Is(err, ErrHeadMoved) || f.posts != 0 {
		t.Errorf("err = %v, writes = %d, want ErrHeadMoved and nothing written", err, f.posts)
	}
}

func TestAManifestChangeUnwindsWhenTheDefaultBranchMovesUnderIt(t *testing.T) {
	for name, f := range map[string]*manifestFake{
		"moved":        {head: "head01", movedTo: "head02"},
		"reread fails": {head: "head01", failSecondRef: true},
	} {
		_, err := proposeManifest(t, f, goodManifestProposal())

		if !errors.Is(err, ErrHeadMoved) || !strings.HasSuffix(f.deleted, "nitpick/learn/reply-aa11bb22") || f.prBody != nil {
			t.Errorf("%s: err=%v deleted=%q pr=%v, want ErrHeadMoved, the branch removed and no pull request", name, err, f.deleted, f.prBody)
		}
	}
}

func TestAManifestChangeRefusesABranchItDidNotDerive(t *testing.T) {
	for _, branch := range []string{"main", "nitpick/fix/7-aa11", "nitpick/learn/", "nitpick/learn/../main", "nitpick/learn/UPPER", "refs/heads/nitpick/learn/x", ""} {
		f := &manifestFake{head: "head01"}
		p := goodManifestProposal()
		p.Branch = branch

		if _, err := proposeManifest(t, f, p); err == nil || f.posts != 0 {
			t.Errorf("branch %q: err=%v writes=%d, want a refusal before any write", branch, err, f.posts)
		}
	}
}

func TestAManifestChangeRefusesAnEmptyOrOversizeManifestAndAnUnnamedBase(t *testing.T) {
	for name, edit := range map[string]func(*ManifestProposal){
		"empty":    func(p *ManifestProposal) { p.Content = nil },
		"oversize": func(p *ManifestProposal) { p.Content = []byte(strings.Repeat("x", maxManifestBytes+1)) },
		"no base":  func(p *ManifestProposal) { p.Base = " " },
	} {
		f := &manifestFake{head: "head01"}
		p := goodManifestProposal()
		edit(&p)

		if _, err := proposeManifest(t, f, p); err == nil || f.posts != 0 {
			t.Errorf("%s: err=%v writes=%d", name, err, f.posts)
		}
	}
}

func TestAManifestChangeKeepsTheModeOfAManifestThatExistsAndRefusesANonFile(t *testing.T) {
	f := &manifestFake{head: "head01", treeEntries: []map[string]any{{"path": ManifestPath, "mode": "100755", "type": "blob"}}}
	if _, err := proposeManifest(t, f, goodManifestProposal()); err != nil {
		t.Fatal(err)
	}
	entries, _ := f.treeBody["tree"].([]any)
	if entry, _ := entries[0].(map[string]any); entry["mode"] != "100755" {
		t.Errorf("mode = %v, want the one the file had", entry["mode"])
	}

	for _, mode := range []string{"120000", "160000"} {
		f := &manifestFake{head: "head01", treeEntries: []map[string]any{{"path": ManifestPath, "mode": mode, "type": "blob"}}}
		if _, err := proposeManifest(t, f, goodManifestProposal()); err == nil || f.posts != 0 {
			t.Errorf("mode %s: err=%v writes=%d, want a refusal", mode, err, f.posts)
		}
	}
}

func TestAManifestChangeThatChangesNothingCreatesNothing(t *testing.T) {
	f := &manifestFake{head: "head01", sameTree: true}

	got, err := proposeManifest(t, f, goodManifestProposal())

	if got != nil || err != nil || f.created != "" || f.prBody != nil {
		t.Errorf("got=%v err=%v created=%q pr=%v, want nothing created", got, err, f.created, f.prBody)
	}
}

func TestAManifestChangeReportsAnExistingBranchAndNeverMovesIt(t *testing.T) {
	f := &manifestFake{head: "head01", refExists: true}

	if _, err := proposeManifest(t, f, goodManifestProposal()); !errors.Is(err, ErrRefExists) {
		t.Errorf("err = %v, want ErrRefExists", err)
	}
}

func TestAManifestChangeRemovesItsBranchWhenThePullRequestIsRefused(t *testing.T) {
	f := &manifestFake{head: "head01", failCreatePR: true}

	if _, err := proposeManifest(t, f, goodManifestProposal()); err == nil || !strings.HasSuffix(f.deleted, "nitpick/learn/reply-aa11bb22") {
		t.Errorf("err=%v deleted=%q, want a failure and the branch removed", err, f.deleted)
	}
}

// A forge that returned no head sha would equal an empty Base, so the comparison alone would let
// the write through.
func TestAManifestChangeWithNoBaseIsRefusedEvenWhenTheForgeReportsNoHead(t *testing.T) {
	for _, base := range []string{"", " "} {
		f := &manifestFake{head: ""}
		p := goodManifestProposal()
		p.Base = base

		if _, err := proposeManifest(t, f, p); err == nil || f.posts != 0 {
			t.Errorf("base %q: err=%v writes=%d, want a refusal before any write", base, err, f.posts)
		}
	}
}

func TestTheDefaultBranchHeadNamesTheBranchAndItsRevision(t *testing.T) {
	f := &manifestFake{head: "head01", defaultBranch: "trunk"}
	gh := newFakeGitHub(t, f.handler(t))

	branch, sha, err := gh.DefaultBranchHead(context.Background(), "o", "r")

	if err != nil || branch != "trunk" || sha != "head01" {
		t.Errorf("got %q %q %v, want trunk head01", branch, sha, err)
	}
}

func TestTheDefaultBranchHeadRefusesWhatItCannotName(t *testing.T) {
	gh := newFakeGitHub(t, (&manifestFake{head: "", defaultBranch: "main"}).handler(t))
	if _, _, err := gh.DefaultBranchHead(context.Background(), "o", "r"); err == nil {
		t.Error("a head with no revision was returned")
	}
	if _, _, err := gh.DefaultBranchHead(context.Background(), "", "r"); err == nil {
		t.Error("a blank owner was accepted")
	}
	noBranch := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) { _ = json.NewEncoder(w).Encode(map[string]any{}) })
	if _, _, err := noBranch.DefaultBranchHead(context.Background(), "o", "r"); err == nil {
		t.Error("a repository with no default branch was accepted")
	}
}
