package insights

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestRepoPolicyStoreUpsertsRedactsAndFilters(t *testing.T) {
	store := openStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

	saved, err := store.UpsertRepoPolicy(ctx, RepoPolicy{
		Repo:          "acme/api",
		ReviewMode:    "deep",
		MinSeverity:   "warning",
		FailOn:        "error",
		WholePR:       true,
		Analyzers:     []string{"golangci-lint", "gitleaks"},
		CustomRules:   []string{"Never leak ghp_012345678901234567890123456789012345"},
		LearningsMode: "approve",
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(saved.CustomRules[0], "ghp_012345") {
		t.Fatalf("secret in custom rule was not scrubbed: %q", saved.CustomRules[0])
	}

	items, err := store.ListRepoPolicies(ctx, "", "gitleaks")
	if err != nil || len(items) != 1 || items[0].Repo != "acme/api" {
		t.Fatalf("ListRepoPolicies = %+v, err=%v", items, err)
	}
}

func TestRelationshipsDeriveAndHTTPRoutesEnforceRoles(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	derived := DerivePackageRelationships("acme/web", []struct{ Ecosystem, Name, Version string }{
		{Ecosystem: "go", Name: "github.com/acme/sdk", Version: "v1.2.0"},
		{Ecosystem: "npm", Name: "@acme/ui-kit", Version: "2.0.0"},
		{Ecosystem: "go", Name: "github.com/acme/web", Version: "v0.0.0"}, // self edge excluded
	}, []string{"acme/sdk", "acme/ui-kit", "acme/web"}, now)
	if len(derived) != 2 {
		t.Fatalf("derived edges = %+v, want 2", derived)
	}

	ts, _ := newHub(t)
	polBody := `{"repo":"acme/web","review_mode":"deep","min_severity":"info","fail_on":"error","whole_pr":true,"analyzers":["oxlint"]}`
	if code, _ := do(t, http.MethodPost, ts.URL+"/v1/insights/policies", readSecret, polBody); code != http.StatusForbidden {
		t.Fatalf("read token POST policies = %d, want 403", code)
	}
	if code, body := do(t, http.MethodPost, ts.URL+"/v1/insights/policies", writeSecret, polBody); code != http.StatusOK {
		t.Fatalf("write token POST policies = %d: %s", code, body)
	}

	relBody := `{"source_repo":"acme/web","edges":[{"target_repo":"acme/sdk","kind":"package_dependency","ecosystem":"go","package":"github.com/acme/sdk","version":"v1.2.0"}]}`
	if code, body := do(t, http.MethodPost, ts.URL+"/v1/insights/relationships", writeSecret, relBody); code != http.StatusOK {
		t.Fatalf("write token POST relationships = %d: %s", code, body)
	}

	code, body := do(t, http.MethodGet, ts.URL+"/v1/insights/relationships?repo=acme/sdk", readSecret, "")
	if code != http.StatusOK {
		t.Fatalf("GET relationships = %d: %s", code, body)
	}
	var view RelationshipsView
	if err := json.Unmarshal([]byte(body), &view); err != nil || len(view.Edges) != 1 || len(view.Nodes) != 2 {
		t.Fatalf("relationships view = %+v, err=%v", view, err)
	}
}

func TestReviewIngestionPopulatesPackagesPolicyAndDerivedRelationships(t *testing.T) {
	ts, _ := newHub(t)

	sdkSub := `{"repo":"acme/sdk","ref":"main","commit":"1111111","at":"2026-12-19T12:00:00Z","report":{"result":"clean","complete":true,"findings":[]}}`
	if code, body := do(t, http.MethodPost, ts.URL+"/v1/reviews", writeSecret, sdkSub); code != http.StatusCreated {
		t.Fatalf("POST sdk review = %d: %s", code, body)
	}

	manualRel := `{"source_repo":"acme/api","edges":[{"target_repo":"acme/auth","kind":"service_call","ecosystem":"grpc","package":"acme.auth.v1"}]}`
	if code, body := do(t, http.MethodPost, ts.URL+"/v1/insights/relationships", writeSecret, manualRel); code != http.StatusOK {
		t.Fatalf("POST manual relationship = %d: %s", code, body)
	}

	apiSub := `{"repo":"acme/api","ref":"pull/9","commit":"2222222","at":"2026-12-19T12:05:00Z","report":{"result":"clean","complete":true,"findings":[],"packages":[{"ecosystem":"go","name":"github.com/acme/sdk","version":"v1.4.0","manifest_path":"go.mod","direct":true}],"policy":{"review_mode":"deep","min_severity":"warning","fail_on":"error","whole_pr":true,"analyzers":["golangci-lint"],"learnings_mode":"auto"}}}`
	if code, body := do(t, http.MethodPost, ts.URL+"/v1/reviews", writeSecret, apiSub); code != http.StatusCreated {
		t.Fatalf("POST api review = %d: %s", code, body)
	}

	code, body := do(t, http.MethodGet, ts.URL+"/v1/insights/relationships?repo=acme/api", readSecret, "")
	if code != http.StatusOK {
		t.Fatalf("GET relationships = %d: %s", code, body)
	}
	var view RelationshipsView
	if err := json.Unmarshal([]byte(body), &view); err != nil {
		t.Fatal(err)
	}
	if len(view.Edges) != 2 {
		t.Fatalf("relationships = %+v, want manual acme/auth edge preserved beside derived acme/sdk edge", view.Edges)
	}

	code, body = do(t, http.MethodGet, ts.URL+"/v1/insights/rules?repo=acme/api", readSecret, "")
	if code != http.StatusOK || !strings.Contains(body, `"review_mode":"deep"`) {
		t.Fatalf("GET rules = %d: %s", code, body)
	}
}

func TestRelationshipsPreserveLongGoModulePackageNames(t *testing.T) {
	// Mutation: redact slash/hyphenated Go module paths >=32 chars after the
	// dot and stored packages/relationships corrupt into github.REDACTED.
	store := openStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	const mod = "github.com/jdziat/go-agent-harnesses/core"
	if _, _, err := store.ReplaceRepoInventory(ctx, "jdziat/consumer", "rev-1", []Package{{
		Ecosystem: "go", Name: mod, Version: "v0.0.0", ManifestPath: "go.mod", Direct: true,
	}}, true, nil, false, now); err != nil {
		t.Fatal(err)
	}
	page, err := store.ListPackages(ctx, PackageQuery{Repo: "jdziat/consumer"})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].Name != mod {
		t.Fatalf("stored package = %+v, want %q", page.Items, mod)
	}

	if _, err := store.ReplaceRepoRelationships(ctx, "jdziat/consumer", []Relationship{{
		TargetRepo: "jdziat/go-agent-harnesses",
		Kind:       "package_dependency",
		Ecosystem:  "go",
		Package:    mod,
		Version:    "v0.0.0",
	}}, now); err != nil {
		t.Fatal(err)
	}
	view, err := store.ListRelationships(ctx, "jdziat/consumer", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Edges) != 1 || view.Edges[0].Package != mod {
		t.Fatalf("stored relationship = %+v, want package %q", view.Edges, mod)
	}
}
