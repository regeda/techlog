package service

import (
	"context"
	"errors"
	"strings"

	"github.com/regeda/techlog/internal/event"
	"github.com/regeda/techlog/internal/memory"
	"github.com/regeda/techlog/internal/store"
)

// reindexPage is how many events Reindex reads from the store at a time.
const reindexPage = 100

// Recalled is an event found by meaning, with its similarity to the query.
type Recalled struct {
	event.Event
	Score float32 `json:"score"`
}

// MemoryError is a search-by-meaning failure, such as an unreachable Ollama or
// a collection of another vector size. Its message is safe to show to a caller.
type MemoryError struct{ Err error }

func (e *MemoryError) Error() string { return "search by meaning failed: " + e.Err.Error() }

func (e *MemoryError) Unwrap() error { return e.Err }

// Recall returns the events nearest to query, best first, with their scores.
// Hits whose event is no longer in the store are dropped. system and types
// narrow the search; limit defaults to 5 and is capped at 100.
func (s *Service) Recall(ctx context.Context, query, system string, types []string, limit int) ([]Recalled, error) {
	if strings.TrimSpace(query) == "" {
		return nil, &BadRequestError{Msg: "query is required"}
	}
	if s.memory == nil {
		return nil, &BadRequestError{Msg: "search by meaning is not configured"}
	}
	hits, err := s.memory.Recall(ctx, query, memory.Filter{System: system, Types: types, Limit: memory.ClampLimit(limit)})
	if err != nil {
		return nil, &MemoryError{Err: err}
	}
	out := make([]Recalled, 0, len(hits))
	for _, h := range hits {
		ev, err := s.store.Get(ctx, h.EventID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, Recalled{Event: ev, Score: h.Score})
	}
	return out, nil
}

// Reindex rebuilds the memory from every event in the store and returns how
// many events it indexed. progress, when not nil, is called with the running
// count and each event just before it is indexed.
func (s *Service) Reindex(ctx context.Context, progress func(n int, ev event.Event)) (int, error) {
	if s.memory == nil {
		return 0, &BadRequestError{Msg: "search by meaning is not configured"}
	}
	var count int
	var pageErr error
	if err := s.memory.Reindex(ctx, s.eachEvent(ctx, &count, &pageErr, progress)); err != nil {
		return 0, err
	}
	if pageErr != nil {
		return 0, pageErr
	}
	return count, nil
}

// eachEvent returns a sequence of every stored event, oldest first, read a page at
// a time. It counts the events it yields, reports each to progress, and keeps the
// first read error in pageErr.
func (s *Service) eachEvent(ctx context.Context, count *int, pageErr *error, progress func(int, event.Event)) func(yield func(event.Event) bool) {
	return func(yield func(event.Event) bool) {
		for offset := 0; ; {
			page, err := s.store.Search(ctx, store.Filter{Limit: reindexPage, Offset: offset, Ascending: true})
			if err != nil {
				*pageErr = err
				return
			}
			for _, ev := range page {
				*count++
				if progress != nil {
					progress(*count, ev)
				}
				if !yield(ev) {
					return
				}
			}
			if len(page) < reindexPage {
				return
			}
			offset += len(page)
		}
	}
}
