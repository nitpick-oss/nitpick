package insights

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/nitpick-oss/nitpick/internal/learnings"
	"github.com/nitpick-oss/nitpick/internal/server"
)

// AutoLearning is an operator-owned automatic learning persisted on the server
// (Option B in #387) with provenance counts, expiry, and revocation tracking.
type AutoLearning struct {
	ID            string                   `json:"id"`
	Repo          string                   `json:"repo"`
	Kind          string                   `json:"kind"`
	Path          string                   `json:"path,omitempty"`
	Class         string                   `json:"class,omitempty"`
	Title         string                   `json:"title"`
	Guidance      string                   `json:"guidance"`
	Provenance    learnings.AutoProvenance `json:"provenance"`
	CreatedAt     time.Time                `json:"created_at"`
	ExpiresAt     time.Time                `json:"expires_at"`
	RevokedAt     *time.Time               `json:"revoked_at,omitempty"`
	RevokedBy     string                   `json:"revoked_by,omitempty"`
	RetractReason string                   `json:"retract_reason,omitempty"`
	Status        string                   `json:"status"`
}

type storedAutoLearning struct {
	ID            string     `gorm:"primaryKey;size:64"`
	Repo          string     `gorm:"size:200;not null;index:idx_auto_learnings_repo"`
	Kind          string     `gorm:"size:32;not null"`
	Path          string     `gorm:"size:500;not null"`
	Class         string     `gorm:"size:64;not null"`
	Title         string     `gorm:"size:300;not null"`
	Guidance      string     `gorm:"type:text;not null"`
	Provenance    []byte     `gorm:"not null"`
	CreatedAt     time.Time  `gorm:"precision:6;not null"`
	ExpiresAt     time.Time  `gorm:"precision:6;not null;index:idx_auto_learnings_exp"`
	RevokedAt     *time.Time `gorm:"precision:6"`
	RevokedBy     string     `gorm:"size:200;not null"`
	RetractReason string     `gorm:"size:500;not null"`
}

func (storedAutoLearning) TableName() string { return "insights_auto_learnings" }

func (row storedAutoLearning) toPublic(now time.Time) AutoLearning {
	var prov learnings.AutoProvenance
	_ = json.Unmarshal(row.Provenance, &prov)
	status := "active"
	switch {
	case row.RevokedAt != nil:
		status = "revoked"
	case !row.ExpiresAt.After(now):
		status = "expired"
	}
	return AutoLearning{
		ID:            row.ID,
		Repo:          row.Repo,
		Kind:          row.Kind,
		Path:          row.Path,
		Class:         row.Class,
		Title:         row.Title,
		Guidance:      row.Guidance,
		Provenance:    prov,
		CreatedAt:     row.CreatedAt.UTC(),
		ExpiresAt:     row.ExpiresAt.UTC(),
		RevokedAt:     row.RevokedAt,
		RevokedBy:     row.RevokedBy,
		RetractReason: row.RetractReason,
		Status:        status,
	}
}

func autoLearningPath(p string) string {
	if p = strings.TrimSpace(p); p != "" {
		return path.Clean(strings.ReplaceAll(p, `\`, "/"))
	}
	return ""
}

type autoLearningKey struct{ kind, path, class, probe string }

func autoKey(kind, path, class, probe string) autoLearningKey {
	return autoLearningKey{strings.ToLower(strings.TrimSpace(kind)), autoLearningPath(path), strings.ToLower(strings.TrimSpace(class)), strings.TrimSpace(probe)}
}

func (k autoLearningKey) id(repo string) string {
	return learnings.AutoEntryID(repo, k.kind, k.path, k.class, k.probe)
}

func (k autoLearningKey) revocationKey() autoLearningKey {
	if k.kind == learnings.AutoKindException {
		// The exception applies to the path and class irrespective of its evidence.
		k.probe = ""
	}
	return k
}

// UpsertAutoLearnings persists automatic learnings for repo while enforcing
// hard server-side guardrails: protected classes (security, data-loss) are
// rejected, existing revocations stay revoked, and active per-repo / per-file
// caps are enforced.
func (s *Store) UpsertAutoLearnings(ctx context.Context, repo string, entries []learnings.AutoEntry, maxPerRepo, maxPerFile int, now time.Time) ([]AutoLearning, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	repo = strings.TrimSpace(repo)
	if repo == "" || len(repo) > maxRepo || hasControl(repo) {
		return nil, invalid("repository name is required")
	}
	if maxPerRepo <= 0 || maxPerRepo > learnings.DefaultMaxAutoPerRepo {
		maxPerRepo = learnings.DefaultMaxAutoPerRepo
	}
	if maxPerFile <= 0 || maxPerFile > learnings.DefaultMaxAutoPerFile {
		maxPerFile = learnings.DefaultMaxAutoPerFile
	}
	now = now.UTC()
	maxExpires := now.Add(365 * 24 * time.Hour)

	var saved []AutoLearning
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var existing []storedAutoLearning
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("LOWER(repo) = ?", strings.ToLower(repo)).Order("id ASC").Find(&existing).Error; err != nil {
			return fmt.Errorf("load auto-learnings for %s: %w", repo, err)
		}
		byKey := make(map[autoLearningKey]storedAutoLearning, len(existing))
		revoked := make(map[autoLearningKey]bool)
		activeRepo := 0
		activeFile := map[string]int{}
		for _, row := range existing {
			if !strings.EqualFold(row.Repo, repo) {
				continue
			}
			var prov learnings.AutoProvenance
			_ = json.Unmarshal(row.Provenance, &prov)
			key := autoKey(row.Kind, row.Path, row.Class, prov.ProbeID)
			if row.RevokedAt != nil {
				revoked[key.revocationKey()] = true
				continue
			}
			if _, exists := byKey[key]; strings.EqualFold(row.Repo, repo) && (!exists || row.ID == key.id(repo)) {
				byKey[key] = row
			}
			if row.ExpiresAt.After(now) {
				activeRepo++
				if key.path != "" {
					activeFile[key.path]++
				}
			}
		}

		for _, e := range entries {
			key := autoKey(e.Kind, e.Path, e.Class, e.Provenance.ProbeID)
			switch key.kind {
			case learnings.AutoKindException:
				if learnings.IsProtectedClass(key.class) {
					return invalid("protected classes cannot be suppressed automatically")
				}
			case learnings.AutoKindConvention:
			default:
				return invalid("unknown automatic learning kind")
			}
			if len(key.path) > maxPath || len(key.class) > 64 || hasControl(key.path) || hasControl(key.class) || hasControl(key.probe) ||
				key.path == "." || key.path == ".." || strings.HasPrefix(key.path, "../") || strings.HasPrefix(key.path, "/") {
				return invalid("invalid automatic learning identity")
			}
			if revoked[key.revocationKey()] {
				continue
			}
			id := key.id(repo)
			prev, exists := byKey[key]
			if exists {
				// Preserve links to active entries written under legacy IDs.
				id = prev.ID
			}
			isNewActive := !exists || !prev.ExpiresAt.After(now)
			if isNewActive {
				if activeRepo >= maxPerRepo {
					continue
				}
				if key.path != "" && activeFile[key.path] >= maxPerFile {
					continue
				}
			}
			e.Provenance.ProbeID = key.probe
			provRaw, err := json.Marshal(e.Provenance)
			if err != nil {
				return fmt.Errorf("encode provenance: %w", err)
			}
			created := e.CreatedAt.UTC()
			if created.IsZero() {
				created = now
			}
			if exists {
				created = prev.CreatedAt
			}
			expires := e.ExpiresAt.UTC()
			if expires.IsZero() || !expires.After(now) {
				expires = now.Add(learnings.DefaultAutoTTLDays * 24 * time.Hour)
			}
			if expires.After(maxExpires) {
				expires = maxExpires
			}
			row := storedAutoLearning{
				ID:         id,
				Repo:       repo,
				Kind:       key.kind,
				Path:       key.path,
				Class:      key.class,
				Title:      text(strings.TrimSpace(e.Title), 300),
				Guidance:   text(strings.TrimSpace(e.Guidance), maxText),
				Provenance: provRaw,
				CreatedAt:  created,
				ExpiresAt:  expires,
			}
			if exists {
				row.Repo = prev.Repo
			} else {
				if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error; err != nil {
					return fmt.Errorf("insert auto-learning: %w", err)
				}
				var owner storedAutoLearning
				if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&owner, "id = ?", id).Error; err != nil {
					return fmt.Errorf("read automatic learning owner: %w", err)
				}
				var prov learnings.AutoProvenance
				_ = json.Unmarshal(owner.Provenance, &prov)
				if !strings.EqualFold(owner.Repo, repo) || autoKey(owner.Kind, owner.Path, owner.Class, prov.ProbeID) != key {
					return invalid("automatic learning identity is already in use")
				}
				if owner.RevokedAt != nil {
					continue
				}
				row.Repo = owner.Repo
				row.CreatedAt = owner.CreatedAt
			}
			if err := tx.Model(&storedAutoLearning{}).Where("id = ? AND repo = ? AND revoked_at IS NULL", id, row.Repo).
				Updates(map[string]any{"title": row.Title, "guidance": row.Guidance, "provenance": row.Provenance, "expires_at": row.ExpiresAt}).Error; err != nil {
				return fmt.Errorf("update auto-learning: %w", err)
			}
			byKey[key] = row
			if isNewActive {
				activeRepo++
				if key.path != "" {
					activeFile[key.path]++
				}
			}
			saved = append(saved, row.toPublic(now))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return saved, nil
}

// ListAutoLearnings returns automatic learnings filtered by repo (optional) and
// activity status.
func (s *Store) ListAutoLearnings(ctx context.Context, repo string, includeInactive bool, now time.Time) ([]AutoLearning, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	now = now.UTC()
	q := s.db.WithContext(ctx).Model(&storedAutoLearning{})
	if repo = strings.TrimSpace(repo); repo != "" {
		q = q.Where("repo = ?", repo)
	}
	if !includeInactive {
		q = q.Where("revoked_at IS NULL AND expires_at > ?", now)
	}
	var rows []storedAutoLearning
	if err := q.Order("repo ASC, created_at DESC, id ASC").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("list auto-learnings: %w", err)
	}
	out := make([]AutoLearning, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.toPublic(now))
	}
	return out, nil
}

// RevokeAutoLearning marks an automatic learning revoked with actor and reason.
func (s *Store) RevokeAutoLearning(ctx context.Context, id, actor, reason string, now time.Time) (AutoLearning, error) {
	return s.revokeAutoLearning(ctx, id, "", actor, reason, now)
}

func (s *Store) revokeAutoLearning(ctx context.Context, id, repoScope, actor, reason string, now time.Time) (AutoLearning, error) {
	if err := ctx.Err(); err != nil {
		return AutoLearning{}, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return AutoLearning{}, errors.New("auto-learning id is required")
	}
	now = now.UTC()
	var row storedAutoLearning
	if err := s.db.WithContext(ctx).First(&row, "id = ?", id).Error; err != nil {
		return AutoLearning{}, fmt.Errorf("find auto-learning %s: %w", id, err)
	}
	if repoScope != "" && row.Repo != repoScope {
		return AutoLearning{}, gorm.ErrRecordNotFound
	}
	if row.RevokedAt == nil {
		row.RevokedAt = &now
		row.RevokedBy = text(strings.TrimSpace(actor), 200)
		row.RetractReason = text(strings.TrimSpace(reason), 500)
		if err := s.db.WithContext(ctx).Model(&row).Updates(map[string]any{
			"revoked_at":     row.RevokedAt,
			"revoked_by":     row.RevokedBy,
			"retract_reason": row.RetractReason,
		}).Error; err != nil {
			return AutoLearning{}, fmt.Errorf("revoke auto-learning %s: %w", id, err)
		}
	}
	return row.toPublic(now), nil
}

// RetractAutoLearnings revokes any active automatic exception for (repo, path, class)
// when a subsequent human fix confirms the defect class is real there.
func (s *Store) RetractAutoLearnings(ctx context.Context, repo, filePath, class, reason string, now time.Time) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	now = now.UTC()
	res := s.db.WithContext(ctx).Model(&storedAutoLearning{}).
		Where("repo = ? AND path = ? AND class = ? AND kind = ? AND revoked_at IS NULL",
			strings.TrimSpace(repo), autoLearningPath(filePath), strings.ToLower(strings.TrimSpace(class)), learnings.AutoKindException).
		Updates(map[string]any{
			"revoked_at":     now,
			"revoked_by":     "auto-retract",
			"retract_reason": text(strings.TrimSpace(reason), 500),
		})
	if res.Error != nil {
		return 0, fmt.Errorf("retract auto-learnings for %s %s (%s): %w", repo, filePath, class, res.Error)
	}
	return res.RowsAffected, nil
}

// --- HTTP handlers on insights.Component -------------------------------------

type autoLearningsSyncRequest struct {
	Repo        string                     `json:"repo"`
	Entries     []learnings.AutoEntry      `json:"entries"`
	Retractions []learnings.AutoRetraction `json:"retractions"`
	MaxPerRepo  int                        `json:"max_per_repo,omitempty"`
	MaxPerFile  int                        `json:"max_per_file,omitempty"`
}

type autoLearningsListResponse struct {
	Items []AutoLearning `json:"items"`
}

func (c *Component) listAutoLearnings(w http.ResponseWriter, r *http.Request) {
	if _, ok := c.need(w, r, false); !ok {
		return
	}
	repo := strings.TrimSpace(r.URL.Query().Get("repo"))
	includeInactive := r.URL.Query().Get("include_inactive") == "1" || r.URL.Query().Get("include_inactive") == "true"
	items, err := c.store.ListAutoLearnings(r.Context(), repo, includeInactive, c.now())
	if err != nil {
		c.log.Error("insights: list auto-learnings", "error", err)
		http.Error(w, "could not read automatic learnings", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, autoLearningsListResponse{Items: items})
}

func (c *Component) syncAutoLearnings(w http.ResponseWriter, r *http.Request) {
	who, ok := c.need(w, r, true)
	if !ok {
		return
	}
	var req autoLearningsSyncRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON payload", http.StatusBadRequest)
		return
	}
	if !who.requireRepo(w, req.Repo) {
		return
	}
	now := c.now()
	var retracted int64
	for _, ret := range req.Retractions {
		n, err := c.store.RetractAutoLearnings(r.Context(), req.Repo, ret.Path, ret.Class, ret.Reason, now)
		if err != nil {
			c.log.Error("insights: retract auto-learnings", "error", err)
			http.Error(w, "could not retract automatic learnings", http.StatusInternalServerError)
			return
		}
		retracted += n
	}
	saved, err := c.store.UpsertAutoLearnings(r.Context(), req.Repo, req.Entries, req.MaxPerRepo, req.MaxPerFile, now)
	if err != nil {
		if errors.Is(err, ErrInvalid) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		c.log.Error("insights: sync auto-learnings", "error", err)
		http.Error(w, "could not save automatic learnings", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items":     saved,
		"retracted": retracted,
	})
}

func (c *Component) revokeAutoLearning(w http.ResponseWriter, r *http.Request) {
	var actor, repoScope string
	if r.Header.Get("Authorization") != "" {
		who, ok := c.authenticate(r)
		if !ok {
			w.Header().Set("WWW-Authenticate", `Bearer realm="nitpick insights"`)
			http.Error(w, "missing or unknown token", http.StatusUnauthorized)
			return
		}
		if !who.Write {
			http.Error(w, "admin or insights:write role required to revoke automatic learnings", http.StatusForbidden)
			return
		}
		actor, repoScope = who.Name, who.RepoScope
	} else if id, ok := server.IdentityFrom(r.Context()); ok {
		if !id.Has(server.Role("admin")) {
			http.Error(w, "admin or insights:write role required to revoke automatic learnings", http.StatusForbidden)
			return
		}
		actor = id.Display()
	} else {
		w.Header().Set("WWW-Authenticate", `Bearer realm="nitpick insights"`)
		http.Error(w, "missing or unknown token", http.StatusUnauthorized)
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		http.Error(w, "invalid JSON payload", http.StatusBadRequest)
		return
	}
	reason := strings.TrimSpace(body.Reason)
	if reason == "" {
		reason = "revoked by operator"
	}
	item, err := c.store.revokeAutoLearning(r.Context(), r.PathValue("id"), repoScope, actor, reason, c.now())
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			http.Error(w, "automatic learning not found", http.StatusNotFound)
			return
		}
		c.log.Error("insights: revoke auto-learning", "error", err)
		http.Error(w, "could not revoke automatic learning", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, item)
}
