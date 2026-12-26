package insights

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func TestInventoryStoreReplacesSnapshotsAndSanitizesAdvisoryURLs(t *testing.T) {
	store := openStore(t)
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()

	gotPkgs, gotVulns, err := store.ReplaceRepoInventory(ctx, "acme/api", "r1",
		[]Package{
			{Ecosystem: "go", Name: "github.com/acme/sdk", Version: "v1.0.0", ManifestPath: "go.mod", Direct: true},
			{Ecosystem: "npm", Name: "lodash", Version: "4.17.20", ManifestPath: "web/package.json", Direct: true},
		}, true,
		[]Vulnerability{
			{AdvisoryID: "GHSA-1111", Package: "lodash", Ecosystem: "npm", Version: "4.17.20", FixedVersion: "4.17.21", Severity: "critical", Title: "Prototype pollution", URL: "https://github.com/advisories/GHSA-1111"},
			{AdvisoryID: "CVE-2026-9999", Package: "sdk", Ecosystem: "go", Version: "v1.0.0", Severity: "warning", Title: "Bad URL advisory", URL: "javascript:alert(1)"},
		}, true, now)
	if err != nil {
		t.Fatal(err)
	}
	if gotPkgs != 2 || gotVulns != 2 {
		t.Fatalf("ReplaceRepoInventory stored (%d, %d), want (2, 2)", gotPkgs, gotVulns)
	}

	pkgs, err := store.ListPackages(ctx, PackageQuery{Repo: "acme/api", Ecosystem: "go"})
	if err != nil || pkgs.Total != 1 || pkgs.Items[0].Name != "github.com/acme/sdk" {
		t.Fatalf("ListPackages = %+v, err=%v", pkgs, err)
	}

	vulns, err := store.ListVulnerabilities(ctx, VulnerabilityQuery{Repo: "acme/api"})
	if err != nil || vulns.Total != 2 {
		t.Fatalf("ListVulnerabilities = %+v, err=%v", vulns, err)
	}
	if vulns.Items[0].AdvisoryID != "GHSA-1111" || vulns.Items[0].URL != "https://github.com/advisories/GHSA-1111" {
		t.Errorf("first vuln (highest severity) = %+v", vulns.Items[0])
	}
	if vulns.Items[1].URL != "" {
		t.Errorf("javascript: advisory URL was not stripped: %q", vulns.Items[1].URL)
	}

	// Replacing with an empty vulnerability slice clears stale advisories after remediation.
	if _, _, err := store.ReplaceRepoInventory(ctx, "acme/api", "r2", nil, false, []Vulnerability{}, true, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	vulnsAfter, err := store.ListVulnerabilities(ctx, VulnerabilityQuery{Repo: "acme/api"})
	if err != nil || vulnsAfter.Total != 0 {
		t.Fatalf("vulnsAfter = %+v, err=%v, want 0", vulnsAfter, err)
	}
	// Packages were not replaced (replacePackages=false), so both remain.
	pkgsAfter, err := store.ListPackages(ctx, PackageQuery{Repo: "acme/api"})
	if err != nil || pkgsAfter.Total != 2 {
		t.Fatalf("pkgsAfter = %+v, err=%v, want 2", pkgsAfter, err)
	}
}

func TestInventoryHTTPRoutesEnforceRolesAndFilterResults(t *testing.T) {
	ts, _ := newHub(t)

	payload := `{"repo":"acme/api","packages":[{"ecosystem":"go","name":"github.com/acme/lib","version":"v2.0.0","manifest_path":"go.mod","direct":true}],"vulnerabilities":[{"advisory_id":"CVE-2026-0001","package":"github.com/acme/lib","ecosystem":"go","version":"v2.0.0","fixed_version":"v2.0.1","severity":"error","title":"Header injection","url":"https://osv.dev/vulnerability/CVE-2026-0001"}]}`
	if code, _ := do(t, http.MethodPost, ts.URL+"/v1/insights/inventory", readSecret, payload); code != http.StatusForbidden {
		t.Fatalf("read token POST inventory = %d, want 403", code)
	}
	if code, body := do(t, http.MethodPost, ts.URL+"/v1/insights/inventory", writeSecret, payload); code != http.StatusOK {
		t.Fatalf("write token POST inventory = %d: %s", code, body)
	}
	if code, _ := do(t, http.MethodGet, ts.URL+"/v1/insights/packages", "", ""); code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET packages = %d, want 401", code)
	}
	code, body := do(t, http.MethodGet, ts.URL+"/v1/insights/vulnerabilities?severity=error", readSecret, "")
	if code != http.StatusOK {
		t.Fatalf("GET vulnerabilities = %d: %s", code, body)
	}
	var page VulnerabilitiesPage
	if err := json.Unmarshal([]byte(body), &page); err != nil || page.Total != 1 || page.Items[0].AdvisoryID != "CVE-2026-0001" {
		t.Fatalf("vulnerabilities page = %+v (err=%v)", page, err)
	}
}

func TestInventoryNormalizesVulnerabilitySeveritiesBeforeStorage(t *testing.T) {
	s := openStore(t)
	if _, _, err := s.ReplaceRepoInventory(t.Context(), "acme/api", "", nil, false, []Vulnerability{
		{AdvisoryID: "A", Package: "pkg", Severity: " HIGH "},
		{AdvisoryID: "B", Package: "pkg", Severity: "unrecognized"},
	}, true, t0); err != nil {
		t.Fatal(err)
	}
	page, err := s.ListVulnerabilities(t.Context(), VulnerabilityQuery{Repo: "acme/api"})
	if err != nil || len(page.Items) != 2 || page.Items[0].Severity != "error" || page.Items[1].Severity != "warning" {
		t.Fatalf("severity order: %+v, %v", page, err)
	}
}
