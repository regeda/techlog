// Command techlog runs the Techlog server: web UI, HTTP API and MCP on one port.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/regeda/techlog/internal/store"
	"github.com/regeda/techlog/internal/store/sqlite"
	"github.com/spf13/cobra"
)

const usage = `Usage:
  techlog serve   [--addr localhost:8080] [--db share/techlog.db] [--store sqlite] [--qdrant localhost:6334]
  techlog seed    [--db share/techlog.db] [--store sqlite]
  techlog reindex [--db share/techlog.db] [--store sqlite] --qdrant localhost:6334 [-v]

  serve    start the web UI (/), the HTTP API (/api/v1) and MCP (/mcp) on one port
  seed     load the Spring Spin example story (safe to run more than once)
  reindex  rebuild search by meaning from every event (needs --qdrant; -v prints every event)
`

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "techlog:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("missing command\n\n%s", usage)
	}
	root := &cobra.Command{
		Use:           "techlog",
		Args:          cobra.ArbitraryArgs,
		SilenceErrors: true, // main prints the error once
		SilenceUsage:  true,
		RunE: func(_ *cobra.Command, args []string) error {
			return fmt.Errorf("unknown command %q\n\n%s", args[0], usage)
		},
	}
	// One usage text for every help request, as the commands are documented in it.
	var helpErr error
	root.SetHelpFunc(func(*cobra.Command, []string) { _, helpErr = fmt.Fprint(out, usage) })
	root.SetOut(out)
	root.SetArgs(args)
	root.AddCommand(serveCmd(out), seedCmd(out), reindexCmd(out))
	return errors.Join(root.ExecuteContext(ctx), helpErr)
}

// storeFlags are the flags shared by every command that opens the store.
type storeFlags struct{ db, kind string }

func addStoreFlags(cmd *cobra.Command) *storeFlags {
	f := &storeFlags{}
	cmd.Flags().StringVar(&f.db, "db", "share/techlog.db", "database path (sqlite)")
	cmd.Flags().StringVar(&f.kind, "store", "sqlite", "storage backend: sqlite")
	return f
}

// open is the one place that knows the available backends. To add a backend,
// add a case here and a package under internal/store.
func (f *storeFlags) open() (store.Store, error) {
	switch f.kind {
	case "sqlite":
		s, err := sqlite.Open(f.db)
		if err != nil {
			return nil, err
		}
		return s, nil
	default:
		return nil, fmt.Errorf("unknown store %q (available: sqlite)", f.kind)
	}
}
