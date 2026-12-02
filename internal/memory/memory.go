package memory

import (
	"context"
	"crypto/sha1" //nolint:gosec // RFC 9562 version 5 mandates SHA-1; not used for security
	"errors"
	"fmt"
	"strings"
	"sync"
	"uuid"

	"github.com/regeda/techlog/internal/event"
)

const (
	defaultCollection = "techlog_events"
	defaultOllamaURL  = "http://localhost:11434"
	defaultEmbedModel = "nomic-embed-text"
	defaultLimit      = 5
	maxLimit          = 100
	prefixDocument    = "search_document: "
	prefixQuery       = "search_query: "
)

// pointNamespace seeds the UUID version 5 of every point, so an event always
// maps to the same point.
var pointNamespace = uuid.MustParse("9b2f6c1e-3d4a-4f7b-8e5c-1a2b3c4d5e6f")

// Config says where the memory's services are. Empty fields take the defaults.
type Config struct {
	QdrantAddr string // gRPC host:port, for example localhost:6334
	Collection string // default techlog_events
	OllamaURL  string // default http://localhost:11434
	EmbedModel string // default nomic-embed-text
}

// Filter narrows a recall. Empty System and Types mean any.
type Filter struct {
	System string
	Types  []string
	Limit  int
}

// Memory indexes event summaries as vectors and finds events by meaning. It
// makes no network call in New; the services are reached on first use.
type Memory struct {
	ollama *OllamaClient
	qdrant *qdrantStore

	mu   sync.Mutex
	size uint64 // vector size the collection is known to hold, 0 until checked
}

// New returns a Memory for cfg, with defaults for empty fields.
func New(cfg Config) (*Memory, error) {
	if cfg.Collection == "" {
		cfg.Collection = defaultCollection
	}
	if cfg.OllamaURL == "" {
		cfg.OllamaURL = defaultOllamaURL
	}
	if cfg.EmbedModel == "" {
		cfg.EmbedModel = defaultEmbedModel
	}
	q, err := newQdrantStore(cfg.QdrantAddr, cfg.Collection)
	if err != nil {
		return nil, err
	}
	return &Memory{ollama: NewOllamaClient(cfg.OllamaURL, cfg.EmbedModel), qdrant: q}, nil
}

// Close releases the Qdrant connection.
func (m *Memory) Close() error { return m.qdrant.close() }

// Ping reports whether Ollama and Qdrant answer.
func (m *Memory) Ping(ctx context.Context) error {
	if err := m.ollama.Ping(ctx); err != nil {
		return err
	}
	return m.qdrant.ping(ctx)
}

// Index embeds the summary of ev and stores the vector. An empty summary is
// not indexed.
func (m *Memory) Index(ctx context.Context, ev event.Event) error {
	if strings.TrimSpace(ev.Summary) == "" {
		return nil
	}
	vec, err := m.ollama.Embed(ctx, prefixDocument, ev.Summary)
	if err != nil {
		return err
	}
	if err := m.ensure(ctx, uint64(len(vec))); err != nil {
		return err
	}
	payload := map[string]any{"event_id": ev.ID, "system": ev.Subject.System, "type": ev.Type}
	return m.qdrant.upsert(ctx, PointID(ev.ID), vec, payload)
}

// Recall returns the events nearest to query, best first. It always returns the
// nearest events, even unrelated ones. The collection is created if missing, so
// a recall before any record is empty rather than an error; a collection of
// another vector size is an error that names techlog reindex.
func (m *Memory) Recall(ctx context.Context, query string, f Filter) ([]Hit, error) {
	if strings.TrimSpace(query) == "" {
		return nil, errors.New("query is required")
	}
	vec, err := m.ollama.Embed(ctx, prefixQuery, query)
	if err != nil {
		return nil, err
	}
	if err := m.ensure(ctx, uint64(len(vec))); err != nil {
		return nil, err
	}
	limit := ClampLimit(f.Limit)
	//nolint:gosec // ClampLimit returns 5 to 100, so the conversion cannot overflow
	return m.qdrant.search(ctx, vec, f.System, f.Types, uint64(limit))
}

// Reindex recreates the collection, sized for the model, and indexes every
// event that events yields. It stops at the first event that fails.
func (m *Memory) Reindex(ctx context.Context, events func(yield func(event.Event) bool)) error {
	probe, err := m.ollama.Embed(ctx, prefixDocument, "techlog")
	if err != nil {
		return err
	}
	size := uint64(len(probe))
	if err := m.qdrant.recreate(ctx, size); err != nil {
		return err
	}
	m.mu.Lock()
	m.size = size
	m.mu.Unlock()

	var ierr error
	events(func(ev event.Event) bool {
		if ierr = m.Index(ctx, ev); ierr != nil {
			ierr = fmt.Errorf("reindex %s: %w", ev.ID, ierr)
			return false
		}
		return true
	})
	return ierr
}

// ensure makes sure the collection exists with the given vector size. It checks
// once per size; a later call with another size reaches Qdrant and fails there.
func (m *Memory) ensure(ctx context.Context, size uint64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.size == size {
		return nil
	}
	if err := m.qdrant.ensure(ctx, size); err != nil {
		return err
	}
	m.size = size
	return nil
}

// ClampLimit returns the number of hits to ask for: the default for zero or less,
// and at most maxLimit.
func ClampLimit(n int) int {
	switch {
	case n <= 0:
		return defaultLimit
	case n > maxLimit:
		return maxLimit
	}
	return n
}

// PointID returns the Qdrant point id for an event: a UUID version 5 of its id.
//
// The standard uuid package has no version 5 constructor, so this builds one as
// RFC 9562 defines it: SHA-1 over the namespace and the name, then the version
// and variant bits. SHA-1 is required by the format, not used for security.
func PointID(eventID string) string {
	h := sha1.New() //nolint:gosec // RFC 9562 version 5 mandates SHA-1; not used for security
	h.Write(pointNamespace[:])
	h.Write([]byte(eventID))
	var id uuid.UUID
	copy(id[:], h.Sum(nil))
	id[6] = id[6]&0x0f | 0x50 // version 5
	id[8] = id[8]&0x3f | 0x80 // RFC 4122 variant
	return id.String()
}
