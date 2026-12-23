package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guids"
)

// guidStatusExitIncomplete says that the check ran and found something to do.
const guidStatusExitIncomplete = 3

// runGUIDStatus prints the state of the GUIDs of all objects (issue 4470) and
// changes nothing.
func runGUIDStatus(stdout, stderr io.Writer) int {
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "DATABASE_URL is not valid")
		return 1
	}
	defer pool.Close()
	report, err := guids.Check(ctx, pool)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(struct {
		Complete bool `json:"complete"`
		guids.Report
	}{report.Complete(), report}); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	if !report.Complete() {
		return guidStatusExitIncomplete
	}
	return 0
}
