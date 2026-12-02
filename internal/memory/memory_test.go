package memory

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/regeda/techlog/internal/event"
)

// newTestMemory builds a Memory whose Ollama is a counting test server. Qdrant
// is never reached by these tests: they stop before any Qdrant call.
func newTestMemory(t *testing.T) (*Memory, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		reply(t, w, `{"embeddings":[[1,0]]}`)
	}))
	t.Cleanup(srv.Close)
	m, err := New(Config{QdrantAddr: "localhost:6334", OllamaURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Errorf("close memory: %v", err)
		}
	})
	return m, &calls
}

func TestPointIDIsStable(t *testing.T) {
	a, b, c := PointID("evt_1"), PointID("evt_1"), PointID("evt_2")
	if a != b {
		t.Fatalf("PointID not stable: %q != %q", a, b)
	}
	if a == c {
		t.Fatalf("distinct events share a point: %q", a)
	}
	if len(a) != 36 || a[14] != '5' {
		t.Fatalf("PointID %q is not a UUID version 5", a)
	}
}

func TestIndexSkipsEmptySummary(t *testing.T) {
	m, calls := newTestMemory(t)
	err := m.Index(context.Background(), event.Event{ID: "evt_1", Summary: ""})
	if err != nil {
		t.Fatal(err)
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("Ollama received %d requests for an empty summary, want 0", n)
	}
}

func TestRecallRejectsBlankQuery(t *testing.T) {
	m, calls := newTestMemory(t)
	if _, err := m.Recall(context.Background(), "   ", Filter{}); err == nil {
		t.Fatal("blank query: want error")
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("Ollama received %d requests for a blank query, want 0", n)
	}
}

func TestRecallLimitClamped(t *testing.T) {
	cases := []struct{ in, want int }{{0, 5}, {-1, 5}, {7, 7}, {100, 100}, {500, 100}}
	for _, c := range cases {
		if got := ClampLimit(c.in); got != c.want {
			t.Errorf("ClampLimit(%d) = %d, want %d", c.in, got, c.want)
		}
	}
}

// Point ids are stored in Qdrant, so they must not change. These values are
// RFC 4122 version 5 UUIDs of the namespace and each event id.
func TestPointIDMatchesRFC4122Version5(t *testing.T) {
	cases := map[string]string{
		"evt_1":            "cae8bdcb-9abf-5245-b1ed-b42e8d6d6740",
		"evt_2":            "07ce13c6-b7e9-5525-b916-1991235af0a2",
		"evt_MX65ZJ80S8A9": "34445e4d-098b-537d-bb4d-e574d9018a94",
	}
	for id, want := range cases {
		if got := PointID(id); got != want {
			t.Errorf("PointID(%q) = %s, want %s", id, got, want)
		}
	}
}
