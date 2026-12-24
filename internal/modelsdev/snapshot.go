// Package modelsdev serves provider model lists from the models.dev catalog
// (https://models.dev, MIT licensed). Lookups are always answered from memory:
// an embedded snapshot is the floor, a disk cache keeps the last download
// across restarts, and a background loop refreshes both.
package modelsdev

import (
	"bytes"
	"cmp"
	"compress/gzip"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// DefaultURL is the public catalog endpoint. It needs no API key.
const DefaultURL = "https://models.dev/api.json"

const (
	// snapshotVersion changes when the stored format does, so a cache written
	// by another version is ignored instead of misread.
	snapshotVersion = 1
	// maxCatalogBytes bounds a (decompressed) catalog; the real one is ~7 MB.
	maxCatalogBytes = 16 << 20

	statusDeprecated = "deprecated"
	typeChat         = "chat"
)

// Model is the part of a models.dev model entry that GoClaw uses.
type Model struct {
	ID          string `json:"id"`
	Name        string `json:"name,omitempty"`
	Type        string `json:"type,omitempty"` // empty means chat
	Status      string `json:"status,omitempty"`
	ReleaseDate string `json:"release_date,omitempty"`
}

// Provider is a models.dev provider with its models.
type Provider struct {
	API    string           `json:"api,omitempty"`
	Models map[string]Model `json:"models"`
}

// Snapshot is a trimmed copy of the catalog plus what is needed to refresh it.
type Snapshot struct {
	Version   int                 `json:"version"`
	URL       string              `json:"url"`
	ETag      string              `json:"etag,omitempty"`
	FetchedAt time.Time           `json:"fetched_at"`
	Providers map[string]Provider `json:"providers"`

	byBase map[string]string // normalized API base -> provider ID
}

//go:embed snapshot.json.gz
var embeddedSnapshot []byte

var loadEmbedded = sync.OnceValues(func() (*Snapshot, error) {
	return DecodeSnapshot(bytes.NewReader(embeddedSnapshot))
})

// ParseCatalog reads a models.dev api.json document. Providers and models that
// do not match the expected shape are skipped, so one bad entry cannot hide the
// rest; a document with no usable model at all is an error.
func ParseCatalog(r io.Reader) (*Snapshot, error) {
	var raw map[string]json.RawMessage
	if err := json.NewDecoder(io.LimitReader(r, maxCatalogBytes)).Decode(&raw); err != nil {
		return nil, fmt.Errorf("decode catalog: %w", err)
	}
	s := &Snapshot{Version: snapshotVersion, Providers: make(map[string]Provider, len(raw))}
	for id, data := range raw {
		var p struct {
			API    string                     `json:"api"`
			Models map[string]json.RawMessage `json:"models"`
		}
		if json.Unmarshal(data, &p) != nil {
			continue
		}
		models := make(map[string]Model, len(p.Models))
		for key, modelData := range p.Models {
			var m Model
			if json.Unmarshal(modelData, &m) != nil || m.ID == "" {
				continue
			}
			models[key] = m
		}
		if len(models) > 0 {
			s.Providers[id] = Provider{API: p.API, Models: models}
		}
	}
	if len(s.Providers) == 0 {
		return nil, errors.New("catalog has no usable providers")
	}
	s.index()
	return s, nil
}

// EncodeSnapshot writes s in the gzipped form DecodeSnapshot reads.
func EncodeSnapshot(w io.Writer, s *Snapshot) error {
	zw, err := gzip.NewWriterLevel(w, gzip.BestCompression)
	if err != nil {
		return err
	}
	if err := json.NewEncoder(zw).Encode(s); err != nil {
		return err
	}
	return zw.Close()
}

// DecodeSnapshot reads a snapshot written by EncodeSnapshot.
func DecodeSnapshot(r io.Reader) (*Snapshot, error) {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return nil, fmt.Errorf("open snapshot: %w", err)
	}
	defer zr.Close()
	var s Snapshot
	if err := json.NewDecoder(io.LimitReader(zr, maxCatalogBytes)).Decode(&s); err != nil {
		return nil, fmt.Errorf("decode snapshot: %w", err)
	}
	if s.Version != snapshotVersion || len(s.Providers) == 0 {
		return nil, fmt.Errorf("unusable snapshot (version %d, %d providers)", s.Version, len(s.Providers))
	}
	s.index()
	return &s, nil
}

func (s *Snapshot) index() {
	s.byBase = make(map[string]string, len(s.Providers))
	for id, p := range s.Providers {
		base := normalizeBase(p.API)
		if base == "" {
			continue
		}
		if _, taken := s.byBase[base]; taken {
			// Several providers share this URL, so it identifies none of them.
			s.byBase[base] = ""
			continue
		}
		s.byBase[base] = id
	}
}

// models lists a provider's current models: deprecated ones are left out, chat
// models come before other types, and newer releases come first.
func (s *Snapshot) models(providerID string) []Model {
	provider := s.Providers[providerID]
	result := make([]Model, 0, len(provider.Models))
	for _, m := range provider.Models {
		if m.Status != statusDeprecated {
			result = append(result, m)
		}
	}
	slices.SortFunc(result, func(a, b Model) int {
		return cmp.Or(
			cmp.Compare(typeRank(a), typeRank(b)),
			cmp.Compare(b.ReleaseDate, a.ReleaseDate),
			cmp.Compare(a.ID, b.ID),
		)
	})
	return result
}

func typeRank(m Model) int {
	if m.Type == "" || m.Type == typeChat {
		return 0
	}
	return 1
}

// normalizeBase reduces an API base to host+path without a trailing /v1, since
// users and models.dev disagree on whether to include it.
func normalizeBase(base string) string {
	u, err := url.Parse(strings.TrimSpace(base))
	if err != nil || u.Host == "" {
		return ""
	}
	path := strings.TrimRight(u.Path, "/")
	path = strings.TrimRight(strings.TrimSuffix(path, "/v1"), "/")
	return strings.ToLower(u.Host) + path
}
