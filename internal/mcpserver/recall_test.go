package mcpserver_test

import (
	"context"
	"slices"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/regeda/techlog/internal/event"
	"github.com/regeda/techlog/internal/mcpserver"
	"github.com/regeda/techlog/internal/memory"
	"github.com/regeda/techlog/internal/service"
	"github.com/regeda/techlog/internal/store/sqlite"
	"github.com/regeda/techlog/internal/testutil"
)

// fakeRecallMemory answers every recall with fixed hits.
type fakeRecallMemory struct{ hits []memory.Hit }

func (f *fakeRecallMemory) Index(context.Context, event.Event) error { return nil }

func (f *fakeRecallMemory) Recall(context.Context, string, memory.Filter) ([]memory.Hit, error) {
	return f.hits, nil
}

func (f *fakeRecallMemory) Reindex(context.Context, func(yield func(event.Event) bool)) error {
	return nil
}

// connectService serves svc over an in-memory MCP transport and returns the
// client side.
func connectService(t *testing.T, svc *service.Service) *mcp.ClientSession {
	t.Helper()
	srv := mcpserver.New(svc)
	clientT, serverT := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, serverT, nil)
	if err != nil {
		t.Fatal(err)
	}
	testutil.CloseOnCleanup(t, ss)
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatal(err)
	}
	testutil.CloseOnCleanup(t, cs)
	return cs
}

func newServiceWith(t *testing.T, opts ...service.Option) *service.Service {
	t.Helper()
	st, err := sqlite.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	testutil.CloseOnCleanup(t, st)
	svc, err := service.New(st, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func toolNames(t *testing.T, cs *mcp.ClientSession) []string {
	t.Helper()
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	return names
}

func TestRecallToolListedWhenMemoryOn(t *testing.T) {
	svc := newServiceWith(t, service.WithMemory(&fakeRecallMemory{}))
	names := toolNames(t, connectService(t, svc))
	if !slices.Contains(names, "techlog_recall_events") {
		t.Fatalf("tools = %v, want techlog_recall_events", names)
	}
	if len(names) != 6 {
		t.Fatalf("tools = %v, want six with the memory on", names)
	}
}

func TestRecallToolAbsentWhenMemoryOff(t *testing.T) {
	svc := newServiceWith(t)
	names := toolNames(t, connectService(t, svc))
	if slices.Contains(names, "techlog_recall_events") {
		t.Fatalf("tools = %v, techlog_recall_events must be absent with the memory off", names)
	}
	if len(names) != 5 {
		t.Fatalf("tools = %v, want the five existing tools", names)
	}
}

func TestRecallToolReturnsScores(t *testing.T) {
	m := &fakeRecallMemory{}
	svc := newServiceWith(t, service.WithMemory(m))
	ev, err := svc.Record(ctx, testutil.Doc("alpha", "problem.reported", "login is slow"), service.MethodAgent)
	if err != nil {
		t.Fatal(err)
	}
	m.hits = []memory.Hit{{EventID: ev.ID, Score: 0.82}}

	cs := connectService(t, svc)
	res := call(t, cs, "techlog_recall_events", map[string]any{"query": "authentication latency"})
	if res.IsError {
		t.Fatalf("recall failed: %s", text(res))
	}
	var out struct {
		Events []struct {
			ID    string  `json:"id"`
			Score float32 `json:"score"`
		} `json:"events"`
		Count int `json:"count"`
	}
	structured(t, res, &out)
	if out.Count != 1 || len(out.Events) != 1 || out.Events[0].ID != ev.ID || out.Events[0].Score != 0.82 {
		t.Fatalf("structured = %+v, want one event %s with score 0.82", out, ev.ID)
	}
}
