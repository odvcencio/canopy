package main

import "github.com/spf13/cobra"

func newIndexGroup() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "index",
		Short: "Build, inspect, and compare structural indexes",
	}
	cmd.AddCommand(
		newIndexBuildCmd(),
		newIndexWatchCmd(),
		newMapCmd(),
		newFilesCmd(),
		newStatsCmd(),
		newDiffCmd(),
		newErrorsCmd(),
		newIndexCoverageCmd(),
		newValidateCmd(),
		newExportCmd(),
		newImportCmd(),
	)
	return cmd
}
