package access

import (
	"net/http"
	"time"

	"github.com/nitpick-oss/nitpick/internal/buildinfo"
)

// System is what the server reports about itself on the System page: what it is, what it
// was started with, and what it can reach. It holds no secret and no connection string.
type System struct {
	// Components are the hosted components, in the order the server mounted them.
	Components []string
	// Providers are the sign-in providers that are configured.
	Providers []string
	// Database is the engine, such as "postgres" or "mysql".
	Database string
	// Started is when the process began, so a restart shows as a new time.
	Started time.Time
	// Limits are the connection limits in force, by name, so a timeout in front of the
	// server can be set above them knowingly.
	Limits map[string]string
}

// WithSystem gives the component what the System route reports. Without it the route
// answers 404, as the settings route does, so a server started without it does not
// report an empty system as though nothing were running.
func (c *Component) WithSystem(s System) *Component {
	c.system = &s
	return c
}

type systemView struct {
	buildinfo.Info
	Components    []string          `json:"components"`
	Providers     []string          `json:"providers"`
	Database      string            `json:"database"`
	Started       time.Time         `json:"started"`
	UptimeSeconds int64             `json:"uptime_seconds"`
	Limits        map[string]string `json:"limits"`
}

func (c *Component) systemShow(w http.ResponseWriter, _ *http.Request) {
	if c.system == nil {
		fail(w, http.StatusNotFound, "this server was started without system details")
		return
	}
	s := c.system
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, systemView{
		Info:          buildinfo.Read(),
		Components:    append([]string{}, s.Components...),
		Providers:     append([]string{}, s.Providers...),
		Database:      s.Database,
		Started:       s.Started.UTC(),
		UptimeSeconds: int64(time.Since(s.Started).Seconds()),
		Limits:        s.Limits,
	})
}
