package memory

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// reply writes body as a handler's answer; a failed write fails the test.
func reply(t *testing.T, w http.ResponseWriter, body string) {
	t.Helper()
	if _, err := io.WriteString(w, body); err != nil {
		t.Errorf("write reply: %v", err)
	}
}

func newOllamaTestServer(t *testing.T, h http.HandlerFunc) *OllamaClient {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return NewOllamaClient(srv.URL, "nomic-embed-text")
}

func TestEmbedReturnsVector(t *testing.T) {
	c := newOllamaTestServer(t, func(w http.ResponseWriter, _ *http.Request) {
		reply(t, w, `{"embeddings":[[0.1,0.2]]}`)
	})
	got, err := c.Embed(context.Background(), "", "hello")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != 0.1 || got[1] != 0.2 {
		t.Fatalf("Embed = %v, want [0.1 0.2]", got)
	}
}

func TestEmbedSendsPrefix(t *testing.T) {
	var input string
	c := newOllamaTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
			Input string `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if body.Model != "nomic-embed-text" {
			t.Errorf("model = %q", body.Model)
		}
		input = body.Input
		reply(t, w, `{"embeddings":[[1]]}`)
	})
	if _, err := c.Embed(context.Background(), "search_query: ", "hello"); err != nil {
		t.Fatal(err)
	}
	if input != "search_query: hello" {
		t.Fatalf("input = %q, want %q", input, "search_query: hello")
	}
}

func TestEmbedNon200IsError(t *testing.T) {
	c := newOllamaTestServer(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	})
	if _, err := c.Embed(context.Background(), "", "hello"); err == nil {
		t.Fatal("want error on HTTP 500")
	}
}

func TestEmbedEmptyListIsError(t *testing.T) {
	c := newOllamaTestServer(t, func(w http.ResponseWriter, _ *http.Request) {
		reply(t, w, `{"embeddings":[]}`)
	})
	if _, err := c.Embed(context.Background(), "", "hello"); err == nil {
		t.Fatal("want error on empty embeddings")
	}
}

func TestEmbedHonoursTimeout(t *testing.T) {
	c := newOllamaTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := c.Embed(ctx, "", "hello"); err == nil {
		t.Fatal("want error when the context deadline passes")
	}
}

func TestPingHitsVersionEndpoint(t *testing.T) {
	c := newOllamaTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/version" {
			http.NotFound(w, r)
			return
		}
		reply(t, w, `{"version":"0.5.0"}`)
	})
	if err := c.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
}
