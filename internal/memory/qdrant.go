package memory

import (
	"context"
	"fmt"
	"net"
	"strconv"

	"github.com/qdrant/go-client/qdrant"
)

// Hit is one nearest event: its id and its cosine similarity to the query.
type Hit struct {
	EventID string
	Score   float32
}

// qdrantStore keeps one vector per event in a Qdrant collection over gRPC.
type qdrantStore struct {
	client     *qdrant.Client
	collection string
}

// newQdrantStore connects to the gRPC address addr ("host:port"). It makes no
// request until the first call.
func newQdrantStore(addr, collection string) (*qdrantStore, error) {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("qdrant address %q: %w", addr, err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return nil, fmt.Errorf("qdrant address %q: bad port: %w", addr, err)
	}
	// The compatibility check dials the server at construction; skip it so New
	// makes no network call. A wrong server version fails on first use instead.
	c, err := qdrant.NewClient(&qdrant.Config{Host: host, Port: port, SkipCompatibilityCheck: true})
	if err != nil {
		return nil, fmt.Errorf("qdrant connect: %w", err)
	}
	return &qdrantStore{client: c, collection: collection}, nil
}

func (q *qdrantStore) close() error { return q.client.Close() }

func (q *qdrantStore) ping(ctx context.Context) error {
	_, err := q.client.HealthCheck(ctx)
	if err != nil {
		return fmt.Errorf("qdrant health: %w", err)
	}
	return nil
}

// ensure creates the collection when it is missing, with cosine distance and a
// keyword index on system. An existing collection of another size is an error:
// the vectors would not fit.
func (q *qdrantStore) ensure(ctx context.Context, size uint64) error {
	exists, err := q.client.CollectionExists(ctx, q.collection)
	if err != nil {
		return fmt.Errorf("qdrant collection check: %w", err)
	}
	if exists {
		return q.checkSize(ctx, size)
	}
	err = q.client.CreateCollection(ctx, &qdrant.CreateCollection{
		CollectionName: q.collection,
		VectorsConfig: qdrant.NewVectorsConfig(&qdrant.VectorParams{
			Size: size, Distance: qdrant.Distance_Cosine,
		}),
	})
	if err != nil {
		return fmt.Errorf("qdrant create collection: %w", err)
	}
	_, err = q.client.CreateFieldIndex(ctx, &qdrant.CreateFieldIndexCollection{
		CollectionName: q.collection,
		FieldName:      "system",
		FieldType:      qdrant.PtrOf(qdrant.FieldType_FieldTypeKeyword),
		Wait:           qdrant.PtrOf(true),
	})
	if err != nil {
		return fmt.Errorf("qdrant index on system: %w", err)
	}
	return nil
}

func (q *qdrantStore) checkSize(ctx context.Context, size uint64) error {
	info, err := q.client.GetCollectionInfo(ctx, q.collection)
	if err != nil {
		return fmt.Errorf("qdrant collection info: %w", err)
	}
	got := info.GetConfig().GetParams().GetVectorsConfig().GetParams().GetSize()
	if got != size {
		return fmt.Errorf("collection %s holds vectors of size %d, the model gives %d: run techlog reindex",
			q.collection, got, size)
	}
	return nil
}

// recreate drops the collection, if present, and creates it again.
func (q *qdrantStore) recreate(ctx context.Context, size uint64) error {
	exists, err := q.client.CollectionExists(ctx, q.collection)
	if err != nil {
		return fmt.Errorf("qdrant collection check: %w", err)
	}
	if exists {
		if err := q.client.DeleteCollection(ctx, q.collection); err != nil {
			return fmt.Errorf("qdrant delete collection: %w", err)
		}
	}
	return q.ensure(ctx, size)
}

// upsert stores the vector under pointID, and waits until it is searchable.
func (q *qdrantStore) upsert(ctx context.Context, pointID string, vec []float32, payload map[string]any) error {
	vals, err := qdrant.TryValueMap(payload)
	if err != nil {
		return fmt.Errorf("qdrant payload: %w", err)
	}
	_, err = q.client.Upsert(ctx, &qdrant.UpsertPoints{
		CollectionName: q.collection,
		Wait:           qdrant.PtrOf(true),
		Points: []*qdrant.PointStruct{{
			Id:      qdrant.NewIDUUID(pointID),
			Vectors: qdrant.NewVectorsDense(vec),
			Payload: vals,
		}},
	})
	if err != nil {
		return fmt.Errorf("qdrant upsert: %w", err)
	}
	return nil
}

// search returns up to limit nearest points, filtered on system and type when
// given. Each hit carries the event_id from its payload.
func (q *qdrantStore) search(ctx context.Context, vec []float32, system string, types []string, limit uint64) ([]Hit, error) {
	pts, err := q.client.Query(ctx, &qdrant.QueryPoints{
		CollectionName: q.collection,
		Query:          qdrant.NewQueryDense(vec),
		Filter:         filterFor(system, types),
		Limit:          qdrant.PtrOf(limit),
		WithPayload:    qdrant.NewWithPayload(true),
	})
	if err != nil {
		return nil, fmt.Errorf("qdrant search: %w", err)
	}
	hits := make([]Hit, 0, len(pts))
	for _, p := range pts {
		hits = append(hits, Hit{EventID: p.GetPayload()["event_id"].GetStringValue(), Score: p.GetScore()})
	}
	return hits, nil
}

// filterFor returns the conditions for a system and a set of types, or nil when
// neither is given.
func filterFor(system string, types []string) *qdrant.Filter {
	var must []*qdrant.Condition
	if system != "" {
		must = append(must, qdrant.NewMatchKeyword("system", system))
	}
	if len(types) > 0 {
		must = append(must, qdrant.NewMatchKeywords("type", types...))
	}
	if len(must) == 0 {
		return nil
	}
	return &qdrant.Filter{Must: must}
}
