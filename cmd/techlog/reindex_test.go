package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/regeda/techlog/internal/memory"
	"github.com/regeda/techlog/internal/service"
	"github.com/regeda/techlog/internal/store/sqlite"
	"github.com/spf13/cobra"
)

// An Ollama that never answers must not hold serve before it listens.
func TestReportMemoryDoesNotBlock(t *testing.T) {
	hang := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	}))
	t.Cleanup(hang.Close)
	mem, err := memory.New(memory.Config{QdrantAddr: "localhost:6334", OllamaURL: hang.URL})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := mem.Close(); err != nil {
			t.Errorf("close memory: %v", err)
		}
	})

	start := time.Now()
	reportMemory(context.Background(), mem, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("reportMemory took %s with Ollama hanging, want under 5s", took)
	}
}

func TestMemoryFlagsDefaults(t *testing.T) {
	cmd := &cobra.Command{}
	mf := addMemoryFlags(cmd)
	if err := cmd.ParseFlags(nil); err != nil {
		t.Fatal(err)
	}
	if mf.qdrant != "" || mf.collection != "techlog_events" || mf.ollama != "http://localhost:11434" || mf.model != "nomic-embed-text" {
		t.Fatalf("defaults = %+v", *mf)
	}
}

func TestMemoryOffWithoutQdrant(t *testing.T) {
	cmd := &cobra.Command{}
	mf := addMemoryFlags(cmd)
	if err := cmd.ParseFlags(nil); err != nil {
		t.Fatal(err)
	}
	mem, err := mf.open()
	if err != nil || mem != nil {
		t.Fatalf("open with no --qdrant = %v, %v; want nil, nil", mem, err)
	}
}

func TestServeWithoutQdrantHasNoRecallTool(t *testing.T) {
	st, err := sqlite.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	svc, err := service.New(st, serviceOptions(service.DefaultClockSkew, nil)...)
	if err != nil {
		t.Fatal(err)
	}
	if svc.HasMemory() {
		t.Fatal("HasMemory true without --qdrant")
	}
}

func TestReindexRequiresQdrant(t *testing.T) {
	db := filepath.Join(t.TempDir(), "x.db")
	var out strings.Builder
	err := run(context.Background(), []string{"reindex", "--db", db}, &out)
	if err == nil || !strings.Contains(err.Error(), "--qdrant") {
		t.Fatalf("reindex without --qdrant: err = %v, want a message naming --qdrant", err)
	}
}
