// Package service holds Techlog's use cases. The HTTP API, the MCP server and
// the web UI call only this package, never a store directly.
package service

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/regeda/techlog/internal/event"
	"github.com/regeda/techlog/internal/memory"
	"github.com/regeda/techlog/internal/store"
)

// Provenance methods applied when a submission does not state one.
const (
	MethodHuman = "human_entered"   // events submitted through the HTTP API
	MethodAgent = "agent_submitted" // events submitted through MCP
)

const maxIDAttempts = 5

// DefaultClockSkew is how far ahead of the server clock an event time may be.
const DefaultClockSkew = 5 * time.Second

type Service struct {
	store     store.Store
	entropy   io.Reader
	validator *event.Validator
	now       func() time.Time
	memory    Memory // nil when search by meaning is off
	skew      time.Duration
}

// memoryTimeout bounds the embedding and upsert that follow a record.
const memoryTimeout = 5 * time.Second

// Memory finds events by meaning. The memory package implements it.
type Memory interface {
	Index(ctx context.Context, ev event.Event) error
	Recall(ctx context.Context, query string, f memory.Filter) ([]memory.Hit, error)
	Reindex(ctx context.Context, events func(yield func(event.Event) bool)) error
}

type Option func(*Service)

// WithMemory turns on search by meaning. Recording indexes each new event after
// it is stored; a failure there is logged, never returned.
func WithMemory(m Memory) Option { return func(s *Service) { s.memory = m } }

// HasMemory reports whether search by meaning is on.
func (s *Service) HasMemory() bool { return s.memory != nil }

// WithClock replaces time.Now, for tests.
func WithClock(now func() time.Time) Option { return func(s *Service) { s.now = now } }

// WithClockSkew sets how far ahead of the clock an event time may be. Zero
// allows none; a negative value makes New fail.
func WithClockSkew(d time.Duration) Option { return func(s *Service) { s.skew = d } }

func New(st store.Store, opts ...Option) (*Service, error) {
	v, err := event.NewValidator()
	if err != nil {
		return nil, err
	}
	s := &Service{store: st, validator: v, now: time.Now, skew: DefaultClockSkew, entropy: rand.Reader}
	for _, o := range opts {
		o(s)
	}
	if s.skew < 0 {
		return nil, fmt.Errorf("clock skew must not be negative, got %s", s.skew)
	}
	return s, nil
}

// Record stores a new event. doc is the event without an id (a supplied id is
// ignored). method is the provenance method to use when doc has none. The
// event is validated against the JSON Schema, then link targets are checked; a
// second event with the same actor and idempotency_key is rejected with a
// *DuplicateError.
func (s *Service) Record(ctx context.Context, doc map[string]any, method string) (event.Event, error) {
	doc, err := event.Normalize(doc)
	if err != nil {
		return event.Event{}, &BadRequestError{Msg: "event is not valid JSON: " + err.Error()}
	}
	now := s.now()
	stamped := isBlank(doc["time"])
	applyDefaults(doc, method, now)
	id, err := event.NewID(now, s.entropy)
	if err != nil {
		return event.Event{}, err
	}
	doc["id"] = id

	ev, err := s.prepare(ctx, doc, now, stamped)
	if err != nil {
		return event.Event{}, err
	}
	if err := s.insert(ctx, &ev); err != nil {
		return event.Event{}, err
	}
	stored, err := s.store.Get(ctx, ev.ID)
	if err != nil {
		return event.Event{}, err
	}
	s.indexMemory(ctx, stored)
	return stored, nil
}

// indexMemory adds ev to the memory when it is on. The record has already
// succeeded, so a failure is only logged.
func (s *Service) indexMemory(ctx context.Context, ev event.Event) {
	if s.memory == nil {
		return
	}
	ictx, cancel := context.WithTimeout(ctx, memoryTimeout)
	defer cancel()
	if err := s.memory.Index(ictx, ev); err != nil {
		slog.Warn("memory index", "event", ev.ID, "error", err)
	}
}

// insert stores ev. When the id is taken it picks a fresh one, and a repeated
// idempotency key becomes a *DuplicateError.
func (s *Service) insert(ctx context.Context, ev *event.Event) error {
	var err error
	for attempt := 0; ; attempt++ {
		err = s.store.Insert(ctx, *ev)
		if !errors.Is(err, store.ErrConflict) || attempt == maxIDAttempts-1 {
			break
		}
		newID, idErr := event.NewID(s.now(), s.entropy)
		if idErr != nil {
			return idErr
		}
		ev.ID = newID
	}
	var dup *store.DuplicateError
	if errors.As(err, &dup) {
		return &DuplicateError{Key: ev.IdempotencyKey, ActorID: ev.Actor.ID, ExistingID: dup.ExistingID}
	}
	return err
}

// applyDefaults fills what the caller may omit. It never invents a basis for a
// caused_by link: that must be stated.
func applyDefaults(doc map[string]any, method string, now time.Time) {
	delete(doc, "id")
	setIfBlank(doc, "schema_version", event.SchemaVersion)
	setIfBlank(doc, "time", now.UTC().Format(time.RFC3339))
	if doc["provenance"] == nil {
		doc["provenance"] = map[string]any{}
	}
	if prov, ok := doc["provenance"].(map[string]any); ok {
		defaultProvenance(prov, doc, method)
	}
	defaultLinkBasis(doc)
}

func setIfBlank(m map[string]any, key string, value any) {
	if isBlank(m[key]) {
		m[key] = value
	}
}

// defaultProvenance fills the method and, when the actor has an id, the recorder.
func defaultProvenance(prov, doc map[string]any, method string) {
	setIfBlank(prov, "method", method)
	if !isBlank(prov["recorded_by"]) {
		return
	}
	if actor, ok := doc["actor"].(map[string]any); ok {
		if id, ok := actor["id"].(string); ok && id != "" {
			prov["recorded_by"] = id
		}
	}
}

// defaultLinkBasis marks links without a basis as confirmed, except caused_by.
func defaultLinkBasis(doc map[string]any) {
	links, ok := doc["links"].([]any)
	if !ok {
		return
	}
	for _, raw := range links {
		if l, ok := raw.(map[string]any); ok && isBlank(l["basis"]) && l["rel"] != "caused_by" {
			l["basis"] = "confirmed"
		}
	}
}

func isBlank(v any) bool {
	if v == nil {
		return true
	}
	s, ok := v.(string)
	return ok && s == ""
}

// prepare validates doc (which already has an id) and decodes it. It reports
// schema problems and unresolvable link targets together.
func (s *Service) prepare(ctx context.Context, doc map[string]any, now time.Time, stamped bool) (event.Event, error) {
	ev, err := s.decode(doc)
	if err != nil {
		return event.Event{}, err
	}
	var problems []event.Problem
	evTime, evErr := ev.ParsedTime()
	if evErr != nil {
		problems = append(problems, event.Problem{Path: "/time", Message: evErr.Error()})
	} else {
		if !stamped && evTime.After(now.Add(s.skew)) {
			problems = append(problems, event.Problem{
				Path:    "/time",
				Message: fmt.Sprintf("time %s is in the future, beyond the allowed clock skew of %s", ev.Time, s.skew),
			})
		}
		ev.Time = evTime.UTC().Format(time.RFC3339Nano)
	}
	scan, err := s.scanLinks(ctx, ev, evTime, evErr, stamped)
	if err != nil {
		return event.Event{}, err
	}
	problems = append(problems, scan.problems...)
	if stamped && evErr == nil {
		problems = append(problems, s.stampTime(&ev, scan, evTime, now)...)
	}
	if len(problems) > 0 {
		return event.Event{}, &InvalidError{Problems: problems}
	}
	return ev, nil
}

// decode validates doc against the schema and decodes it into an event.
func (s *Service) decode(doc map[string]any) (event.Event, error) {
	if err := s.validator.Validate(doc); err != nil {
		var ve *event.ValidationError
		if errors.As(err, &ve) {
			return event.Event{}, &InvalidError{Problems: ve.Problems}
		}
		return event.Event{}, err
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return event.Event{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var ev event.Event
	if err := dec.Decode(&ev); err != nil {
		return event.Event{}, fmt.Errorf("decode validated event: %w", err)
	}
	return ev, nil
}

// linkScan is what a pass over an event's links found.
type linkScan struct {
	latest    time.Time // the latest time among the link targets
	problems  []event.Problem
	latestIdx int // the link holding the latest time, or -1
}

// scanLinks looks up each link target. It reports the ones that do not exist
// and, for an event that carries its own time, the ones dated after it.
func (s *Service) scanLinks(ctx context.Context, ev event.Event, evTime time.Time, evErr error, stamped bool) (linkScan, error) {
	scan := linkScan{latestIdx: -1}
	for i, l := range ev.Links {
		target, err := s.store.Get(ctx, l.Target)
		if errors.Is(err, store.ErrNotFound) {
			scan.problems = append(scan.problems, event.Problem{
				Path:    fmt.Sprintf("/links/%d/target", i),
				Message: fmt.Sprintf("event %s does not exist", l.Target),
			})
			continue
		}
		if err != nil {
			return linkScan{}, err
		}
		targetTime, terr := target.ParsedTime()
		if terr != nil || evErr != nil {
			continue
		}
		if targetTime.After(scan.latest) {
			scan.latest, scan.latestIdx = targetTime, i
		}
		if !stamped && evTime.Before(targetTime) {
			scan.problems = append(scan.problems, event.Problem{
				Path:    fmt.Sprintf("/links/%d", i),
				Message: fmt.Sprintf("time %s is earlier than %s, the time of linked event %s", ev.Time, target.Time, l.Target),
			})
		}
	}
	return scan, nil
}

// stampTime moves a server-stamped event after its latest link target. A
// stamp is never pushed past the clock plus the skew: when the target is out
// of range the event cannot follow it, and the result is a problem.
func (s *Service) stampTime(ev *event.Event, scan linkScan, evTime, now time.Time) []event.Problem {
	switch {
	case scan.latest.After(now.Add(s.skew)):
		return []event.Problem{{
			Path:    fmt.Sprintf("/links/%d", scan.latestIdx),
			Message: fmt.Sprintf("linked event %s is dated %s, too far ahead of the clock for a server-stamped time", ev.Links[scan.latestIdx].Target, scan.latest.UTC().Format(time.RFC3339Nano)),
		}}
	case scan.latest.After(evTime):
		ev.Time = scan.latest.UTC().Format(time.RFC3339Nano)
	}
	return nil
}

// LinkInput describes a link to add between two existing events.
type LinkInput struct {
	Source    string `json:"source"`
	Target    string `json:"target"`
	Rel       string `json:"rel"`
	Basis     string `json:"basis,omitempty"`
	Rationale string `json:"rationale,omitempty"`
}

// Link adds a link. Basis defaults to "confirmed" except for caused_by, where
// it must be stated. An identical link added twice is a no-op.
func (s *Service) Link(ctx context.Context, in LinkInput) (event.Link, error) {
	if in.Basis == "" && in.Rel != "caused_by" {
		in.Basis = "confirmed"
	}
	problems, err := s.linkProblems(in)
	if err != nil {
		return event.Link{}, err
	}
	if len(problems) == 0 {
		if problems, err = s.missingEnds(ctx, in); err != nil {
			return event.Link{}, err
		}
	}
	if len(problems) > 0 {
		return event.Link{}, &InvalidError{Problems: problems}
	}
	l := event.Link{Source: in.Source, Target: in.Target, Rel: in.Rel, Basis: in.Basis, Rationale: in.Rationale}
	if err := s.store.AddLink(ctx, l); err != nil {
		return event.Link{}, err
	}
	return l, nil
}

// linkProblems lists what is wrong with in without looking anything up.
func (s *Service) linkProblems(in LinkInput) ([]event.Problem, error) {
	doc := map[string]any{"rel": in.Rel, "target": in.Target}
	if in.Basis != "" {
		doc["basis"] = in.Basis
	}
	var problems []event.Problem
	if err := s.validator.ValidateLink(doc); err != nil {
		var ve *event.ValidationError
		if !errors.As(err, &ve) {
			return nil, err
		}
		problems = append(problems, ve.Problems...)
	}
	switch in.Source {
	case "":
		problems = append(problems, event.Problem{Path: "/source", Message: "source is required"})
	case in.Target:
		problems = append(problems, event.Problem{Path: "/target", Message: "an event cannot link to itself"})
	}
	return problems, nil
}

// missingEnds reports the ends of the link that are not recorded events.
func (s *Service) missingEnds(ctx context.Context, in LinkInput) ([]event.Problem, error) {
	var problems []event.Problem
	for _, end := range []struct{ path, id string }{{"/source", in.Source}, {"/target", in.Target}} {
		_, err := s.store.Get(ctx, end.id)
		if errors.Is(err, store.ErrNotFound) {
			problems = append(problems, event.Problem{Path: end.path, Message: fmt.Sprintf("event %s does not exist", end.id)})
		} else if err != nil {
			return nil, err
		}
	}
	return problems, nil
}

// Detail is an event with the links on either side of it.
type Detail struct {
	Event    event.Event  `json:"event"`
	Outgoing []event.Link `json:"outgoing"`
	Incoming []event.Link `json:"incoming"`
}

// Get returns one event and its links. A missing event is store.ErrNotFound.
func (s *Service) Get(ctx context.Context, id string) (Detail, error) {
	ev, err := s.store.Get(ctx, id)
	if err != nil {
		return Detail{}, err
	}
	links, err := s.store.Links(ctx, id)
	if err != nil {
		return Detail{}, err
	}
	d := Detail{Event: ev, Outgoing: []event.Link{}, Incoming: []event.Link{}}
	for _, l := range links {
		if l.Source == id {
			d.Outgoing = append(d.Outgoing, l)
		}
		if l.Target == id {
			d.Incoming = append(d.Incoming, l)
		}
	}
	return d, nil
}

// Import stores events that already carry ids (used to load the seed story). It
// validates them like Record but keeps their ids, and skips ids and idempotency keys that exist.
// Documents must be ordered so every link target comes before its source.
func (s *Service) Import(ctx context.Context, docs []map[string]any) (inserted, skipped int, err error) {
	for _, raw := range docs {
		doc, err := event.Normalize(raw)
		if err != nil {
			return inserted, skipped, &BadRequestError{Msg: "event is not valid JSON: " + err.Error()}
		}
		ev, err := s.prepare(ctx, doc, s.now(), false)
		if err != nil {
			return inserted, skipped, err
		}
		switch err := s.store.Insert(ctx, ev); {
		case errors.Is(err, store.ErrConflict), errors.Is(err, store.ErrDuplicate):
			skipped++
		case err != nil:
			return inserted, skipped, err
		default:
			inserted++
		}
	}
	return inserted, skipped, nil
}
