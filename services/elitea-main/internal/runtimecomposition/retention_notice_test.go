package runtimecomposition

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
)

type retentionBucketCount int64

func (count retentionBucketCount) CountBucketsWithRetention(context.Context) (int64, error) {
	return int64(count), nil
}

func TestWarnRetentionNotEnforced(t *testing.T) {
	for name, test := range map[string]struct {
		enforced bool
		buckets  retentionBucketCount
		lines    int
	}{
		"off with a retention set": {buckets: 3, lines: 1},
		"off with no retention":    {},
		"on":                       {enforced: true, buckets: 3},
	} {
		t.Run(name, func(t *testing.T) {
			var logged bytes.Buffer
			WarnRetentionNotEnforced(context.Background(), Config{MaintenanceSweepsEnabled: test.enforced},
				test.buckets, slog.New(slog.NewTextHandler(&logged, nil)))
			if got := strings.Count(logged.String(), "\n"); got != test.lines {
				t.Fatalf("lines=%d want=%d: %q", got, test.lines, logged.String())
			}
			if test.lines == 1 && !strings.Contains(logged.String(), "buckets=3") {
				t.Fatalf("the line does not say how many buckets: %q", logged.String())
			}
		})
	}
}
