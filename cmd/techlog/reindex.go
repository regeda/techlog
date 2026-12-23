package main

import (
	"errors"
	"fmt"
	"io"

	"github.com/regeda/techlog/internal/event"
	"github.com/regeda/techlog/internal/service"
	"github.com/spf13/cobra"
)

// reindexProgressEvery is how many events pass between progress lines when -v is off.
const reindexProgressEvery = 100

// reindexCmd rebuilds the search-by-meaning index from every event in the
// database. It needs --qdrant: without it there is no index to rebuild.
func reindexCmd(out io.Writer) *cobra.Command {
	cmd := &cobra.Command{Use: "reindex", Args: cobra.NoArgs, Short: "rebuild search by meaning from every event"}
	sf := addStoreFlags(cmd)
	mf := addMemoryFlags(cmd)
	verbose := cmd.Flags().BoolP("verbose", "v", false, "print every event as it is indexed; otherwise a line every 100 events")
	cmd.RunE = func(cmd *cobra.Command, _ []string) (err error) {
		if mf.qdrant == "" {
			return errors.New("reindex needs --qdrant, the Qdrant gRPC address, for example localhost:6334")
		}
		b, err := openBackends(sf, mf)
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, b.close()) }()

		svc, err := service.New(b.st, serviceOptions(service.DefaultClockSkew, b.mem)...)
		if err != nil {
			return err
		}
		progress := func(n int, ev event.Event) error {
			if *verbose || n%reindexProgressEvery == 0 {
				_, err := fmt.Fprintf(cmd.ErrOrStderr(), "reindex: %d events, indexing %s %s\n", n, ev.Type, ev.ID)
				return err
			}
			return nil
		}
		n, err := svc.Reindex(cmd.Context(), progress)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "reindexed %d events\n", n)
		return err
	}
	return cmd
}
