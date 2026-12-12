package command

import (
	"fmt"

	"github.com/spf13/cobra"
)

// RefuseUnknownSubcommands makes every group under root fail on a word that is not one of its commands. Cobra checks
// the word only on root: under a group it prints help and exits 0, so `billing invoice pay` would look like it worked.
func RefuseUnknownSubcommands(root *cobra.Command) {
	for _, child := range root.Commands() {
		refuse(child)
	}
}

func refuse(group *cobra.Command) {
	if !group.HasSubCommands() {
		return
	}
	if group.Run == nil && group.RunE == nil {
		group.Args = cobra.ArbitraryArgs
		group.RunE = func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				return fmt.Errorf("unknown command %q for %q: see `%s --help`", args[0], cmd.CommandPath(), cmd.CommandPath())
			}
			return cmd.Help()
		}
	}
	for _, child := range group.Commands() {
		refuse(child)
	}
}
