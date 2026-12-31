package oauthproxy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/acpldev/gbx/internal/fsutil"
	"github.com/acpldev/gbx/internal/paths"
)

const (
	oauthModelCacheSchemaVersion = 1
	oauthModelCacheMaxBytes      = int64(8 << 20)
	oauthModelCacheDirName       = "oauth-models"
)

// Cache TTLs and clock are package vars so tests can exercise fresh, stale,
// and expired transitions deterministically without sleeping.
var (
	oauthModelCacheFreshTTL    = 15 * time.Minute
	oauthModelCacheMaxStaleTTL = 2 * time.Hour
	oauthModelCacheNow         = time.Now
)

type forceModelCatalogRefreshKey struct{}

// WithForceModelCatalogRefresh marks ctx so OAuth startup model discovery
// bypasses any fresh/stale disk cache and fetches live upstream metadata.
func WithForceModelCatalogRefresh(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, forceModelCatalogRefreshKey{}, true)
}

func forceModelCatalogRefresh(ctx context.Context) bool {
	if oauthModelCacheDisabledByEnv() {
		return true
	}
	if envTruthy("GBX_REFRESH_MODELS") {
		return true
	}
	if ctx == nil {
		return false
	}
	forced, _ := ctx.Value(forceModelCatalogRefreshKey{}).(bool)
	return forced
}

func oauthModelCacheDisabledByEnv() bool {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv("GBX_OAUTH_MODEL_CACHE")))
	switch raw {
	case "0", "false", "no", "off":
		return true
	default:
		return false
	}
}

func envTruthy(key string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

type oauthModelCacheState int

const (
	oauthModelCacheMiss oauthModelCacheState = iota
	oauthModelCacheFresh
	oauthModelCacheStale
	oauthModelCacheExpired
)

// oauthModelCacheEnvelope stores ONLY non-secret model catalog metadata plus
// timestamp and opaque SHA-256 key hash—never tokens, refresh keys, or emails.
type oauthModelCacheEnvelope struct {
	Version   int             `json:"version"`
	Backend   string          `json:"backend"`
	Key       string          `json:"key"`
	FetchedAt time.Time       `json:"fetched_at"`
	Payload   json.RawMessage `json:"payload"`
}

func oauthModelCacheDir() (string, error) {
	if custom := strings.TrimSpace(os.Getenv("GBX_CONFIG_DIR")); custom != "" {
		return filepath.Join(custom, "cache", oauthModelCacheDirName), nil
	}
	cacheDir, err := paths.CacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(cacheDir, oauthModelCacheDirName), nil
}

func normalizeCacheBackend(backend string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(backend)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "oauth"
	}
	return b.String()
}

func oauthModelCacheKey(backend, endpoint, credIdentity string) string {
	h := sha256.New()
	_, _ = h.Write([]byte("v1\x00"))
	_, _ = h.Write([]byte(normalizeCacheBackend(backend)))
	_, _ = h.Write([]byte("\x00"))
	_, _ = h.Write([]byte(strings.TrimRight(strings.TrimSpace(endpoint), "/")))
	_, _ = h.Write([]byte("\x00"))
	_, _ = h.Write([]byte(strings.TrimSpace(credIdentity)))
	return hex.EncodeToString(h.Sum(nil))
}

func oauthModelCachePath(dir, backend, key string) string {
	prefix := key
	if len(prefix) > 24 {
		prefix = prefix[:24]
	}
	return filepath.Join(dir, fmt.Sprintf("%s-%s.json", normalizeCacheBackend(backend), prefix))
}

func loadOAuthModelCache[T any](backend, endpoint, credIdentity string) (value T, fetchedAt time.Time, state oauthModelCacheState) {
	var zero T
	if oauthModelCacheDisabledByEnv() {
		return zero, time.Time{}, oauthModelCacheMiss
	}
	dir, err := oauthModelCacheDir()
	if err != nil {
		return zero, time.Time{}, oauthModelCacheMiss
	}
	normBackend := normalizeCacheBackend(backend)
	key := oauthModelCacheKey(normBackend, endpoint, credIdentity)
	path := oauthModelCachePath(dir, normBackend, key)

	file, err := os.Open(path)
	if err != nil {
		return zero, time.Time{}, oauthModelCacheMiss
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, oauthModelCacheMaxBytes+1))
	if err != nil || int64(len(raw)) > oauthModelCacheMaxBytes || len(raw) == 0 {
		return zero, time.Time{}, oauthModelCacheMiss
	}
	var env oauthModelCacheEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return zero, time.Time{}, oauthModelCacheMiss
	}
	if env.Version != oauthModelCacheSchemaVersion || env.Backend != normBackend || env.Key != key || env.FetchedAt.IsZero() || len(env.Payload) == 0 {
		return zero, time.Time{}, oauthModelCacheMiss
	}
	var decoded T
	if err := json.Unmarshal(env.Payload, &decoded); err != nil {
		return zero, time.Time{}, oauthModelCacheMiss
	}
	now := oauthModelCacheNow()
	age := now.Sub(env.FetchedAt)
	if age < -time.Minute {
		return decoded, env.FetchedAt, oauthModelCacheExpired
	}
	if age < oauthModelCacheFreshTTL {
		return decoded, env.FetchedAt, oauthModelCacheFresh
	}
	if age < oauthModelCacheMaxStaleTTL {
		return decoded, env.FetchedAt, oauthModelCacheStale
	}
	return decoded, env.FetchedAt, oauthModelCacheExpired
}

func saveOAuthModelCache[T any](backend, endpoint, credIdentity string, value T) error {
	if oauthModelCacheDisabledByEnv() {
		return nil
	}
	dir, err := oauthModelCacheDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	payload, err := json.Marshal(value)
	if err != nil {
		return err
	}
	normBackend := normalizeCacheBackend(backend)
	key := oauthModelCacheKey(normBackend, endpoint, credIdentity)
	env := oauthModelCacheEnvelope{
		Version:   oauthModelCacheSchemaVersion,
		Backend:   normBackend,
		Key:       key,
		FetchedAt: oauthModelCacheNow().UTC(),
		Payload:   payload,
	}
	encoded, err := json.Marshal(env)
	if err != nil {
		return err
	}
	path := oauthModelCachePath(dir, normBackend, key)
	return fsutil.WriteFileAtomic(path, encoded, 0o600)
}

// ClearOAuthModelCache deletes cached model catalog files for backend (or all
// backends when backend is empty). Called after OAuth re-authentication so a
// freshly authenticated account always fetches its live catalog.
func ClearOAuthModelCache(backend string) error {
	dir, err := oauthModelCacheDir()
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	prefix := ""
	if strings.TrimSpace(backend) != "" {
		prefix = normalizeCacheBackend(backend) + "-"
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		if prefix != "" && !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}
		_ = os.Remove(filepath.Join(dir, entry.Name()))
	}
	return nil
}

type oauthCachedCatalogResult[T any] struct {
	models                T
	fromCache             bool
	staleFallback         bool
	needBackgroundRefresh bool
}

// resolveOAuthCachedCatalog serves a fresh or stale-while-revalidate disk cache
// hit immediately without blocking on the network, or performs a synchronous
// upstream fetch when missing, corrupt, expired beyond maxStaleTTL, or forced.
func resolveOAuthCachedCatalog[T any](
	ctx context.Context,
	backend, endpoint, credIdentity string,
	isEmpty func(T) bool,
	fetch func(context.Context) (T, error),
) (oauthCachedCatalogResult[T], error) {
	force := forceModelCatalogRefresh(ctx)
	var expiredCached T
	hasExpired := false

	if !force {
		cached, fetchedAt, state := loadOAuthModelCache[T](backend, endpoint, credIdentity)
		if !isEmpty(cached) {
			age := oauthModelCacheNow().Sub(fetchedAt).Round(time.Second)
			switch state {
			case oauthModelCacheFresh:
				LogDebugEvent("oauth_model_cache_hit", "backend", backend, "state", "fresh", "age", age)
				return oauthCachedCatalogResult[T]{models: cached, fromCache: true}, nil
			case oauthModelCacheStale:
				LogDebugEvent("oauth_model_cache_hit", "backend", backend, "state", "stale", "age", age)
				return oauthCachedCatalogResult[T]{models: cached, fromCache: true, needBackgroundRefresh: true}, nil
			case oauthModelCacheExpired:
				expiredCached = cached
				hasExpired = true
			}
		}
	}

	fresh, err := fetch(ctx)
	if err == nil && !isEmpty(fresh) {
		if saveErr := saveOAuthModelCache(backend, endpoint, credIdentity, fresh); saveErr != nil {
			LogDebugEvent("oauth_model_cache_save_failed", "backend", backend, "error", saveErr)
		} else {
			LogDebugEvent("oauth_model_cache_store", "backend", backend, "forced", force)
		}
		return oauthCachedCatalogResult[T]{models: fresh}, nil
	}
	if ctx != nil && ctx.Err() != nil {
		return oauthCachedCatalogResult[T]{}, ctx.Err()
	}
	if !force && hasExpired {
		LogWarnEvent("oauth_model_cache_stale_fallback", "backend", backend, "error", err)
		return oauthCachedCatalogResult[T]{models: expiredCached, fromCache: true, staleFallback: true}, nil
	}
	return oauthCachedCatalogResult[T]{}, err
}

// startOAuthModelBackgroundRefresh runs one non-blocking catalog refresh bound
// to parent and returns a cleanup callback that cancels and waits for the
// goroutine to exit before the owning Runtime closes its HTTP clients.
func startOAuthModelBackgroundRefresh[T any](
	parent context.Context,
	backend, endpoint, credIdentity string,
	isEmpty func(T) bool,
	fetch func(context.Context) (T, error),
	onUpdated func(T),
) func() {
	if parent == nil {
		parent = context.Background()
	}
	refreshCtx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	go func() {
		defer close(done)
		reqCtx, reqCancel := context.WithTimeout(refreshCtx, 20*time.Second)
		defer reqCancel()
		fresh, err := fetch(reqCtx)
		if err != nil || isEmpty(fresh) {
			if refreshCtx.Err() == nil {
				LogDebugEvent("oauth_model_cache_refresh_failed", "backend", backend, "error", err)
			}
			return
		}
		if saveErr := saveOAuthModelCache(backend, endpoint, credIdentity, fresh); saveErr != nil {
			LogDebugEvent("oauth_model_cache_save_failed", "backend", backend, "error", saveErr)
		} else {
			LogDebugEvent("oauth_model_cache_refreshed", "backend", backend)
		}
		if onUpdated != nil && refreshCtx.Err() == nil {
			onUpdated(fresh)
		}
	}()
	return func() {
		cancel()
		<-done
	}
}
