package insights

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"
)

const (
	maxRepoPackages        = 2000
	maxRepoVulnerabilities = 500
)

// Package is one dependency observed in a repository snapshot.
type Package struct {
	Repo         string    `json:"repo"`
	Ecosystem    string    `json:"ecosystem"`
	Name         string    `json:"name"`
	Version      string    `json:"version"`
	ManifestPath string    `json:"manifest_path"`
	Direct       bool      `json:"direct"`
	ReviewID     string    `json:"review_id,omitempty"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// Vulnerability is one known security advisory affecting a package in a repository.
type Vulnerability struct {
	Repo         string    `json:"repo"`
	AdvisoryID   string    `json:"advisory_id"`
	Package      string    `json:"package"`
	Ecosystem    string    `json:"ecosystem"`
	Version      string    `json:"version"`
	FixedVersion string    `json:"fixed_version,omitempty"`
	Severity     string    `json:"severity"`
	Title        string    `json:"title"`
	URL          string    `json:"url,omitempty"`
	ReviewID     string    `json:"review_id,omitempty"`
	UpdatedAt    time.Time `json:"updated_at"`
}

func vulnerabilitySeverity(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "critical":
		return "critical"
	case "high", "error":
		return "error"
	case "low", "info":
		return "info"
	case "nit":
		return "nit"
	default:
		return "warning"
	}
}

type storedRepoPackage struct {
	ID           uint      `gorm:"primaryKey;autoIncrement"`
	Repo         string    `gorm:"size:200;not null;index:idx_repo_pkg_repo"`
	Ecosystem    string    `gorm:"size:40;not null;index:idx_repo_pkg_eco"`
	Name         string    `gorm:"size:250;not null;index:idx_repo_pkg_name"`
	Version      string    `gorm:"size:120;not null;default:''"`
	ManifestPath string    `gorm:"size:300;not null;default:''"`
	Direct       bool      `gorm:"not null;default:false"`
	ReviewID     string    `gorm:"size:64;not null;default:''"`
	UpdatedAt    time.Time `gorm:"precision:6;not null"`
}

func (storedRepoPackage) TableName() string { return "insights_repo_packages" }

type storedRepoVulnerability struct {
	ID           uint      `gorm:"primaryKey;autoIncrement"`
	Repo         string    `gorm:"size:200;not null;index:idx_repo_vuln_repo"`
	AdvisoryID   string    `gorm:"size:120;not null;index:idx_repo_vuln_adv"`
	Package      string    `gorm:"size:250;not null"`
	Ecosystem    string    `gorm:"size:40;not null"`
	Version      string    `gorm:"size:120;not null;default:''"`
	FixedVersion string    `gorm:"size:120;not null;default:''"`
	Severity     string    `gorm:"size:20;not null"`
	SeverityRank int       `gorm:"not null;index:idx_repo_vuln_rank"`
	Title        string    `gorm:"size:300;not null"`
	URL          string    `gorm:"size:500;not null;default:''"`
	ReviewID     string    `gorm:"size:64;not null;default:''"`
	UpdatedAt    time.Time `gorm:"precision:6;not null"`
}

func (storedRepoVulnerability) TableName() string { return "insights_repo_vulnerabilities" }

// ReplaceRepoInventory atomically replaces the latest package and vulnerability
// snapshots for repo and returns the counts persisted.
func (s *Store) ReplaceRepoInventory(ctx context.Context, repo, reviewID string, packages []Package, replacePackages bool, vulns []Vulnerability, replaceVulns bool, now time.Time) (int, int, error) {
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	repo = strings.TrimSpace(repo)
	if repo == "" || len(repo) > maxRepo {
		return 0, 0, invalid("repository name is required")
	}
	now = now.UTC()
	reviewID = text(strings.TrimSpace(reviewID), 64)

	var pkgRows []storedRepoPackage
	if replacePackages {
		seen := map[string]bool{}
		for _, p := range packages {
			if len(pkgRows) >= maxRepoPackages {
				break
			}
			eco := strings.ToLower(text(strings.TrimSpace(p.Ecosystem), 40))
			name := text(strings.TrimSpace(p.Name), 250)
			if eco == "" || name == "" {
				continue
			}
			ver := text(strings.TrimSpace(p.Version), 120)
			mp := text(strings.TrimSpace(p.ManifestPath), 300)
			key := eco + "\x00" + name + "\x00" + ver + "\x00" + mp
			if seen[key] {
				continue
			}
			seen[key] = true
			pkgRows = append(pkgRows, storedRepoPackage{
				Repo: repo, Ecosystem: eco, Name: name, Version: ver,
				ManifestPath: mp, Direct: p.Direct, ReviewID: reviewID, UpdatedAt: now,
			})
		}
	}

	var vulnRows []storedRepoVulnerability
	if replaceVulns {
		seen := map[string]bool{}
		for _, v := range vulns {
			if len(vulnRows) >= maxRepoVulnerabilities {
				break
			}
			adv := text(strings.TrimSpace(v.AdvisoryID), 120)
			pkg := text(strings.TrimSpace(v.Package), 250)
			if adv == "" || pkg == "" {
				continue
			}
			sev := vulnerabilitySeverity(v.Severity)
			key := adv + "\x00" + pkg + "\x00" + strings.TrimSpace(v.Version)
			if seen[key] {
				continue
			}
			seen[key] = true
			vulnRows = append(vulnRows, storedRepoVulnerability{
				Repo: repo, AdvisoryID: adv, Package: pkg,
				Ecosystem:    strings.ToLower(text(strings.TrimSpace(v.Ecosystem), 40)),
				Version:      text(strings.TrimSpace(v.Version), 120),
				FixedVersion: text(strings.TrimSpace(v.FixedVersion), 120),
				Severity:     sev,
				SeverityRank: severityRank(sev),
				Title:        text(strings.TrimSpace(v.Title), 300),
				URL:          webURL(v.URL),
				ReviewID:     reviewID,
				UpdatedAt:    now,
			})
		}
	}

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if replacePackages {
			if err := tx.Where("repo = ?", repo).Delete(&storedRepoPackage{}).Error; err != nil {
				return fmt.Errorf("clear packages for %s: %w", repo, err)
			}
			if len(pkgRows) > 0 {
				if err := tx.CreateInBatches(pkgRows, 250).Error; err != nil {
					return fmt.Errorf("store packages for %s: %w", repo, err)
				}
			}
		}
		if replaceVulns {
			if err := tx.Where("repo = ?", repo).Delete(&storedRepoVulnerability{}).Error; err != nil {
				return fmt.Errorf("clear vulnerabilities for %s: %w", repo, err)
			}
			if len(vulnRows) > 0 {
				if err := tx.CreateInBatches(vulnRows, 250).Error; err != nil {
					return fmt.Errorf("store vulnerabilities for %s: %w", repo, err)
				}
			}
		}
		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	return len(pkgRows), len(vulnRows), nil
}

// PackageQuery filters the stored repository package inventory.
type PackageQuery struct {
	Repo      string
	Ecosystem string
	Search    string
	Page      int
	PageSize  int
}

// PackagesPage is one paginated slice of stored packages plus available facets.
type PackagesPage struct {
	Items      []Package `json:"items"`
	Total      int       `json:"total"`
	Page       int       `json:"page"`
	PageSize   int       `json:"page_size"`
	Pages      int       `json:"pages"`
	Ecosystems []string  `json:"ecosystems"`
	Repos      []string  `json:"repos"`
}

// ListPackages returns filtered, paginated packages from latest repository snapshots.
func (s *Store) ListPackages(ctx context.Context, q PackageQuery) (PackagesPage, error) {
	if q.Page <= 0 {
		q.Page = 1
	}
	if q.PageSize <= 0 || q.PageSize > 100 {
		q.PageSize = 25
	}
	var all []storedRepoPackage
	if err := s.db.WithContext(ctx).Order("repo ASC, ecosystem ASC, name ASC").Find(&all).Error; err != nil {
		return PackagesPage{}, fmt.Errorf("list packages: %w", err)
	}
	ecoSet, repoSet := map[string]bool{}, map[string]bool{}
	needle := strings.ToLower(strings.TrimSpace(q.Search))
	wantRepo := strings.TrimSpace(q.Repo)
	wantEco := strings.ToLower(strings.TrimSpace(q.Ecosystem))

	var matched []Package
	for _, r := range all {
		ecoSet[r.Ecosystem] = true
		repoSet[r.Repo] = true
		if wantRepo != "" && r.Repo != wantRepo {
			continue
		}
		if wantEco != "" && r.Ecosystem != wantEco {
			continue
		}
		if needle != "" &&
			!strings.Contains(strings.ToLower(r.Name), needle) &&
			!strings.Contains(strings.ToLower(r.Repo), needle) &&
			!strings.Contains(strings.ToLower(r.ManifestPath), needle) {
			continue
		}
		matched = append(matched, Package{
			Repo: r.Repo, Ecosystem: r.Ecosystem, Name: r.Name, Version: r.Version,
			ManifestPath: r.ManifestPath, Direct: r.Direct, ReviewID: r.ReviewID, UpdatedAt: r.UpdatedAt,
		})
	}

	total := len(matched)
	pages := (total + q.PageSize - 1) / q.PageSize
	if pages < 1 {
		pages = 1
	}
	start := (q.Page - 1) * q.PageSize
	end := start + q.PageSize
	if start > total {
		start = total
	}
	if end > total {
		end = total
	}
	items := matched[start:end]
	if items == nil {
		items = []Package{}
	}
	return PackagesPage{
		Items: items, Total: total, Page: q.Page, PageSize: q.PageSize, Pages: pages,
		Ecosystems: sortedSetKeys(ecoSet), Repos: sortedSetKeys(repoSet),
	}, nil
}

// VulnerabilityQuery filters stored repository advisories.
type VulnerabilityQuery struct {
	Repo      string
	Ecosystem string
	Severity  string
	Search    string
	Page      int
	PageSize  int
}

// VulnerabilitiesPage is one paginated slice of advisories with severity counts.
type VulnerabilitiesPage struct {
	Items      []Vulnerability `json:"items"`
	Total      int             `json:"total"`
	Page       int             `json:"page"`
	PageSize   int             `json:"page_size"`
	Pages      int             `json:"pages"`
	BySeverity map[string]int  `json:"by_severity"`
	Repos      []string        `json:"repos"`
}

// ListVulnerabilities returns filtered, severity-ranked advisories across repositories.
func (s *Store) ListVulnerabilities(ctx context.Context, q VulnerabilityQuery) (VulnerabilitiesPage, error) {
	if q.Page <= 0 {
		q.Page = 1
	}
	if q.PageSize <= 0 || q.PageSize > 100 {
		q.PageSize = 25
	}
	var all []storedRepoVulnerability
	if err := s.db.WithContext(ctx).Order("severity_rank DESC, updated_at DESC, advisory_id ASC").Find(&all).Error; err != nil {
		return VulnerabilitiesPage{}, fmt.Errorf("list vulnerabilities: %w", err)
	}
	repoSet := map[string]bool{}
	bySev := map[string]int{}
	wantRepo := strings.TrimSpace(q.Repo)
	wantEco := strings.ToLower(strings.TrimSpace(q.Ecosystem))
	wantSev := strings.TrimSpace(q.Severity)
	if wantSev != "" {
		wantSev = vulnerabilitySeverity(wantSev)
	}
	needle := strings.ToLower(strings.TrimSpace(q.Search))

	var matched []Vulnerability
	for _, r := range all {
		repoSet[r.Repo] = true
		if wantRepo != "" && r.Repo != wantRepo {
			continue
		}
		if wantEco != "" && r.Ecosystem != wantEco {
			continue
		}
		bySev[r.Severity]++
		if wantSev != "" && r.Severity != wantSev {
			continue
		}
		if needle != "" &&
			!strings.Contains(strings.ToLower(r.AdvisoryID), needle) &&
			!strings.Contains(strings.ToLower(r.Package), needle) &&
			!strings.Contains(strings.ToLower(r.Title), needle) &&
			!strings.Contains(strings.ToLower(r.Repo), needle) {
			continue
		}
		matched = append(matched, Vulnerability{
			Repo: r.Repo, AdvisoryID: r.AdvisoryID, Package: r.Package, Ecosystem: r.Ecosystem,
			Version: r.Version, FixedVersion: r.FixedVersion, Severity: r.Severity,
			Title: r.Title, URL: r.URL, ReviewID: r.ReviewID, UpdatedAt: r.UpdatedAt,
		})
	}
	total := len(matched)
	pages := (total + q.PageSize - 1) / q.PageSize
	if pages < 1 {
		pages = 1
	}
	start := (q.Page - 1) * q.PageSize
	end := start + q.PageSize
	if start > total {
		start = total
	}
	if end > total {
		end = total
	}
	items := matched[start:end]
	if items == nil {
		items = []Vulnerability{}
	}
	return VulnerabilitiesPage{
		Items: items, Total: total, Page: q.Page, PageSize: q.PageSize, Pages: pages,
		BySeverity: bySev, Repos: sortedSetKeys(repoSet),
	}, nil
}

func sortedSetKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		if k != "" {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// --- HTTP handlers on insights.Component -------------------------------------

type inventorySyncRequest struct {
	Repo            string          `json:"repo"`
	ReviewID        string          `json:"review_id,omitempty"`
	Packages        []Package       `json:"packages"`
	Vulnerabilities []Vulnerability `json:"vulnerabilities"`
}

func (c *Component) syncInventory(w http.ResponseWriter, r *http.Request) {
	who, ok := c.need(w, r, true)
	if !ok {
		return
	}
	var req inventorySyncRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON payload", http.StatusBadRequest)
		return
	}
	if !who.requireRepo(w, req.Repo) {
		return
	}
	now := c.now()
	storedPkgs, storedVulns, err := c.store.ReplaceRepoInventory(
		r.Context(), req.Repo, req.ReviewID,
		req.Packages, req.Packages != nil,
		req.Vulnerabilities, req.Vulnerabilities != nil,
		now,
	)
	if err != nil {
		if errors.Is(err, ErrInvalid) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		c.log.Error("insights: sync inventory", "error", err)
		http.Error(w, "could not store repository inventory", http.StatusInternalServerError)
		return
	}
	if req.Packages != nil {
		if _, relErr := c.store.DeriveAndStoreRelationships(r.Context(), req.Repo, req.Packages, now); relErr != nil {
			c.log.Warn("insights: derive relationships from inventory sync", "repo", req.Repo, "error", relErr)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"repo":            strings.TrimSpace(req.Repo),
		"packages":        storedPkgs,
		"vulnerabilities": storedVulns,
	})
}

func (c *Component) listPackages(w http.ResponseWriter, r *http.Request) {
	if _, ok := c.need(w, r, false); !ok {
		return
	}
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	pageSize, _ := strconv.Atoi(q.Get("page_size"))
	res, err := c.store.ListPackages(r.Context(), PackageQuery{
		Repo:      q.Get("repo"),
		Ecosystem: q.Get("ecosystem"),
		Search:    q.Get("q"),
		Page:      page,
		PageSize:  pageSize,
	})
	if err != nil {
		c.log.Error("insights: list packages", "error", err)
		http.Error(w, "could not read packages", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (c *Component) listVulnerabilities(w http.ResponseWriter, r *http.Request) {
	if _, ok := c.need(w, r, false); !ok {
		return
	}
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	pageSize, _ := strconv.Atoi(q.Get("page_size"))
	res, err := c.store.ListVulnerabilities(r.Context(), VulnerabilityQuery{
		Repo:      q.Get("repo"),
		Ecosystem: q.Get("ecosystem"),
		Severity:  q.Get("severity"),
		Search:    q.Get("q"),
		Page:      page,
		PageSize:  pageSize,
	})
	if err != nil {
		c.log.Error("insights: list vulnerabilities", "error", err)
		http.Error(w, "could not read vulnerabilities", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, res)
}
