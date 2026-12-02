//go:build integration

package memory

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// Integration tests need a running Qdrant (make memory-up). An unreachable
// server fails the test; it does not skip.

const testAddr = "localhost:6334"

func newTestStore(t *testing.T) *qdrantStore {
	t.Helper()
	name := fmt.Sprintf("techlog_events_test_%d", time.Now().UnixNano())
	q, err := newQdrantStore(testAddr, name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		if err := q.client.DeleteCollection(ctx, name); err != nil {
			t.Errorf("drop %s: %v", name, err)
		}
		if err := q.close(); err != nil {
			t.Errorf("close qdrant: %v", err)
		}
	})
	return q
}

func TestEnsureCreatesCollection(t *testing.T) {
	q := newTestStore(t)
	ctx := context.Background()
	if err := q.ensure(ctx, 768); err != nil {
		t.Fatal(err)
	}
	if err := q.ensure(ctx, 768); err != nil {
		t.Fatalf("second ensure should be a no-op: %v", err)
	}
}

func TestEnsureRejectsOtherSize(t *testing.T) {
	q := newTestStore(t)
	ctx := context.Background()
	if err := q.ensure(ctx, 768); err != nil {
		t.Fatal(err)
	}
	err := q.ensure(ctx, 4)
	if err == nil || !strings.Contains(err.Error(), "techlog reindex") {
		t.Fatalf("ensure with another size: err = %v, want a message naming techlog reindex", err)
	}
}

func TestRecreateReplacesCollection(t *testing.T) {
	q := newTestStore(t)
	ctx := context.Background()
	if err := q.ensure(ctx, 2); err != nil {
		t.Fatal(err)
	}
	if err := q.upsert(ctx, "6f1c3f0e-7b1a-4c2e-9d5a-0a1b2c3d4e5f", []float32{1, 0}, map[string]any{"event_id": "evt_1"}); err != nil {
		t.Fatal(err)
	}
	if err := q.recreate(ctx, 2); err != nil {
		t.Fatal(err)
	}
	hits, err := q.search(ctx, []float32{1, 0}, "", nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 0 {
		t.Fatalf("after recreate, hits = %v, want none", hits)
	}
}
