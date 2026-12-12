package access

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func someSystem() System {
	return System{
		Components: []string{"access", "gateway"}, Providers: []string{"github"}, Database: "postgres",
		Started: time.Now().Add(-90 * time.Second),
		Limits:  map[string]string{"read": "2m0s", "write": "2m0s"},
	}
}

func TestAnAdministratorSeesWhatTheServerIsAndWhatItWasStartedWith(t *testing.T) {
	sys := someSystem()
	s := newSiteFull(t, nil, &sys)
	s.signIn("root", "root")
	code, body := s.get("/v1/admin/system")
	if code != http.StatusOK {
		t.Fatalf("system = %d %s", code, body)
	}
	var got struct {
		Version       string            `json:"version"`
		Commit        string            `json:"commit"`
		GoVersion     string            `json:"go_version"`
		Stamped       bool              `json:"stamped"`
		Components    []string          `json:"components"`
		Providers     []string          `json:"providers"`
		Database      string            `json:"database"`
		UptimeSeconds int64             `json:"uptime_seconds"`
		Limits        map[string]string `json:"limits"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if got.Version == "" || got.Commit == "" || !strings.HasPrefix(got.GoVersion, "go") {
		t.Errorf("build = %+v, want a version, a commit and a Go version", got)
	}
	if strings.Join(got.Components, ",") != "access,gateway" || got.Database != "postgres" || strings.Join(got.Providers, ",") != "github" {
		t.Errorf("system = %+v", got)
	}
	if got.UptimeSeconds < 89 || got.UptimeSeconds > 120 {
		t.Errorf("uptime = %ds, want about 90", got.UptimeSeconds)
	}
	if got.Limits["write"] != "2m0s" {
		t.Errorf("limits = %v, want the write limit the server was given", got.Limits)
	}
}

func TestAPersonWithoutTheAdminRoleCannotSeeTheSystem(t *testing.T) {
	sys := someSystem()
	s := newSiteFull(t, nil, &sys)
	staff := s.another()
	staff.signIn("ana", "staff")
	if code, body := staff.get("/v1/admin/system"); code != http.StatusForbidden || strings.Contains(body, "postgres") || strings.Contains(body, "version") {
		t.Errorf("system as staff = %d %s, want 403 and nothing about the server", code, body)
	}
}

func TestAServerStartedWithoutSystemDetailsAnswersNotFoundAndNotAnEmptySystem(t *testing.T) {
	s := newSite(t)
	s.signIn("root", "root")
	if code, body := s.get("/v1/admin/system"); code != http.StatusNotFound || strings.Contains(body, `"components"`) {
		t.Errorf("no system = %d %s, want 404", code, body)
	}
}

func TestTheSystemAnswerHasNoNullListThePageWouldMapOver(t *testing.T) {
	s := newSiteFull(t, nil, &System{Started: time.Now()})
	s.signIn("root", "root")
	_, body := s.get("/v1/admin/system")
	if strings.Contains(body, `"components":null`) || strings.Contains(body, `"providers":null`) {
		t.Errorf("a list is null: %s", body)
	}
}
