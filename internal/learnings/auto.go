package learnings

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/nitpick-oss/nitpick/internal/signals"
	"github.com/nitpick-oss/nitpick/internal/standards"
)

// AutoEntryKind distinguishes signal-derived suppressions from measured conventions.
const (
	AutoKindException  = "exception"
	AutoKindConvention = "convention"
)

// Default evidence floors and caps for automatic learnings.
const (
	DefaultAutoMinSignals      = 3
	DefaultAutoMinPeople       = 2
	DefaultAutoMinPullRequests = 2
	DefaultAutoTTLDays         = 90
	DefaultMaxAutoPerRepo      = 25
	DefaultMaxAutoPerFile      = 3
)

// AutoPolicy configures evidence floors, expiry, and caps for automatic learnings.
type AutoPolicy struct {
	MinSignals      int
	MinPeople       int
	MinPullRequests int
	TTLDays         int
	MaxPerRepo      int
	MaxPerFile      int
}

func (p AutoPolicy) withDefaults() AutoPolicy {
	if p.MinSignals <= 0 {
		p.MinSignals = DefaultAutoMinSignals
	}
	if p.MinPeople <= 0 {
		p.MinPeople = DefaultAutoMinPeople
	}
	if p.MinPullRequests <= 0 {
		p.MinPullRequests = DefaultAutoMinPullRequests
	}
	if p.TTLDays <= 0 {
		p.TTLDays = DefaultAutoTTLDays
	}
	if p.MaxPerRepo <= 0 {
		p.MaxPerRepo = DefaultMaxAutoPerRepo
	}
	if p.MaxPerFile <= 0 {
		p.MaxPerFile = DefaultMaxAutoPerFile
	}
	return p
}

// AutoProvenance records the measured counts backing an automatic learning.
type AutoProvenance struct {
	Signals      int    `json:"signals,omitempty"`
	People       int    `json:"people,omitempty"`
	PullRequests int    `json:"pull_requests,omitempty"`
	Conforming   int    `json:"conforming,omitempty"`
	Total        int    `json:"total,omitempty"`
	ProbeID      string `json:"probe_id,omitempty"`
}

// AutoEntry is a single-file exception or repository convention produced by
// EvaluateSignals or PromoteStandards for operator-backed automatic learnings.
type AutoEntry struct {
	ID         string         `json:"id"`
	Repo       string         `json:"repo"`
	Kind       string         `json:"kind"`
	Path       string         `json:"path,omitempty"`
	Class      string         `json:"class,omitempty"`
	Title      string         `json:"title"`
	Guidance   string         `json:"guidance"`
	Provenance AutoProvenance `json:"provenance"`
	CreatedAt  time.Time      `json:"created_at"`
	ExpiresAt  time.Time      `json:"expires_at"`
}

// AutoRetraction names a (path, class) pair whose active automatic exception
// must be retracted because a human fixed a finding on that line.
type AutoRetraction struct {
	Path   string `json:"path"`
	Class  string `json:"class"`
	Fixed  int    `json:"fixed"`
	Reason string `json:"reason"`
}

// IsProtectedClass reports whether class is permanently barred from automatic
// suppression regardless of mode or operator thresholds.
func IsProtectedClass(class string) bool {
	switch strings.ToLower(strings.TrimSpace(class)) {
	case "security", "data-loss", "data_loss":
		return true
	}
	return false
}

// AutoEntryID returns a deterministic identifier for an automatic learning.
func AutoEntryID(repo, kind, filePath, class, key string) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{
		strings.ToLower(strings.TrimSpace(repo)),
		kind,
		strings.TrimSpace(filePath),
		strings.ToLower(strings.TrimSpace(class)),
		strings.TrimSpace(key),
	}, "\x00")))
	return "auto_" + hex.EncodeToString(sum[:12])
}

// EvaluateSignals turns forge resolution counts into scoped single-file,
// single-class exception candidates and retractions under hard guardrails:
// protected classes (security, data-loss) are never suppressed, cells with a
// subsequent human fix emit retractions instead of exceptions, and per-file
// and per-repo caps bound the output deterministically.
func EvaluateSignals(repo string, cells []signals.Cell, pol AutoPolicy, now time.Time) ([]AutoEntry, []AutoRetraction) {
	pol = pol.withDefaults()
	now = now.UTC()
	expires := now.Add(time.Duration(pol.TTLDays) * 24 * time.Hour)

	var (
		qualified   []signals.Cell
		retractions []AutoRetraction
	)
	for _, cell := range cells {
		p := strings.TrimSpace(cell.Path)
		cls := strings.ToLower(strings.TrimSpace(cell.Class))
		if p == "" || cls == "" {
			continue
		}
		if cell.Fixed > 0 {
			retractions = append(retractions, AutoRetraction{
				Path:   p,
				Class:  cls,
				Fixed:  cell.Fixed,
				Reason: fmt.Sprintf("retracted after %d confirmed fix(es) on %s (%s)", cell.Fixed, p, cls),
			})
			continue
		}
		if IsProtectedClass(cls) {
			continue
		}
		if cell.Signals < pol.MinSignals || cell.People < pol.MinPeople || cell.PullRequests < pol.MinPullRequests {
			continue
		}
		cell.Path = p
		cell.Class = cls
		qualified = append(qualified, cell)
	}

	sort.Slice(qualified, func(i, j int) bool {
		if qualified[i].Signals != qualified[j].Signals {
			return qualified[i].Signals > qualified[j].Signals
		}
		if qualified[i].People != qualified[j].People {
			return qualified[i].People > qualified[j].People
		}
		if qualified[i].Path != qualified[j].Path {
			return qualified[i].Path < qualified[j].Path
		}
		return qualified[i].Class < qualified[j].Class
	})
	sort.Slice(retractions, func(i, j int) bool {
		if retractions[i].Path != retractions[j].Path {
			return retractions[i].Path < retractions[j].Path
		}
		return retractions[i].Class < retractions[j].Class
	})

	perFile := map[string]int{}
	var entries []AutoEntry
	for _, cell := range qualified {
		if len(entries) >= pol.MaxPerRepo {
			break
		}
		if perFile[cell.Path] >= pol.MaxPerFile {
			continue
		}
		perFile[cell.Path]++
		entries = append(entries, AutoEntry{
			ID:       AutoEntryID(repo, AutoKindException, cell.Path, cell.Class, ""),
			Repo:     repo,
			Kind:     AutoKindException,
			Path:     cell.Path,
			Class:    cell.Class,
			Title:    fmt.Sprintf("Skip recurring %s findings in %s", cell.Class, cell.Path),
			Guidance: fmt.Sprintf("Maintainers resolved %d %s finding(s) in %s without code changes across %d people and %d pull requests.", cell.Signals, cell.Class, cell.Path, cell.People, cell.PullRequests),
			Provenance: AutoProvenance{
				Signals:      cell.Signals,
				People:       cell.People,
				PullRequests: cell.PullRequests,
			},
			CreatedAt: now,
			ExpiresAt: expires,
		})
	}
	return entries, retractions
}

// PromoteStandards converts established repository standards into convention
// AutoEntry records carrying their measured conforming/total site counts.
func PromoteStandards(repo string, report standards.Report, pol AutoPolicy, now time.Time) []AutoEntry {
	pol = pol.withDefaults()
	now = now.UTC()
	expires := now.Add(time.Duration(pol.TTLDays) * 24 * time.Hour)
	var out []AutoEntry
	for _, res := range report.Standards() {
		if len(out) >= pol.MaxPerRepo {
			break
		}
		rule := strings.TrimSpace(res.Rule)
		if rule == "" {
			rule = res.ID
		}
		out = append(out, AutoEntry{
			ID:       AutoEntryID(repo, AutoKindConvention, "", res.ID, res.ID),
			Repo:     repo,
			Kind:     AutoKindConvention,
			Class:    "conventions",
			Title:    rule,
			Guidance: fmt.Sprintf("Measured convention (%s): %d/%d conforming sites.", res.ID, res.Conforming, res.Total),
			Provenance: AutoProvenance{
				Conforming: res.Conforming,
				Total:      res.Total,
				ProbeID:    res.ID,
			},
			CreatedAt: now,
			ExpiresAt: expires,
		})
	}
	return out
}
