package service_test

import (
	"context"
	"errors"
	"testing"

	"github.com/regeda/techlog/internal/event"
	"github.com/regeda/techlog/internal/memory"
	"github.com/regeda/techlog/internal/service"
)

// fakeMemory stands in for the memory package. It records what it was asked.
type fakeMemory struct {
	indexed   []event.Event
	indexErr  error
	hits      []memory.Hit
	recallErr error
	reindexed []event.Event
	query     string
	filter    memory.Filter
}

func (f *fakeMemory) Index(_ context.Context, ev event.Event) error {
	if f.indexErr != nil {
		return f.indexErr
	}
	f.indexed = append(f.indexed, ev)
	return nil
}

func (f *fakeMemory) Recall(_ context.Context, query string, flt memory.Filter) ([]memory.Hit, error) {
	f.query, f.filter = query, flt
	if f.recallErr != nil {
		return nil, f.recallErr
	}
	return f.hits, nil
}

func TestRecallWrapsMemoryErrors(t *testing.T) {
	m := &fakeMemory{recallErr: errors.New("collection holds vectors of size 768, the model gives 1024")}
	svc, _ := newMemoryService(t, m)
	_, err := svc.Recall(ctx, "login slow", "", nil, 0)
	var me *service.MemoryError
	if !errors.As(err, &me) {
		t.Fatalf("err = %v, want *MemoryError", err)
	}
}

func (f *fakeMemory) Reindex(_ context.Context, events func(yield func(event.Event) bool)) error {
	events(func(ev event.Event) bool {
		f.reindexed = append(f.reindexed, ev)
		return true
	})
	return nil
}

func problemDoc(key string) map[string]any {
	return map[string]any{
		"type":            "problem.reported",
		"actor":           map[string]any{"kind": "ai_agent", "id": "agent:test"},
		"subject":         map[string]any{"system": "techlog"},
		"summary":         "Search misses events worded differently",
		"idempotency_key": key,
	}
}

func newMemoryService(t *testing.T, m *fakeMemory) (*service.Service, *fakeStore) {
	t.Helper()
	fs := newFakeStore()
	svc, err := service.New(fs, service.WithMemory(m))
	if err != nil {
		t.Fatal(err)
	}
	return svc, fs
}

func TestRecordSucceedsWhenMemoryFails(t *testing.T) {
	m := &fakeMemory{indexErr: errors.New("ollama down")}
	svc, fs := newMemoryService(t, m)
	ev, err := svc.Record(ctx, problemDoc("k1"), service.MethodAgent)
	if err != nil {
		t.Fatalf("record with memory failing: %v", err)
	}
	if _, ok := fs.events[ev.ID]; !ok {
		t.Fatal("event not stored")
	}
}

func TestRecordIndexesAfterCommit(t *testing.T) {
	m := &fakeMemory{}
	svc, _ := newMemoryService(t, m)
	ev := record(t, svc, problemDoc("k1"))
	if len(m.indexed) != 1 || m.indexed[0].ID != ev.ID {
		t.Fatalf("indexed = %v, want exactly %s", m.indexed, ev.ID)
	}
}

func TestRecordWithoutMemoryUnchanged(t *testing.T) {
	svc, fs := newService(t)
	if svc.HasMemory() {
		t.Fatal("HasMemory true without WithMemory")
	}
	ev := record(t, svc, problemDoc("k1"))
	if _, ok := fs.events[ev.ID]; !ok {
		t.Fatal("event not stored")
	}
}

func TestRecallRejectsBlankQuery(t *testing.T) {
	svc, _ := newMemoryService(t, &fakeMemory{})
	_, err := svc.Recall(ctx, "   ", "", nil, 0)
	var bad *service.BadRequestError
	if !errors.As(err, &bad) {
		t.Fatalf("blank query: err = %v, want *BadRequestError", err)
	}
}

func TestRecallNeedsMemory(t *testing.T) {
	svc, _ := newService(t)
	_, err := svc.Recall(ctx, "login slow", "", nil, 0)
	var bad *service.BadRequestError
	if !errors.As(err, &bad) {
		t.Fatalf("no memory: err = %v, want *BadRequestError", err)
	}
}

func TestRecallDropsIDsMissingFromStore(t *testing.T) {
	m := &fakeMemory{}
	svc, _ := newMemoryService(t, m)
	ev1 := record(t, svc, problemDoc("k1"))
	ev2 := record(t, svc, problemDoc("k2"))
	m.hits = []memory.Hit{{EventID: ev1.ID, Score: 0.9}, {EventID: "evt_gone", Score: 0.8}, {EventID: ev2.ID, Score: 0.5}}

	got, err := svc.Recall(ctx, "login slow", "", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != ev1.ID || got[1].ID != ev2.ID {
		t.Fatalf("recalled = %v, want %s then %s", ids(got), ev1.ID, ev2.ID)
	}
}

func TestRecallKeepsScoreAndRankOrder(t *testing.T) {
	m := &fakeMemory{}
	svc, _ := newMemoryService(t, m)
	ev1 := record(t, svc, problemDoc("k1"))
	ev2 := record(t, svc, problemDoc("k2"))
	m.hits = []memory.Hit{{EventID: ev2.ID, Score: 0.7}, {EventID: ev1.ID, Score: 0.9}}

	got, err := svc.Recall(ctx, "login slow", "", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != ev2.ID || got[0].Score != 0.7 || got[1].ID != ev1.ID || got[1].Score != 0.9 {
		t.Fatalf("recalled = %+v, want ev2 0.7 then ev1 0.9", got)
	}
}

func TestRecallUnknownSystemIsEmpty(t *testing.T) {
	m := &fakeMemory{}
	svc, _ := newMemoryService(t, m)
	got, err := svc.Recall(ctx, "login slow", "nope", nil, 0)
	if err != nil {
		t.Fatalf("unknown system: %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Fatalf("recalled = %v, want an empty non-nil slice", got)
	}
	if m.filter.System != "nope" {
		t.Fatalf("system filter = %q, want nope", m.filter.System)
	}
}

func TestRecallLimitClamped(t *testing.T) {
	m := &fakeMemory{}
	svc, _ := newMemoryService(t, m)
	if _, err := svc.Recall(ctx, "q", "", nil, 0); err != nil {
		t.Fatal(err)
	}
	if m.filter.Limit != 5 {
		t.Fatalf("limit 0 became %d, want 5", m.filter.Limit)
	}
	if _, err := svc.Recall(ctx, "q", "", nil, 500); err != nil {
		t.Fatal(err)
	}
	if m.filter.Limit != 100 {
		t.Fatalf("limit 500 became %d, want 100", m.filter.Limit)
	}
}

func TestReindexCountsEvents(t *testing.T) {
	m := &fakeMemory{}
	svc, _ := newMemoryService(t, m)
	record(t, svc, problemDoc("k1"))
	record(t, svc, problemDoc("k2"))
	record(t, svc, problemDoc("k3"))

	n, err := svc.Reindex(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 || len(m.reindexed) != 3 {
		t.Fatalf("Reindex = %d, memory got %d; want 3 and 3", n, len(m.reindexed))
	}
}

func TestReindexReportsProgress(t *testing.T) {
	m := &fakeMemory{}
	svc, _ := newMemoryService(t, m)
	record(t, svc, problemDoc("k1"))
	record(t, svc, problemDoc("k2"))

	var seen []int
	if _, err := svc.Reindex(ctx, func(n int, _ event.Event) error { seen = append(seen, n); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 || seen[0] != 1 || seen[1] != 2 {
		t.Fatalf("progress counts = %v, want [1 2]", seen)
	}
}

func ids(evs []service.Recalled) []string {
	out := make([]string, len(evs))
	for i, e := range evs {
		out[i] = e.ID
	}
	return out
}
