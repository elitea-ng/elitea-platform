package main

import (
	"fmt"
	"io"
	"os"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/publicproject"
)

// publicProjectFor says which project holds the catalogue twins of the
// Marketplace. The flag wins; then the same variables as the servers; if none is
// set the command finds it from the data (0), and refuses when two projects fit
// equally well.
func publicProjectFor(flagValue int64, lookup func(string) (string, bool)) (int64, error) {
	if flagValue < 0 {
		return 0, fmt.Errorf("-public-project must be a project number")
	}
	if flagValue > 0 {
		return flagValue, nil
	}
	resolution, err := publicproject.Resolve(lookup)
	if err != nil {
		return 0, err
	}
	if resolution.Source == "" {
		return 0, nil
	}
	return int64(resolution.ID), nil
}

// printSummary tells the person at the end of a run whether the switch is
// finished. A run that keeps the helper tables is not finished: the map of old
// numbers to GUIDs is still in the database, and the servers of the new release
// must not start on it.
func printSummary(out io.Writer, summary guidswitch.Summary) {
	if summary.HelpersKept {
		_, _ = fmt.Fprintf(out, "THE SWITCH IS NOT FINISHED. The helper tables (schema %s) were kept, because %d columns are still numbers:\n", guidswitch.StateSchema, len(summary.Columns))
		for i, c := range summary.Columns {
			if i == 10 {
				_, _ = fmt.Fprintf(out, "  and %d more\n", len(summary.Columns)-10)
				break
			}
			_, _ = fmt.Fprintf(out, "  %s: %s\n", c.Column, c.Problem)
		}
		_, _ = fmt.Fprintln(out, "The tables hold the only map from the old numbers to the GUIDs, so they stay until a step has converted every one of these columns. Run the command again with the steps that do it; do not start the servers.")
	} else {
		_, _ = fmt.Fprintln(out, "The switch is finished. The helper tables are dropped; the record of the run stays in the schema", guidswitch.StateSchema)
	}
	for _, note := range summary.Notes {
		_, _ = fmt.Fprintln(out, "NOTE:", note)
	}
	if summary.MappingFile != "" {
		_, _ = fmt.Fprintf(out, "The old numbers and the GUIDs of all objects are in %s (the SHA-256 is in %s)\n", summary.MappingFile, guidswitch.SumPath(summary.MappingFile))
	}
}

var lookupEnv = os.LookupEnv
