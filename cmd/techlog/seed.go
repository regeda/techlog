package main

import (
	"errors"
	"fmt"
	"io"

	"github.com/regeda/techlog/internal/seed"
	"github.com/regeda/techlog/internal/service"
	"github.com/spf13/cobra"
)

func seedCmd(out io.Writer) *cobra.Command {
	cmd := &cobra.Command{Use: "seed", Args: cobra.NoArgs, Short: "load the Spring Spin example story"}
	sf := addStoreFlags(cmd)
	cmd.RunE = func(cmd *cobra.Command, _ []string) (err error) {
		st, err := sf.open()
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, st.Close()) }()
		svc, err := service.New(st)
		if err != nil {
			return err
		}
		docs, err := seed.SpringSpin()
		if err != nil {
			return err
		}
		inserted, skipped, err := svc.Import(cmd.Context(), docs)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "seeded %d new events (%d already present) in %s\n", inserted, skipped, sf.db)
		return err
	}
	return cmd
}
