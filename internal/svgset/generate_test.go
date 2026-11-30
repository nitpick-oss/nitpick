package svgset

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type scripted struct {
	replies []string
	prompts []string
}

func (s *scripted) Complete(_ context.Context, prompt string) (string, error) {
	s.prompts = append(s.prompts, prompt)
	if len(s.prompts) > len(s.replies) {
		return "", errors.New("no more replies")
	}
	return s.replies[len(s.prompts)-1], nil
}

var spec = Spec{Name: "severity-error", Brief: "An error badge."}

func TestAFencedReplyYieldsTheSVGInsideIt(t *testing.T) {
	c := &scripted{replies: []string{"Here you go:\n```svg\n" + good + "\n```\nHope it helps."}}
	got, err := Generate(context.Background(), c, spec)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if string(got) != good {
		t.Errorf("got %q, want the svg alone", got)
	}
	if len(c.prompts) != 1 {
		t.Errorf("asked %d times, want 1", len(c.prompts))
	}
}

// The retry has to carry the reason, or the second answer is the first again.
func TestARefusedReplyIsSentBackOnceWithTheReason(t *testing.T) {
	bad := strings.Replace(good, "<defs>", "<script/><defs>", 1)
	c := &scripted{replies: []string{bad, good}}

	if _, err := Generate(context.Background(), c, spec); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if len(c.prompts) != 2 {
		t.Fatalf("asked %d times, want 2", len(c.prompts))
	}
	if !strings.Contains(c.prompts[1], "<script> is not allowed") {
		t.Errorf("the retry does not say what was wrong:\n%s", c.prompts[1])
	}
	if strings.Contains(c.prompts[0], "refused") {
		t.Error("the first prompt already carries a refusal")
	}
}

// Two bad answers end it. An unbounded loop here is a loop on someone's credit.
func TestTwoRefusedRepliesEndTheAttemptWithTheReason(t *testing.T) {
	bad := strings.Replace(good, "<defs>", "<script/><defs>", 1)
	c := &scripted{replies: []string{bad, bad, good}}

	_, err := Generate(context.Background(), c, spec)
	if err == nil {
		t.Fatal("a file that never validated was returned")
	}
	if len(c.prompts) != attempts {
		t.Errorf("asked %d times, want %d", len(c.prompts), attempts)
	}
	if !strings.Contains(err.Error(), "<script> is not allowed") || !strings.Contains(err.Error(), spec.Name) {
		t.Errorf("the error does not name the image and the reason: %v", err)
	}
}

func TestAReplyWithNoSVGIsRefused(t *testing.T) {
	c := &scripted{replies: []string{"I cannot draw that.", "Sorry."}}
	if _, err := Generate(context.Background(), c, spec); err == nil || !strings.Contains(err.Error(), "no <svg>") {
		t.Errorf("err = %v, want a refusal that says there was no <svg>", err)
	}
}

func TestAFailureOfTheModelCallIsNotRetriedAsABadDrawing(t *testing.T) {
	c := &scripted{}
	if _, err := Generate(context.Background(), c, spec); err == nil {
		t.Fatal("an unanswered call returned a file")
	}
	if len(c.prompts) != 1 {
		t.Errorf("asked %d times, want 1: a transport failure is not a drawing to correct", len(c.prompts))
	}
}

func TestTheOpenRouterCallCarriesTheKeyAndTheModelAndReturnsTheContent(t *testing.T) {
	var gotAuth, gotModel, gotPrompt string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		var in struct {
			Model    string `json:"model"`
			Messages []struct{ Content string }
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		gotModel, gotPrompt = in.Model, in.Messages[0].Content
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"<svg/>"}}]}`))
	}))
	defer srv.Close()

	got, err := OpenRouter{Key: "k-123", Model: "some/model", BaseURL: srv.URL}.Complete(context.Background(), "draw")
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if got != "<svg/>" || gotAuth != "Bearer k-123" || gotModel != "some/model" || gotPrompt != "draw" {
		t.Errorf("got=%q auth=%q model=%q prompt=%q", got, gotAuth, gotModel, gotPrompt)
	}
}

// A refusal from the service has to reach the operator with its status, and the
// key must not ride along in the message.
func TestAnOpenRouterErrorNamesTheStatusAndNeverTheKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":"model not found"}`, http.StatusNotFound)
	}))
	defer srv.Close()

	_, err := OpenRouter{Key: "k-secret", Model: "nope", BaseURL: srv.URL}.Complete(context.Background(), "draw")
	if err == nil || !strings.Contains(err.Error(), "HTTP 404") || !strings.Contains(err.Error(), "model not found") {
		t.Fatalf("err = %v, want the status and the service's reason", err)
	}
	if strings.Contains(err.Error(), "k-secret") {
		t.Errorf("the key is in the error: %v", err)
	}
}

func TestOpenRouterWithoutAKeyOrModelNeverCalls(t *testing.T) {
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	defer srv.Close()

	for _, o := range []OpenRouter{{Model: "m", BaseURL: srv.URL}, {Key: "k", BaseURL: srv.URL}} {
		if _, err := o.Complete(context.Background(), "x"); err == nil {
			t.Errorf("%+v: no error", o)
		}
	}
	if called {
		t.Error("a request was sent without a key or a model")
	}
}

func TestEveryImageInTheSetHasAUniqueNameAndABrief(t *testing.T) {
	seen := map[string]bool{}
	for _, s := range Specs {
		if s.Name == "" || strings.TrimSpace(s.Brief) == "" {
			t.Errorf("incomplete spec %+v", s)
		}
		if seen[s.Name] {
			t.Errorf("duplicate name %q", s.Name)
		}
		seen[s.Name] = true
	}
}
