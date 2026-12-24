package cli

import (
	"errors"
	"fmt"

	"github.com/flanksource/clicky"
	"github.com/flanksource/commons-db/cmd/query/connections"
	"github.com/flanksource/commons-db/connection/plugin"
	"github.com/spf13/cobra"
)

func newPluginsCommand(open func() *plugin.Registry) *cobra.Command {
	return &cobra.Command{
		Use:   "plugins",
		Short: "List the programs that add connection types",
		Long: "List the programs that add connection types: executables named connection-<type>, looked for in the directories of " +
			plugin.DirVariable + " and then in $PATH. The first of a type is used; any after it are listed as hidden.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) (err error) {
			registry := open()
			defer func() { err = errors.Join(err, registry.Close(cmd.Context())) }()
			formatted, err := clicky.Format(connections.ListPlugins(cmd.Context(), registry), clicky.Flags.FormatOptions)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), formatted)
			return err
		},
	}
}

// fromPlugin refuses to change a connection that is not this program's.
func fromPlugin(reference plugin.Reference) error {
	return fmt.Errorf("connection %s comes from the %s plugin, which is where to change it", reference, reference.Type)
}
