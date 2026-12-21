package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
)

// noRows is a pgx.Rows that holds no row: no sealed credential exists.
type noRows struct{}

func (noRows) Close()                                       {}
func (noRows) Err() error                                   { return nil }
func (noRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (noRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (noRows) Next() bool                                   { return false }
func (noRows) Scan(...any) error                            { return errors.New("no row") }
func (noRows) Values() ([]any, error)                       { return nil, errors.New("no row") }
func (noRows) RawValues() [][]byte                          { return nil }
func (noRows) Conn() *pgx.Conn                              { return nil }
func (noRows) TypeMap() *pgtype.Map                         { return nil }

// emptyDatabase answers the sealed credential list with nothing.
type emptyDatabase struct{ err error }

func (d emptyDatabase) Query(context.Context, string, ...any) (pgx.Rows, error) {
	if d.err != nil {
		return nil, d.err
	}
	return noRows{}, nil
}

func (emptyDatabase) QueryRow(context.Context, string, ...any) pgx.Row { return errRow{} }

type errRow struct{}

func (errRow) Scan(...any) error { return errors.New("unexpected single-row read") }

// Single sign-on is the only plane and no sealed credential exists: the
// posture check fails and Main writes the line at ERROR (and returns, so the
// start goes on). The line names the check and carries no secret.
func TestStartUpLogsTheFailingNoEmergencyPathCheck(t *testing.T) {
	previous := adminaccess.CurrentSignInPlanes()
	adminaccess.SetSignInPlanes(adminaccess.SignInPlanes{SingleSignOnFromEnvironment: true, SingleSignOnMounted: true})
	t.Cleanup(func() { adminaccess.SetSignInPlanes(previous) })

	var out bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug}))
	logEmergencyPathAtStart(t.Context(), emptyDatabase{}, adminaccess.PostureSources{}, logger)

	line := out.String()
	for _, want := range []string{"level=ERROR", "no_emergency_path", "no usable sealed credential of the level super_admin"} {
		if !strings.Contains(line, want) {
			t.Errorf("the start-up log lacks %q:\n%s", want, line)
		}
	}
	// The same check, read the way the posture list reads it, fails.
	results, err := adminaccess.RunPosture(t.Context(), adminaccess.PostureSources{DB: emptyDatabase{}},
		[]adminaccess.PostureCheck{noEmergencyPathCheck(t)})
	if err != nil || len(results) != 1 || !results[0].Failed() {
		t.Fatalf("posture = %+v, %v; want the check to fail", results, err)
	}
}

// Form sign-in beside single sign-on is a way in: the check passes and
// nothing is logged. An unreadable source is logged at WARN and returns.
func TestStartUpLogsNothingWhenThereIsAWayInAndWarnsWhenTheReadFails(t *testing.T) {
	previous := adminaccess.CurrentSignInPlanes()
	t.Cleanup(func() { adminaccess.SetSignInPlanes(previous) })

	adminaccess.SetSignInPlanes(adminaccess.SignInPlanes{FormSignIn: true})
	var quiet bytes.Buffer
	logEmergencyPathAtStart(t.Context(), emptyDatabase{},
		adminaccess.PostureSources{}, slog.New(slog.NewTextHandler(&quiet, nil)))
	if quiet.Len() != 0 {
		t.Errorf("a deployment with Form sign-in logged %q", quiet.String())
	}

	adminaccess.SetSignInPlanes(adminaccess.SignInPlanes{SingleSignOnMounted: true})
	var warned bytes.Buffer
	logEmergencyPathAtStart(t.Context(), emptyDatabase{err: errors.New("the database is down")},
		adminaccess.PostureSources{}, slog.New(slog.NewTextHandler(&warned, nil)))
	if line := warned.String(); !strings.Contains(line, "level=WARN") || strings.Contains(line, "level=ERROR") {
		t.Errorf("an unreadable source logged %q, want one WARN line", line)
	}
}

func noEmergencyPathCheck(t *testing.T) adminaccess.PostureCheck {
	t.Helper()
	for _, check := range adminaccess.PostureChecks() {
		if check.ID == adminaccess.PostureNoEmergencyPath {
			return check
		}
	}
	t.Fatal("the posture registry has no no_emergency_path check")
	return adminaccess.PostureCheck{}
}
