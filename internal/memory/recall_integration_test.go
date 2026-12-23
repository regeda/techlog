//go:build integration

package memory_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/qdrant/go-client/qdrant"
	"github.com/regeda/techlog/internal/event"
	"github.com/regeda/techlog/internal/memory"
	"github.com/regeda/techlog/internal/service"
	"github.com/regeda/techlog/internal/store/sqlite"
)

// These run the whole path: a record in SQLite, its vector in Qdrant, and recall
// through the service. They need Qdrant and Ollama (make memory-up and
// make memory-pull); an unreachable server fails the test, it does not skip.

var ctx = context.Background()

const qdrantAddr = "localhost:6334"

// fixture is a fresh collection and store for one test.
type fixture struct {
	store      *sqlite.Store
	collection string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	name := fmt.Sprintf("techlog_events_test_%d", time.Now().UnixNano())
	st, err := sqlite.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	client, err := qdrant.NewClient(&qdrant.Config{Host: "localhost", Port: 6334, SkipCompatibilityCheck: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := client.DeleteCollection(ctx, name); err != nil {
			t.Errorf("drop %s: %v", name, err)
		}
		if err := client.Close(); err != nil {
			t.Errorf("close qdrant: %v", err)
		}
	})
	return &fixture{collection: name, store: st}
}

// memoryFor opens the memory on the fixture's collection. Two calls share it,
// as two server starts would.
func (f *fixture) memoryFor(t *testing.T) *memory.Memory {
	t.Helper()
	m, err := memory.New(memory.Config{QdrantAddr: qdrantAddr, Collection: f.collection})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Errorf("close memory: %v", err)
		}
	})
	return m
}

func (f *fixture) service(t *testing.T, m *memory.Memory) *service.Service {
	t.Helper()
	svc, err := service.New(f.store, service.WithMemory(m))
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func (f *fixture) record(t *testing.T, svc *service.Service, key, system, typ, summary string) event.Event {
	t.Helper()
	doc := map[string]any{
		"type":            typ,
		"actor":           map[string]any{"kind": "ai_agent", "id": "agent:integration"},
		"subject":         map[string]any{"system": system},
		"summary":         summary,
		"idempotency_key": key,
	}
	ev, err := svc.Record(ctx, doc, service.MethodAgent)
	if err != nil {
		t.Fatalf("record %s: %v", key, err)
	}
	return ev
}

func TestRecordIsFoundByIdenticalQuery(t *testing.T) {
	f := newFixture(t)
	svc := f.service(t, f.memoryFor(t))
	ev := f.record(t, svc, "same", "techlog", "problem.reported", "Search misses events worded differently")

	got, err := svc.Recall(ctx, "Search misses events worded differently", "", nil, 5)
	if err != nil {
		t.Fatal(err)
	}
	// Documents and queries carry different task prefixes, so an identical text
	// scores below 1.0 (0.89 with nomic-embed-text). Assert rank, and a floor.
	if len(got) == 0 || got[0].ID != ev.ID || got[0].Score <= 0.85 {
		t.Fatalf("recalled %v, want %s first with score above 0.85", got, ev.ID)
	}
}

func TestRecallFindsDifferentWording(t *testing.T) {
	f := newFixture(t)
	svc := f.service(t, f.memoryFor(t))
	for i, s := range []string{
		"Deploy pipeline cache keys change on every run",
		"Invoice export drops the currency column",
		"Dark mode colours are unreadable in the event table",
		"Backups run twice on the first Sunday of the month",
		"Spring Spin seed data lacks a release event",
	} {
		f.record(t, svc, fmt.Sprintf("other-%d", i), "techlog", "problem.reported", s)
	}
	want := f.record(t, svc, "target", "techlog", "problem.reported", "authentication latency went up after the token change")

	got, err := svc.Recall(ctx, "login is slow", "", nil, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 || got[0].ID != want.ID {
		t.Fatalf("recalled %v, want %s first", got, want.ID)
	}
}

func TestRecallIsolatesSystems(t *testing.T) {
	f := newFixture(t)
	svc := f.service(t, f.memoryFor(t))
	for i := range 3 {
		f.record(t, svc, fmt.Sprintf("a-%d", i), "alpha", "problem.reported", fmt.Sprintf("login is slow on node %d", i))
		f.record(t, svc, fmt.Sprintf("b-%d", i), "beta", "problem.reported", fmt.Sprintf("login is slow on node %d", i))
	}
	got, err := svc.Recall(ctx, "login is slow", "alpha", nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 {
		t.Fatal("recall returned nothing for alpha")
	}
	for _, e := range got {
		if e.Subject.System != "alpha" {
			t.Fatalf("event %s is in %q, want only alpha", e.ID, e.Subject.System)
		}
	}
}

func TestRecallFiltersTypes(t *testing.T) {
	f := newFixture(t)
	svc := f.service(t, f.memoryFor(t))
	f.record(t, svc, "p", "techlog", "problem.reported", "login is slow")
	f.record(t, svc, "d", "techlog", "decision.made", "login is slow is accepted for now")

	got, err := svc.Recall(ctx, "login is slow", "", []string{"problem.reported"}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Type != "problem.reported" {
		t.Fatalf("recalled %v, want only the problem", got)
	}
}

func TestRecallLimitHolds(t *testing.T) {
	f := newFixture(t)
	svc := f.service(t, f.memoryFor(t))
	for i := range 6 {
		f.record(t, svc, fmt.Sprintf("s-%d", i), "techlog", "problem.reported", fmt.Sprintf("login is slow case %d", i))
	}
	got, err := svc.Recall(ctx, "login is slow", "", nil, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 5 {
		t.Fatalf("limit 5 returned %d", len(got))
	}
	got, err = svc.Recall(ctx, "login is slow", "", nil, 500)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 6 {
		t.Fatalf("limit 500 (capped at 100) returned %d, want all 6", len(got))
	}
}

func TestRecordPersistsAcrossServices(t *testing.T) {
	f := newFixture(t)
	first := f.service(t, f.memoryFor(t))
	ev := f.record(t, first, "persist", "techlog", "problem.reported", "login is slow after restart")

	second := f.service(t, f.memoryFor(t))
	got, err := second.Recall(ctx, "login is slow after restart", "", nil, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 || got[0].ID != ev.ID {
		t.Fatalf("second service recalled %v, want %s", got, ev.ID)
	}
}

func TestReindexRestoresPoints(t *testing.T) {
	f := newFixture(t)
	m := f.memoryFor(t)
	svc := f.service(t, m)
	for i := range 3 {
		f.record(t, svc, fmt.Sprintf("r-%d", i), "techlog", "problem.reported", fmt.Sprintf("login is slow case %d", i))
	}
	client, err := qdrant.NewClient(&qdrant.Config{Host: "localhost", Port: 6334, SkipCompatibilityCheck: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := client.Close(); err != nil {
			t.Errorf("close qdrant: %v", err)
		}
	}()
	if err := client.DeleteCollection(ctx, f.collection); err != nil {
		t.Fatal(err)
	}

	n, err := svc.Reindex(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("Reindex indexed %d, want 3", n)
	}
	got, err := svc.Recall(ctx, "login is slow", "", nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("after reindex recall returned %d, want 3", len(got))
	}
}

func TestReindexTwiceKeepsCount(t *testing.T) {
	f := newFixture(t)
	svc := f.service(t, f.memoryFor(t))
	for i := range 3 {
		f.record(t, svc, fmt.Sprintf("t-%d", i), "techlog", "problem.reported", fmt.Sprintf("login is slow case %d", i))
	}
	if _, err := svc.Reindex(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Reindex(ctx, nil); err != nil {
		t.Fatal(err)
	}
	got, err := svc.Recall(ctx, "login is slow", "", nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("after two reindexes recall returned %d, want 3", len(got))
	}
}

func TestRecallBeforeAnyRecordIsEmpty(t *testing.T) {
	f := newFixture(t)
	svc := f.service(t, f.memoryFor(t))
	got, err := svc.Recall(ctx, "login is slow", "", nil, 5)
	if err != nil {
		t.Fatalf("recall on a new collection: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("recalled %v from an empty collection", got)
	}
}

func TestStaleVectorIsDropped(t *testing.T) {
	f := newFixture(t)
	m := f.memoryFor(t)
	svc := f.service(t, m)
	// Indexed but never stored in SQLite: the vector is stale.
	ghost := event.Event{ID: "evt_ghost", Summary: "login is slow ghost", Type: "problem.reported", Subject: event.Subject{System: "techlog"}}
	if err := m.Index(ctx, ghost); err != nil {
		t.Fatal(err)
	}
	got, err := svc.Recall(ctx, "login is slow ghost", "", nil, 5)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range got {
		if e.ID == "evt_ghost" {
			t.Fatal("a vector with no event in SQLite was returned")
		}
	}
}
