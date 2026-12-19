package modelsdev

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
)

const (
	refreshInterval = time.Hour
	retryInterval   = 5 * time.Minute
	fetchTimeout    = 60 * time.Second
)

// Options configures a Catalog. The zero value serves the embedded snapshot.
type Options struct {
	URL          string // catalog endpoint; empty means DefaultURL
	CachePath    string // file keeping the last download; empty disables it
	DisableFetch bool   // never contact URL (air-gapped installs)
}

// Catalog answers model-list lookups. It is safe for concurrent use and holds
// only public, tenant-independent data.
type Catalog struct {
	opts    Options
	client  *http.Client
	current atomic.Pointer[Snapshot]
}

// New returns a catalog that is ready to serve, using whichever is newer of the
// embedded snapshot and the disk cache. It does no network I/O; see Start.
func New(opts Options) *Catalog {
	if opts.URL == "" {
		opts.URL = DefaultURL
	}
	c := &Catalog{opts: opts, client: &http.Client{Timeout: fetchTimeout}}
	snapshot, err := loadEmbedded()
	if err != nil {
		slog.Error("modelsdev: embedded snapshot unusable", "error", err)
		snapshot = &Snapshot{}
	}
	if cached, err := readCache(opts.CachePath); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			slog.Warn("modelsdev: ignoring unreadable cache", "path", opts.CachePath, "error", err)
		}
	} else if cached != nil && cached.URL == opts.URL &&
		(snapshot.URL != opts.URL || cached.FetchedAt.After(snapshot.FetchedAt)) {
		snapshot = cached
	}
	c.current.Store(snapshot)
	return c
}

// Models returns the current models of a models.dev provider, newest first.
// The result is empty when the provider is unknown or has no current model.
func (c *Catalog) Models(providerID string) []Model {
	return c.current.Load().models(providerID)
}

// ProviderForBase returns the models.dev provider served at an API base URL, or
// "" when there is none or the URL is shared by several.
func (c *Catalog) ProviderForBase(apiBase string) string {
	base := normalizeBase(apiBase)
	if base == "" {
		return ""
	}
	return c.current.Load().byBase[base]
}

// Start refreshes the catalog in the background until ctx is done.
func (c *Catalog) Start(ctx context.Context) {
	if c.opts.DisableFetch {
		return
	}
	go func() {
		for {
			wait := refreshInterval
			if err := c.Refresh(ctx); err != nil {
				if ctx.Err() != nil {
					return
				}
				slog.Warn("modelsdev: refresh failed, keeping current catalog", "url", c.opts.URL, "error", err)
				wait = retryInterval
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
		}
	}()
}

// Refresh downloads the catalog if it changed. On error the current catalog
// stays in place.
func (c *Catalog) Refresh(ctx context.Context) error {
	if c.opts.DisableFetch {
		return nil
	}
	current := c.current.Load()
	etag := ""
	if current.URL == c.opts.URL {
		etag = current.ETag
	}
	next, err := Fetch(ctx, c.client, c.opts.URL, etag)
	if err != nil {
		return err
	}
	if next == nil {
		return nil // unchanged
	}
	c.current.Store(next)
	slog.Info("modelsdev: catalog updated", "providers", len(next.Providers))
	if err := writeCache(c.opts.CachePath, next); err != nil {
		slog.Warn("modelsdev: cache write failed", "path", c.opts.CachePath, "error", err)
	}
	return nil
}

// Fetch downloads and parses a catalog. It returns nil without an error when
// the server reports that etag is still current.
func Fetch(ctx context.Context, client *http.Client, url, etag string) (*Snapshot, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "goclaw")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified && etag != "" {
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("catalog returned HTTP %d", resp.StatusCode)
	}
	snapshot, err := ParseCatalog(resp.Body)
	if err != nil {
		return nil, err
	}
	snapshot.URL = url
	snapshot.ETag = resp.Header.Get("ETag")
	snapshot.FetchedAt = time.Now().UTC()
	return snapshot, nil
}

func readCache(path string) (*Snapshot, error) {
	if path == "" {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return DecodeSnapshot(f)
}

// writeCache replaces the cache atomically so a crash cannot leave half a file.
func writeCache(path string, s *Snapshot) error {
	if path == "" {
		return nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".models-dev-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after the rename
	if err := EncodeSnapshot(tmp, s); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
