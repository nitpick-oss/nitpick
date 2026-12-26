package vcs

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestForgeApprovalRequiresReviewedAndLiveHeads(t *testing.T) {
	for _, forge := range []struct {
		name string
		new  func(string) (Provider, error)
	}{
		{"bitbucket", func(base string) (Provider, error) {
			return NewBitbucket(BitbucketOptions{BaseURL: base, Token: "test"})
		}},
		{"azuredevops", func(base string) (Provider, error) {
			return NewAzureDevOps(AzureDevOpsOptions{BaseURL: base, Token: "test", ReviewerID: "test-reviewer"})
		}},
		{"gitlab", func(base string) (Provider, error) {
			return NewGitLab(GitLabOptions{BaseURL: base, Token: "test"})
		}},
	} {
		for _, tc := range []struct {
			name, reviewed, live string
		}{
			{"missing reviewed head", "", "head"},
			{"missing live head", "head", ""},
			{"matching heads", "head", "head"},
		} {
			t.Run(forge.name+"/"+tc.name, func(t *testing.T) {
				var writes atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodGet {
						writes.Add(1)
						w.WriteHeader(http.StatusOK)
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{
						"source":                map[string]any{"commit": map[string]string{"hash": tc.live}},
						"lastMergeSourceCommit": map[string]string{"commitId": tc.live},
						"diff_refs":             map[string]string{"head_sha": tc.live},
					})
				}))
				defer server.Close()
				provider, err := forge.new(server.URL)
				if err != nil {
					t.Fatal(err)
				}
				err = provider.PublishReview(t.Context(), Ref{Owner: "acme", Repo: "api", Number: 1}, Review{Head: tc.reviewed, Event: EventApprove})
				if tc.reviewed != "" && tc.live != "" {
					if err != nil || writes.Load() == 0 {
						t.Fatalf("approval with matching heads: err = %v, writes = %d", err, writes.Load())
					}
					return
				}
				if err == nil || writes.Load() != 0 {
					t.Fatalf("approval without both heads: err = %v, writes = %d", err, writes.Load())
				}
				if tc.live == "" && !errors.Is(err, ErrHeadMoved) {
					t.Errorf("err = %v, want ErrHeadMoved", err)
				}
			})
		}
	}
}
