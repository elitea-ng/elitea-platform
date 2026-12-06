package config_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/auditretention"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/config"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/retentionpolicy"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/securitysignalretention"
)

// The constructors only check these for nil; nothing is called.
type auditStore struct{ auditretention.Store }
type signalStore struct{ securitysignalretention.Store }

func closedGate(context.Context) bool { return false }

func noPolicy(context.Context) (retentionpolicy.Decision, error) {
	return retentionpolicy.Decision{}, nil
}

// TestExportGraceIsParsedStrictly pins that a malformed
// AUDIT_RETENTION_EXPORT_GRACE is not read as "unset": it must stop both
// sweepers that use it (rows are kept) rather than silently take the 72h
// default, the way Main refuses the same value.
func TestExportGraceIsParsedStrictly(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  time.Duration
	}{
		{"", 0},
		{"48h", 48 * time.Hour},
		{"72 hours", config.InvalidDuration},
		{"3d", config.InvalidDuration},
	} {
		t.Run(tc.value, func(t *testing.T) {
			t.Setenv("AUDIT_RETENTION_EXPORT_GRACE", tc.value)
			got := config.FromEnv().AuditRetentionExportGrace
			if got != tc.want {
				t.Fatalf("grace %q = %s, want %s", tc.value, got, tc.want)
			}
			_, auditErr := auditretention.New(auditStore{}, closedGate,
				auditretention.Config{RetentionDays: 400, ExportGrace: got}, nil)
			_, signalErr := securitysignalretention.New(signalStore{}, closedGate, noPolicy,
				securitysignalretention.Config{ExportGrace: got}, nil)
			if tc.want == config.InvalidDuration {
				if !errors.Is(auditErr, auditretention.ErrExportGraceOutOfBounds) {
					t.Fatalf("audit sweeper accepted a malformed grace: %v", auditErr)
				}
				if signalErr == nil {
					t.Fatal("signal sweeper accepted a malformed grace")
				}
				return
			}
			if auditErr != nil || signalErr != nil {
				t.Fatalf("valid grace refused: audit %v, signal %v", auditErr, signalErr)
			}
		})
	}
}
