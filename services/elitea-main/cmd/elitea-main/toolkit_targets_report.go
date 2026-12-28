package main

// `elitea-main toolkit-targets-report`: the report to read before the platform
// setting `toolkit_target_scope` is turned on (ADR-0044 amendment 2, A2.3).
// It lists the toolkits of a family that can write which have no list of
// allowed targets, and what the records of the last 30 days say they reached,
// as JSON. It changes nothing.
//
// It reads DATABASE_URL, so it runs where the service runs (kubectl exec, or a
// one-off Job from the same image and Secret). Exit code 0: the report is
// printed. 1: it could not be made.

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/connectorapproval"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkittargetreport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

const (
	toolkitTargetsReportCommand = "toolkit-targets-report"

	toolkitTargetsReportExitOK      = 0
	toolkitTargetsReportExitFailure = 1
	toolkitTargetsReportExitUsage   = 2
)

// toolkitTargetsReportDocument is the printed document: the report and the
// scope the platform would apply now.
type toolkitTargetsReportDocument struct {
	// StoredScope is the platform setting; EffectiveScope adds the governed
	// credential profile, which forces required.
	StoredScope    platformconfig.ToolkitTargetScope `json:"stored_scope"`
	EffectiveScope platformconfig.ToolkitTargetScope `json:"effective_scope"`
	Governed       bool                              `json:"governed_profile"`
	toolkittargetreport.Report
}

func runToolkitTargetsReport(ctx context.Context, args []string, lookup func(string) (string, bool), stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet(toolkitTargetsReportCommand, flag.ContinueOnError)
	flags.SetOutput(stderr)
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		return toolkitTargetsReportExitUsage
	}
	dsn, _ := lookup("DATABASE_URL")
	if dsn == "" {
		_, _ = fmt.Fprintln(stderr, "DATABASE_URL is required")
		return toolkitTargetsReportExitUsage
	}
	governance, err := profile.ConfigFromEnv(lookup)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "read the credential governance switch: %v\n", err)
		return toolkitTargetsReportExitFailure
	}
	pool, err := openDatabasePool(ctx, dsn, lookup)
	if err != nil {
		// The driver's error can quote the DSN.
		_, _ = fmt.Fprintln(stderr, "connect to the platform database (DATABASE_URL) failed")
		return toolkitTargetsReportExitFailure
	}
	defer pool.Close()

	settings, err := platformconfig.LoadCatalogueSettings(ctx, pool)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "read the platform setting: %v\n", err)
		return toolkitTargetsReportExitFailure
	}
	report, err := toolkittargetreport.Build(ctx, toolkittargetreport.Postgres{Pool: pool}, time.Now())
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "make the report: %v\n", err)
		return toolkitTargetsReportExitFailure
	}
	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(toolkitTargetsReportDocument{
		StoredScope:    settings.ToolkitTargetScope,
		EffectiveScope: connectorapproval.EffectiveTargetScope(settings, governance.Enabled),
		Governed:       governance.Enabled,
		Report:         report,
	}); err != nil {
		_, _ = fmt.Fprintf(stderr, "print the report: %v\n", err)
		return toolkitTargetsReportExitFailure
	}
	return toolkitTargetsReportExitOK
}
