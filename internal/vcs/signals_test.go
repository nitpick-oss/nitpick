package vcs

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

const secretText = "my-private-token-is-hunter2"

func threadNode(resolved, outdated bool, by, root string, id int, body string) map[string]any {
	node := map[string]any{"isResolved": resolved, "isOutdated": outdated, "path": "a.go",
		"comments": map[string]any{"nodes": []map[string]any{{"body": body, "author": map[string]any{"login": root, "databaseId": id}}}}}
	if by != "" {
		node["resolvedBy"] = map[string]any{"login": by}
	}
	return node
}

func factsServer(t *testing.T, prs ...map[string]any) *GitHub {
	t.Helper()
	gh := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/graphql" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{
			"pullRequests": map[string]any{"nodes": prs}}}})
	})
	gh.actorID = 42
	gh.actorLogin = "nitpick[bot]"
	return gh
}

func pull(number int, fork, more bool, threads ...map[string]any) map[string]any {
	return map[string]any{"number": number, "isCrossRepository": fork, "author": map[string]any{"login": "zelda"},
		"reviewThreads": map[string]any{"pageInfo": map[string]any{"hasNextPage": more}, "nodes": threads}}
}

func TestAThreadIsOursOnlyWhenTheReviewerWroteItAndItCarriesItsFingerprint(t *testing.T) {
	finding := "A finding.\n" + DefaultBotMarker + "\n" + fingerprintMarker("aa11", "style")
	gh := factsServer(t, pull(1, false, false,
		threadNode(true, false, "maria", "nitpick", 42, finding),
		threadNode(true, false, "maria", "nitpick", 43, finding),
		threadNode(true, false, "maria", "nitpick", 42, fingerprintMarker("aa11", "style")),
		threadNode(true, false, "maria", "nitpick", 42, "A comment the reviewer wrote with no fingerprint."),
	))

	got, err := gh.MergedThreadFacts(t.Context(), "o", "r", 10)
	if err != nil || len(got.Facts) != 4 {
		t.Fatalf("facts=%v err=%v", got, err)
	}
	ours := []bool{got.Facts[0].Ours, got.Facts[1].Ours, got.Facts[2].Ours, got.Facts[3].Ours}
	if ours[0] != true || ours[1] != false || ours[2] != false || ours[3] != false {
		t.Errorf("ours = %v, want [true false false false]: a pasted copy and an unmarked comment are not the reviewer's findings", ours)
	}
	if got.Facts[0].Class != "style" || got.Facts[0].Fingerprint != "aa11" || got.Facts[0].ResolvedBy != "maria" || got.Facts[0].PRAuthor != "zelda" {
		t.Errorf("fact = %+v", got.Facts[0])
	}
}

func TestNoCommentTextSurvivesTheRead(t *testing.T) {
	finding := secretText + "\n" + DefaultBotMarker + "\n" + fingerprintMarker("aa11", "style")
	gh := factsServer(t, pull(1, false, false, threadNode(true, false, "maria", "nitpick", 42, finding)))

	got, err := gh.MergedThreadFacts(t.Context(), "o", "r", 10)
	if err != nil {
		t.Fatal(err)
	}

	if dump := fmt.Sprintf("%+v", got); strings.Contains(dump, secretText) || strings.Contains(dump, "hunter2") {
		t.Errorf("the comment text is in the result: %s", dump)
	}
}

func TestAForkAndATruncatedPullRequestAreMarkedAndOutdatedIsKept(t *testing.T) {
	finding := "x\n" + DefaultBotMarker + "\n" + fingerprintMarker("aa11", "style")
	gh := factsServer(t, pull(1, true, true, threadNode(true, true, "", "nitpick", 42, finding)))

	got, err := gh.MergedThreadFacts(t.Context(), "o", "r", 10)
	if err != nil {
		t.Fatal(err)
	}

	f := got.Facts[0]
	if !f.Fork || !f.Outdated || f.ResolvedBy != "" || got.Truncated != 1 || got.PullRequests != 1 {
		t.Errorf("fact=%+v truncated=%d pull requests=%d, want a fork, outdated, no resolver, one truncated", f, got.Truncated, got.PullRequests)
	}
}

func TestTheNumberOfPullRequestsReadIsBounded(t *testing.T) {
	gh := factsServer(t)
	for _, n := range []int{0, -1, 101} {
		if _, err := gh.MergedThreadFacts(t.Context(), "o", "r", n); err == nil {
			t.Errorf("a read of %d pull requests was accepted", n)
		}
	}
	if _, err := gh.MergedThreadFacts(t.Context(), "", "r", 5); err == nil {
		t.Error("a read with no owner was accepted")
	}
}

func TestForgeFailuresAreToldApart(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   map[string]any
		is     error
	}{
		{"rate limit message", 200, map[string]any{"errors": []map[string]any{{"message": "API rate limit exceeded"}}}, ErrRateLimited},
		{"too many requests", 429, map[string]any{}, ErrRateLimited},
		{"forbidden", 403, map[string]any{}, ErrReadRefused},
		{"not accessible", 200, map[string]any{"errors": []map[string]any{{"message": "Resource not accessible by integration"}}}, ErrReadRefused},
	}
	for _, tc := range cases {
		gh := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			_ = json.NewEncoder(w).Encode(tc.body)
		})

		_, err := gh.MergedThreadFacts(t.Context(), "o", "r", 5)

		if err == nil || !errorsIs(err, tc.is) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.is)
		}
	}
}

func TestAnUnclassifiedForgeErrorIsNeitherRateLimitedNorRefused(t *testing.T) {
	gh := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]any{{"message": "something odd"}}})
	})

	_, err := gh.MergedThreadFacts(t.Context(), "o", "r", 5)

	if err == nil || errorsIs(err, ErrRateLimited) || errorsIs(err, ErrReadRefused) {
		t.Errorf("err = %v, want a plain error", err)
	}
}

func TestLoginsFromTheTwoAPIsAreTheSameAccount(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{{"nitpick[bot]", "nitpick", true}, {"Nitpick", "nitpick[bot]", true}, {"a", "b", false}, {"", "", false}, {"[bot]", "", false}} {
		if got := sameAccount(tc.a, tc.b); got != tc.want {
			t.Errorf("sameAccount(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

func errorsIs(err, target error) bool { return errors.Is(err, target) }
