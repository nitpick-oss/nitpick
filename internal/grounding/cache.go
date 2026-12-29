package grounding

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// FileIndexSchemaVersion bumps whenever the persisted FileIndex layout or
// extractor semantics change so stale cache entries are ignored cleanly.
const FileIndexSchemaVersion = 2

// DefaultDiskCacheMaxBytes caps persistent LSP disk cache size at 128 MB.
const DefaultDiskCacheMaxBytes int64 = 128 << 20

// EnvLSPCacheDir overrides the built-in LSP persistent cache directory.
const EnvLSPCacheDir = "NITPICK_LSP_CACHE_DIR"

// DiskCache persists parsed FileIndex records keyed by (schema_version,
// content_sha256) using atomic writes so concurrent reviews stay safe.
type DiskCache struct {
	dir      string
	maxBytes int64
	writes   atomic.Int64
	pruneMu  sync.Mutex
}

// DefaultCacheDir resolves the built-in LSP cache directory from
// NITPICK_LSP_CACHE_DIR, XDG_CACHE_HOME, or os.UserCacheDir.
func DefaultCacheDir() string {
	if custom := strings.TrimSpace(os.Getenv(EnvLSPCacheDir)); custom != "" {
		return custom
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_CACHE_HOME")); xdg != "" {
		return filepath.Join(xdg, "nitpick", "lsp")
	}
	if base, err := os.UserCacheDir(); err == nil && strings.TrimSpace(base) != "" {
		return filepath.Join(base, "nitpick", "lsp")
	}
	return ""
}

// NewDiskCache constructs a persistent blob-SHA cache rooted at dir. Passing an
// empty dir returns a nil cache (disabled).
func NewDiskCache(dir string, maxBytes int64) *DiskCache {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil
	}
	if maxBytes <= 0 {
		maxBytes = DefaultDiskCacheMaxBytes
	}
	return &DiskCache{
		dir:      dir,
		maxBytes: maxBytes,
	}
}

// ContentDigest computes the hex SHA-256 blob key for language and source bytes.
func ContentDigest(lang Language, src []byte) string {
	h := sha256.New()
	_, _ = h.Write([]byte(lang))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write(src)
	return fmt.Sprintf("%x", h.Sum(nil))
}

func (c *DiskCache) entryPath(sha string) string {
	if len(sha) < 4 {
		return ""
	}
	return filepath.Join(c.dir, fmt.Sprintf("v%d", FileIndexSchemaVersion), sha[:2], sha+".json")
}

// Get loads a cached FileIndex for contentSHA, returning false on miss or corrupt data.
func (c *DiskCache) Get(contentSHA string) (*FileIndex, bool) {
	if c == nil || len(contentSHA) < 4 {
		return nil, false
	}
	p := c.entryPath(contentSHA)
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, false
	}
	var idx FileIndex
	if err := json.Unmarshal(raw, &idx); err != nil {
		return nil, false
	}
	if idx.SchemaVersion != FileIndexSchemaVersion || idx.ContentSHA != contentSHA {
		return nil, false
	}
	return &idx, true
}

// Put atomically writes idx to disk keyed by idx.ContentSHA.
func (c *DiskCache) Put(idx *FileIndex) {
	if c == nil || idx == nil || len(idx.ContentSHA) < 4 {
		return
	}
	p := c.entryPath(idx.ContentSHA)
	if _, err := os.Stat(p); err == nil {
		return
	}
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	idx.SchemaVersion = FileIndexSchemaVersion
	raw, err := json.Marshal(idx)
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return
	}
	if err := os.Rename(tmpName, p); err != nil {
		_ = os.Remove(tmpName)
		return
	}
	// Periodically prune oldest entries so CI caches stay under maxBytes.
	if c.writes.Add(1)%128 == 0 {
		c.Prune()
	}
}

// Prune removes the oldest cache files when total disk usage exceeds maxBytes.
func (c *DiskCache) Prune() {
	if c == nil || c.maxBytes <= 0 {
		return
	}
	if !c.pruneMu.TryLock() {
		return
	}
	defer c.pruneMu.Unlock()

	type item struct {
		path  string
		size  int64
		mtime time.Time
	}
	var items []item
	var total int64
	root := filepath.Join(c.dir, fmt.Sprintf("v%d", FileIndexSchemaVersion))
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".json") {
			return nil
		}
		info, statErr := d.Info()
		if statErr != nil {
			return nil
		}
		items = append(items, item{path: p, size: info.Size(), mtime: info.ModTime()})
		total += info.Size()
		return nil
	})
	if total <= c.maxBytes {
		return
	}
	slices.SortFunc(items, func(a, b item) int {
		if a.mtime.Before(b.mtime) {
			return -1
		}
		if a.mtime.After(b.mtime) {
			return 1
		}
		return strings.Compare(a.path, b.path)
	})
	target := c.maxBytes * 4 / 5
	for _, it := range items {
		if total <= target {
			break
		}
		if os.Remove(it.path) == nil {
			total -= it.size
		}
	}
}
