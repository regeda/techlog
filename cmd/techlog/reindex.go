package main

import (
	"errors"
	"fmt"
	"io"

	"github.com/regeda/techlog/internal/service"
	"github.com/spf13/cobra"
)

// reindexCmd rebuilds the search-by-meaning index from every event in the
// database. It needs --qdrant: without it there is no index to rebuild.
func reindexCmd(out io.Writer) *cobra.Command {
	cmd := &cobra.Command{Use: "reindex", Args: cobra.NoArgs, Short: "rebuild search by meaning from every event"}
	sf := addStoreFlags(cmd)
	mf := addMemoryFlags(cmd)
	cmd.RunE = func(cmd *cobra.Command, _ []string) (err error) {
		if mf.qdrant == "" {
			return errors.New("reindex needs --qdrant, the Qdrant gRPC address, for example localhost:6334")
		}
		st, err := sf.open()
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, st.Close()) }()
		mem, err := mf.open()
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, mem.Close()) }()

		svc, err := service.New(st, serviceOptions(service.DefaultClockSkew, mem)...)
		if err != nil {
			return err
		}
		n, err := svc.Reindex(cmd.Context())
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "reindexed %d events\n", n)
		return err
	}
	return cmd
}
