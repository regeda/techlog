package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/regeda/techlog/internal/service"
	"github.com/regeda/techlog/internal/store/sqlite"
	"github.com/spf13/cobra"
)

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
	t.Cleanup(func() { _ = st.Close() })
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
