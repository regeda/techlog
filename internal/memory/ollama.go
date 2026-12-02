// Package memory finds Techlog events by meaning: it embeds event summaries with
// Ollama and keeps the vectors in Qdrant. SQLite stays the source of truth.
package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// OllamaClient embeds text with a model served by Ollama's HTTP API.
type OllamaClient struct {
	http    *http.Client
	baseURL string
	model   string
}

// NewOllamaClient returns a client for the Ollama server at baseURL. It makes
// no network call.
func NewOllamaClient(baseURL, model string) *OllamaClient {
	return &OllamaClient{baseURL: strings.TrimRight(baseURL, "/"), model: model, http: &http.Client{}}
}

// Embed returns the embedding of prefix+text. The prefix is the task prefix
// the model expects, for example "search_query: ".
func (c *OllamaClient) Embed(ctx context.Context, prefix, text string) (vec []float32, err error) {
	body, err := json.Marshal(map[string]string{"model": c.model, "input": prefix + text})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/embed", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("ollama embed: %w", err)
	}
	defer func() { err = errors.Join(err, resp.Body.Close()) }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ollama embed: HTTP %d", resp.StatusCode)
	}
	var out struct {
		Embeddings [][]float32 `json:"embeddings"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("ollama embed: decode reply: %w", err)
	}
	if len(out.Embeddings) == 0 {
		return nil, errors.New("ollama embed: reply has no embeddings")
	}
	return out.Embeddings[0], nil
}

// Ping reports whether the Ollama server answers.
func (c *OllamaClient) Ping(ctx context.Context) (err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/version", nil)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("ollama ping: %w", err)
	}
	defer func() { err = errors.Join(err, resp.Body.Close()) }()
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		return fmt.Errorf("ollama ping: read reply: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("ollama ping: HTTP %d", resp.StatusCode)
	}
	return nil
}
