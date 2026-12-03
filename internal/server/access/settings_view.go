package access

import (
	"encoding/json"
	"net/http"
	"sort"

	"github.com/nitpick-oss/nitpick/internal/server/settings"
)

// settingView is one setting as the admin page shows it. A secret reference is
// never in Value: where a secret lives is itself something to keep from a page
// that logs, screenshots and caches, so the page learns only that one is set.
type settingView struct {
	Key        string          `json:"key"`
	Kind       string          `json:"kind"`
	Source     string          `json:"source"`
	Set        bool            `json:"set"`
	Value      json.RawMessage `json:"value,omitempty"`
	Secret     bool            `json:"secret"`
	Overridden bool            `json:"overridden"`
	UpdatedBy  string          `json:"updated_by,omitempty"`
}

// WithSettings gives the component the settings in force, which the settings route
// lists read-only. Without them the route answers 404, so a server started without
// settings does not report an empty list as though nothing were configured.
func (c *Component) WithSettings(r settings.Resolved) *Component {
	c.resolved = &r
	return c
}

func kindName(k settings.Kind) string {
	switch k {
	case settings.KindString:
		return "string"
	case settings.KindBool:
		return "bool"
	case settings.KindDuration:
		return "duration"
	case settings.KindStringList:
		return "list"
	case settings.KindURL:
		return "url"
	case settings.KindSecretRef:
		return "secret"
	}
	return "unknown"
}

func (c *Component) settingsList(w http.ResponseWriter, _ *http.Request) {
	if c.resolved == nil {
		fail(w, http.StatusNotFound, "this server was started without settings")
		return
	}
	specs := settings.Specs()
	sort.Slice(specs, func(i, j int) bool { return specs[i].Key < specs[j].Key })
	out := make([]settingView, 0, len(specs))
	for _, spec := range specs {
		eff := c.resolved.Values[spec.Key]
		v := settingView{
			Key: spec.Key, Kind: kindName(spec.Kind), Source: string(eff.Source),
			Set: eff.Raw != nil, Secret: spec.Kind == settings.KindSecretRef,
			Overridden: eff.Overridden != nil, UpdatedBy: eff.UpdatedBy,
		}
		if !v.Secret && v.Set {
			v.Value = eff.Raw
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"settings": out, "unknown_stored": append([]string{}, c.resolved.UnknownStored...)})
}
