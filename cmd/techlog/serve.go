package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/regeda/techlog/internal/api"
	"github.com/regeda/techlog/internal/mcpserver"
	"github.com/regeda/techlog/internal/memory"
	"github.com/regeda/techlog/internal/service"
	"github.com/regeda/techlog/internal/store"
	"github.com/regeda/techlog/internal/ui"
	"github.com/spf13/cobra"
)

// memoryPingTimeout bounds the one check serve makes at startup. Serve listens
// after it, so a silent Ollama must not hold the server.
const memoryPingTimeout = 2 * time.Second

// memoryFlags configure search by meaning. Both serve and reindex take them.
type memoryFlags struct{ qdrant, collection, ollama, model string }

func addMemoryFlags(cmd *cobra.Command) *memoryFlags {
	f := &memoryFlags{}
	cmd.Flags().StringVar(&f.qdrant, "qdrant", "", "Qdrant gRPC address, for example localhost:6334; empty turns search by meaning off")
	cmd.Flags().StringVar(&f.collection, "qdrant-collection", "techlog_events", "Qdrant collection for the event vectors")
	cmd.Flags().StringVar(&f.ollama, "ollama", "http://localhost:11434", "Ollama address, for embeddings")
	cmd.Flags().StringVar(&f.model, "embed-model", "nomic-embed-text", "Ollama embedding model")
	return f
}

// open returns the memory, or nil when --qdrant is empty.
func (f *memoryFlags) open() (*memory.Memory, error) {
	if f.qdrant == "" {
		return nil, nil
	}
	return memory.New(memory.Config{QdrantAddr: f.qdrant, Collection: f.collection, OllamaURL: f.ollama, EmbedModel: f.model})
}

// backends is the store and the optional memory that serve and reindex use.
type backends struct {
	st  store.Store
	mem *memory.Memory // nil when search by meaning is off
}

func openBackends(sf *storeFlags, mf *memoryFlags) (backends, error) {
	st, err := sf.open()
	if err != nil {
		return backends{}, err
	}
	mem, err := mf.open()
	if err != nil {
		return backends{}, errors.Join(err, st.Close())
	}
	return backends{st: st, mem: mem}, nil
}

// close releases the store and, when it is open, the memory.
func (b backends) close() error {
	err := b.st.Close()
	if b.mem != nil {
		err = errors.Join(err, b.mem.Close())
	}
	return err
}

// serviceOptions builds the service for serve and reindex. mem is nil when
// search by meaning is off.
func serviceOptions(skew time.Duration, mem *memory.Memory) []service.Option {
	opts := []service.Option{service.WithClockSkew(skew)}
	if mem != nil {
		opts = append(opts, service.WithMemory(mem))
	}
	return opts
}

// reportMemory checks once whether Ollama and Qdrant answer and logs the result.
// Failure is logged, not fatal: records still succeed without the memory.
func reportMemory(ctx context.Context, mem *memory.Memory, log *slog.Logger) {
	if mem == nil {
		return
	}
	pctx, cancel := context.WithTimeout(ctx, memoryPingTimeout)
	defer cancel()
	if err := mem.Ping(pctx); err != nil {
		log.Warn("search by meaning unreachable; run techlog reindex once it is back", "error", err)
		return
	}
	log.Info("search by meaning on")
}

func serveCmd(out io.Writer) *cobra.Command {
	cmd := &cobra.Command{Use: "serve", Args: cobra.NoArgs, Short: "start the web UI, HTTP API and MCP on one port"}
	addr := cmd.Flags().String("addr", "localhost:8080", "listen address; use :8080 to listen on all interfaces")
	skew := cmd.Flags().Duration("clock-skew", service.DefaultClockSkew, "how far ahead of the server clock an event time may be")
	sf := addStoreFlags(cmd)
	mf := addMemoryFlags(cmd)
	cmd.RunE = func(cmd *cobra.Command, _ []string) (err error) {
		return serve(cmd.Context(), out, sf, mf, *addr, *skew)
	}
	return cmd
}

func serve(ctx context.Context, out io.Writer, sf *storeFlags, mf *memoryFlags, addr string, skew time.Duration) (err error) {
	b, err := openBackends(sf, mf)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, b.close()) }()
	svc, err := service.New(b.st, serviceOptions(skew, b.mem)...)
	if err != nil {
		return err
	}

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	slog.SetDefault(log)
	if b.mem != nil {
		reportMemory(ctx, b.mem, log)
	}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: newHandler(svc, log), ReadHeaderTimeout: 10 * time.Second}

	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	if _, err := fmt.Fprintf(out, "techlog listening on http://%s  (UI /, API /api/v1, MCP /mcp; db %s)\n", ln.Addr(), sf.db); err != nil {
		return errors.Join(err, ln.Close())
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdown(srv, log)
	if err := <-errc; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// shutdown drains srv for a few seconds, then closes it.
func shutdown(srv *http.Server, log *slog.Logger) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		// an open MCP stream kept the server from draining in time
		if err := srv.Close(); err != nil {
			log.Error("close server", "error", err)
		}
	}
}

// newHandler mounts the three front doors on one mux. Specific routes come
// first; the UI answers everything else (and 404s what it does not own).
func newHandler(svc *service.Service, log *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/api/v1/", api.Handler(svc))
	mux.Handle("/mcp", mcpserver.Handler(svc))
	mux.Handle("/", ui.Handler(svc))
	return logRequests(log, mux)
}

// statusWriter records the status code. It forwards Flush, which MCP's
// server-sent-event streams need.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func logRequests(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sw, r)
		log.Info("request", "method", r.Method, "path", r.URL.Path, "status", sw.status, "took", time.Since(start).Round(time.Millisecond))
	})
}
