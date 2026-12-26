package insights

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	maxPolicyListItems   = 100
	maxRepoRelationships = 500
)

// RepoPolicy is a redacted summary of a repository's effective .nitpick.yaml
// review policy. Secrets, provider endpoints, and credentials are never stored.
type RepoPolicy struct {
	Repo          string    `json:"repo"`
	ReviewMode    string    `json:"review_mode"`
	MinSeverity   string    `json:"min_severity"`
	FailOn        string    `json:"fail_on"`
	WholePR       bool      `json:"whole_pr"`
	Analyzers     []string  `json:"analyzers"`
	CustomRules   []string  `json:"custom_rules"`
	LearningsMode string    `json:"learnings_mode,omitempty"`
	ReviewID      string    `json:"review_id,omitempty"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// Relationship describes a directed cross-repository dependency edge.
type Relationship struct {
	SourceRepo string    `json:"source_repo"`
	TargetRepo string    `json:"target_repo"`
	Kind       string    `json:"kind"`
	Ecosystem  string    `json:"ecosystem,omitempty"`
	Package    string    `json:"package,omitempty"`
	Version    string    `json:"version,omitempty"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// RelationshipNode summarizes one repository's degree in the dependency graph.
type RelationshipNode struct {
	Repo     string `json:"repo"`
	Inbound  int    `json:"inbound"`
	Outbound int    `json:"outbound"`
}

// RelationshipsView is the cross-repository graph returned by GET /v1/insights/relationships.
type RelationshipsView struct {
	Nodes []RelationshipNode `json:"nodes"`
	Edges []Relationship     `json:"edges"`
}

type storedRepoPolicy struct {
	Repo          string    `gorm:"primaryKey;size:200;not null"`
	ReviewMode    string    `gorm:"size:40;not null;default:''"`
	MinSeverity   string    `gorm:"size:20;not null;default:''"`
	FailOn        string    `gorm:"size:20;not null;default:''"`
	WholePR       bool      `gorm:"not null;default:false"`
	AnalyzersJSON string    `gorm:"type:text;not null"`
	RulesJSON     string    `gorm:"type:text;not null"`
	LearningsMode string    `gorm:"size:20;not null;default:''"`
	ReviewID      string    `gorm:"size:64;not null;default:''"`
	UpdatedAt     time.Time `gorm:"precision:6;not null"`
}

func (storedRepoPolicy) TableName() string { return "insights_repo_policies" }

type storedRepoRelationship struct {
	ID         uint      `gorm:"primaryKey;autoIncrement"`
	SourceRepo string    `gorm:"size:200;not null;index:idx_repo_rel_src"`
	TargetRepo string    `gorm:"size:200;not null;index:idx_repo_rel_dst"`
	Kind       string    `gorm:"size:40;not null"`
	Ecosystem  string    `gorm:"size:40;not null;default:''"`
	Package    string    `gorm:"size:250;not null;default:''"`
	Version    string    `gorm:"size:120;not null;default:''"`
	Derived    bool      `gorm:"not null;default:false"`
	UpdatedAt  time.Time `gorm:"precision:6;not null"`
}

func (storedRepoRelationship) TableName() string { return "insights_repo_relationships" }

func cleanStringList(in []string, maxItemLen int) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, raw := range in {
		if len(out) >= maxPolicyListItems {
			break
		}
		v := text(strings.TrimSpace(raw), maxItemLen)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

// UpsertRepoPolicy stores the latest redacted review policy summary for a repository.
func (s *Store) UpsertRepoPolicy(ctx context.Context, p RepoPolicy, now time.Time) (RepoPolicy, error) {
	if err := ctx.Err(); err != nil {
		return RepoPolicy{}, err
	}
	repo := strings.TrimSpace(p.Repo)
	if repo == "" || len(repo) > maxRepo {
		return RepoPolicy{}, invalid("repository name is required")
	}
	analyzers := cleanStringList(p.Analyzers, 60)
	rules := cleanStringList(p.CustomRules, 200)
	aJSON, err := json.Marshal(analyzers)
	if err != nil {
		return RepoPolicy{}, fmt.Errorf("encode analyzers: %w", err)
	}
	rJSON, err := json.Marshal(rules)
	if err != nil {
		return RepoPolicy{}, fmt.Errorf("encode custom rules: %w", err)
	}
	now = now.UTC()
	row := storedRepoPolicy{
		Repo:          repo,
		ReviewMode:    strings.ToLower(text(strings.TrimSpace(p.ReviewMode), 40)),
		MinSeverity:   strings.ToLower(text(strings.TrimSpace(p.MinSeverity), 20)),
		FailOn:        strings.ToLower(text(strings.TrimSpace(p.FailOn), 20)),
		WholePR:       p.WholePR,
		AnalyzersJSON: string(aJSON),
		RulesJSON:     string(rJSON),
		LearningsMode: strings.ToLower(text(strings.TrimSpace(p.LearningsMode), 20)),
		ReviewID:      text(strings.TrimSpace(p.ReviewID), 64),
		UpdatedAt:     now,
	}
	if err := s.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "repo"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"review_mode", "min_severity", "fail_on", "whole_pr",
			"analyzers_json", "rules_json", "learnings_mode", "review_id", "updated_at",
		}),
	}).Create(&row).Error; err != nil {
		return RepoPolicy{}, fmt.Errorf("upsert policy for %s: %w", repo, err)
	}
	return policyOf(row), nil
}

func policyOf(row storedRepoPolicy) RepoPolicy {
	var analyzers, rules []string
	_ = json.Unmarshal([]byte(row.AnalyzersJSON), &analyzers)
	_ = json.Unmarshal([]byte(row.RulesJSON), &rules)
	if analyzers == nil {
		analyzers = []string{}
	}
	if rules == nil {
		rules = []string{}
	}
	return RepoPolicy{
		Repo:          row.Repo,
		ReviewMode:    row.ReviewMode,
		MinSeverity:   row.MinSeverity,
		FailOn:        row.FailOn,
		WholePR:       row.WholePR,
		Analyzers:     analyzers,
		CustomRules:   rules,
		LearningsMode: row.LearningsMode,
		ReviewID:      row.ReviewID,
		UpdatedAt:     row.UpdatedAt,
	}
}

// ListRepoPolicies returns stored repository policy summaries, optionally
// filtered by exact repo or substring search.
func (s *Store) ListRepoPolicies(ctx context.Context, repo, search string) ([]RepoPolicy, error) {
	var rows []storedRepoPolicy
	if err := s.db.WithContext(ctx).Order("repo ASC").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("list repository policies: %w", err)
	}
	wantRepo := strings.TrimSpace(repo)
	needle := strings.ToLower(strings.TrimSpace(search))
	out := make([]RepoPolicy, 0, len(rows))
	for _, r := range rows {
		if wantRepo != "" && r.Repo != wantRepo {
			continue
		}
		p := policyOf(r)
		if needle != "" && !policyMatchesSearch(p, needle) {
			continue
		}
		out = append(out, p)
	}
	return out, nil
}

func policyMatchesSearch(p RepoPolicy, needle string) bool {
	if strings.Contains(strings.ToLower(p.Repo), needle) ||
		strings.Contains(strings.ToLower(p.ReviewMode), needle) ||
		strings.Contains(strings.ToLower(p.MinSeverity), needle) {
		return true
	}
	for _, a := range p.Analyzers {
		if strings.Contains(strings.ToLower(a), needle) {
			return true
		}
	}
	for _, rule := range p.CustomRules {
		if strings.Contains(strings.ToLower(rule), needle) {
			return true
		}
	}
	return false
}

func relationshipKey(target, kind, eco, pkg string) string {
	return strings.ToLower(target) + "\x00" + kind + "\x00" + eco + "\x00" + pkg
}

func normalizeRelationshipRows(sourceRepo string, edges []Relationship, derived bool, skip map[string]bool, now time.Time) []storedRepoRelationship {
	seen := map[string]bool{}
	rows := make([]storedRepoRelationship, 0, len(edges))
	for _, e := range edges {
		if len(rows) >= maxRepoRelationships {
			break
		}
		target := strings.TrimSpace(e.TargetRepo)
		if target == "" || len(target) > maxRepo || strings.EqualFold(target, sourceRepo) {
			continue
		}
		kind := strings.ToLower(text(strings.TrimSpace(e.Kind), 40))
		if kind == "" {
			kind = "dependency"
		}
		pkg := text(strings.TrimSpace(e.Package), 250)
		eco := strings.ToLower(text(strings.TrimSpace(e.Ecosystem), 40))
		ver := text(strings.TrimSpace(e.Version), 120)
		key := relationshipKey(target, kind, eco, pkg)
		if seen[key] || skip[key] {
			continue
		}
		seen[key] = true
		rows = append(rows, storedRepoRelationship{
			SourceRepo: sourceRepo,
			TargetRepo: target,
			Kind:       kind,
			Ecosystem:  eco,
			Package:    pkg,
			Version:    ver,
			Derived:    derived,
			UpdatedAt:  now,
		})
	}
	return rows
}

// ReplaceRepoRelationships atomically replaces operator-supplied outbound edges
// for sourceRepo while preserving auto-derived edges.
func (s *Store) ReplaceRepoRelationships(ctx context.Context, sourceRepo string, edges []Relationship, now time.Time) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	sourceRepo = strings.TrimSpace(sourceRepo)
	if sourceRepo == "" || len(sourceRepo) > maxRepo {
		return 0, invalid("source_repo is required")
	}
	now = now.UTC()
	rows := normalizeRelationshipRows(sourceRepo, edges, false, nil, now)
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("source_repo = ? AND derived = ?", sourceRepo, false).Delete(&storedRepoRelationship{}).Error; err != nil {
			return fmt.Errorf("clear relationships for %s: %w", sourceRepo, err)
		}
		if len(rows) > 0 {
			if err := tx.CreateInBatches(rows, 200).Error; err != nil {
				return fmt.Errorf("store relationships for %s: %w", sourceRepo, err)
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return len(rows), nil
}

func (s *Store) replaceDerivedRelationships(ctx context.Context, sourceRepo string, edges []Relationship, now time.Time) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	sourceRepo = strings.TrimSpace(sourceRepo)
	if sourceRepo == "" || len(sourceRepo) > maxRepo {
		return 0, invalid("source_repo is required")
	}
	now = now.UTC()
	var inserted int
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var manual []storedRepoRelationship
		if err := tx.Where("source_repo = ? AND derived = ?", sourceRepo, false).Find(&manual).Error; err != nil {
			return fmt.Errorf("read manual relationships for %s: %w", sourceRepo, err)
		}
		skip := make(map[string]bool, len(manual))
		for _, m := range manual {
			skip[relationshipKey(m.TargetRepo, m.Kind, m.Ecosystem, m.Package)] = true
		}
		if err := tx.Where("source_repo = ? AND derived = ?", sourceRepo, true).Delete(&storedRepoRelationship{}).Error; err != nil {
			return fmt.Errorf("clear derived relationships for %s: %w", sourceRepo, err)
		}
		rows := normalizeRelationshipRows(sourceRepo, edges, true, skip, now)
		inserted = len(rows)
		if len(rows) > 0 {
			if err := tx.CreateInBatches(rows, 200).Error; err != nil {
				return fmt.Errorf("store derived relationships for %s: %w", sourceRepo, err)
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return inserted, nil
}

// DerivePackageRelationships matches declared package names against known
// repository identities ("owner/repo") to produce directed dependency edges.
func DerivePackageRelationships(sourceRepo string, packages []struct{ Ecosystem, Name, Version string }, knownRepos []string, now time.Time) []Relationship {
	bySuffix := map[string]string{}
	for _, kr := range knownRepos {
		trimmed := strings.TrimSpace(kr)
		if trimmed == "" || strings.EqualFold(trimmed, sourceRepo) {
			continue
		}
		bySuffix[strings.ToLower(trimmed)] = trimmed
	}
	var out []Relationship
	for _, pkg := range packages {
		norm := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(pkg.Name), "@"))
		for suffix, target := range bySuffix {
			if norm == suffix || strings.HasSuffix(norm, "/"+suffix) || strings.Contains(norm, "/"+suffix+"/") {
				out = append(out, Relationship{
					SourceRepo: sourceRepo,
					TargetRepo: target,
					Kind:       "package_dependency",
					Ecosystem:  pkg.Ecosystem,
					Package:    pkg.Name,
					Version:    pkg.Version,
					UpdatedAt:  now,
				})
				break
			}
		}
	}
	return out
}

// knownRepositories returns distinct repository identities seen across reviews,
// package snapshots, and stored policies so cross-repo dependency edges can be
// matched against every repository tracked by the hub.
func (s *Store) knownRepositories(ctx context.Context) ([]string, error) {
	seen := map[string]bool{}
	collect := func(model any) error {
		var repos []string
		if err := s.db.WithContext(ctx).Model(model).Distinct("repo").Pluck("repo", &repos).Error; err != nil {
			return err
		}
		for _, r := range repos {
			if t := strings.TrimSpace(r); t != "" {
				seen[t] = true
			}
		}
		return nil
	}
	for _, m := range []any{&storedReview{}, &storedRepoPackage{}, &storedRepoPolicy{}} {
		if err := collect(m); err != nil {
			return nil, fmt.Errorf("list known repositories: %w", err)
		}
	}
	out := make([]string, 0, len(seen))
	for r := range seen {
		out = append(out, r)
	}
	sort.Strings(out)
	return out, nil
}

// DeriveAndStoreRelationships derives outbound cross-repository dependency edges
// for repo from packages against all known hub repositories and stores them.
func (s *Store) DeriveAndStoreRelationships(ctx context.Context, repo string, packages []Package, now time.Time) (int, error) {
	known, err := s.knownRepositories(ctx)
	if err != nil {
		return 0, err
	}
	inputs := make([]struct{ Ecosystem, Name, Version string }, 0, len(packages))
	for _, p := range packages {
		inputs = append(inputs, struct{ Ecosystem, Name, Version string }{
			Ecosystem: p.Ecosystem,
			Name:      p.Name,
			Version:   p.Version,
		})
	}
	edges := DerivePackageRelationships(repo, inputs, known, now)
	return s.replaceDerivedRelationships(ctx, repo, edges, now)
}

// ListRelationships returns cross-repository dependency nodes and edges,
// optionally scoped to edges touching repo or matching search.
func (s *Store) ListRelationships(ctx context.Context, repo, search string) (RelationshipsView, error) {
	var rows []storedRepoRelationship
	if err := s.db.WithContext(ctx).Order("source_repo ASC, target_repo ASC, package ASC").Find(&rows).Error; err != nil {
		return RelationshipsView{}, fmt.Errorf("list relationships: %w", err)
	}
	wantRepo := strings.TrimSpace(repo)
	needle := strings.ToLower(strings.TrimSpace(search))
	nodesMap := map[string]*RelationshipNode{}
	edges := make([]Relationship, 0, len(rows))
	for _, r := range rows {
		if wantRepo != "" && r.SourceRepo != wantRepo && r.TargetRepo != wantRepo {
			continue
		}
		if needle != "" &&
			!strings.Contains(strings.ToLower(r.SourceRepo), needle) &&
			!strings.Contains(strings.ToLower(r.TargetRepo), needle) &&
			!strings.Contains(strings.ToLower(r.Package), needle) &&
			!strings.Contains(strings.ToLower(r.Ecosystem), needle) {
			continue
		}
		edges = append(edges, Relationship{
			SourceRepo: r.SourceRepo,
			TargetRepo: r.TargetRepo,
			Kind:       r.Kind,
			Ecosystem:  r.Ecosystem,
			Package:    r.Package,
			Version:    r.Version,
			UpdatedAt:  r.UpdatedAt,
		})
		if nodesMap[r.SourceRepo] == nil {
			nodesMap[r.SourceRepo] = &RelationshipNode{Repo: r.SourceRepo}
		}
		nodesMap[r.SourceRepo].Outbound++
		if nodesMap[r.TargetRepo] == nil {
			nodesMap[r.TargetRepo] = &RelationshipNode{Repo: r.TargetRepo}
		}
		nodesMap[r.TargetRepo].Inbound++
	}
	nodes := make([]RelationshipNode, 0, len(nodesMap))
	for _, n := range nodesMap {
		nodes = append(nodes, *n)
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].Repo < nodes[j].Repo })
	return RelationshipsView{Nodes: nodes, Edges: edges}, nil
}

// --- HTTP handlers on insights.Component -------------------------------------

func (c *Component) listRules(w http.ResponseWriter, r *http.Request) {
	if _, ok := c.need(w, r, false); !ok {
		return
	}
	q := r.URL.Query()
	items, err := c.store.ListRepoPolicies(r.Context(), q.Get("repo"), q.Get("q"))
	if err != nil {
		c.log.Error("insights: list rules", "error", err)
		http.Error(w, "could not read repository rules", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (c *Component) syncPolicy(w http.ResponseWriter, r *http.Request) {
	who, ok := c.need(w, r, true)
	if !ok {
		return
	}
	var req RepoPolicy
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON payload", http.StatusBadRequest)
		return
	}
	if !who.requireRepo(w, req.Repo) {
		return
	}
	saved, err := c.store.UpsertRepoPolicy(r.Context(), req, c.now())
	if err != nil {
		if errors.Is(err, ErrInvalid) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		c.log.Error("insights: upsert policy", "error", err)
		http.Error(w, "could not save repository policy", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (c *Component) listRelationships(w http.ResponseWriter, r *http.Request) {
	if _, ok := c.need(w, r, false); !ok {
		return
	}
	q := r.URL.Query()
	view, err := c.store.ListRelationships(r.Context(), q.Get("repo"), q.Get("q"))
	if err != nil {
		c.log.Error("insights: list relationships", "error", err)
		http.Error(w, "could not read repository relationships", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

type relationshipsSyncRequest struct {
	SourceRepo string         `json:"source_repo"`
	Edges      []Relationship `json:"edges"`
}

func (c *Component) syncRelationships(w http.ResponseWriter, r *http.Request) {
	who, ok := c.need(w, r, true)
	if !ok {
		return
	}
	var req relationshipsSyncRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON payload", http.StatusBadRequest)
		return
	}
	if !who.requireRepo(w, req.SourceRepo) {
		return
	}
	stored, err := c.store.ReplaceRepoRelationships(r.Context(), req.SourceRepo, req.Edges, c.now())
	if err != nil {
		if errors.Is(err, ErrInvalid) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		c.log.Error("insights: sync relationships", "error", err)
		http.Error(w, "could not store repository relationships", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"source_repo": strings.TrimSpace(req.SourceRepo), "edges": stored})
}
