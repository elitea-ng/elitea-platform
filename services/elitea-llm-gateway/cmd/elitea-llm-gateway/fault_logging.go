package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/observability"
)

var (
	pgURLPattern         = regexp.MustCompile(`postgres(?:ql)?://[^\s"'` + "`" + `),;]+`)
	pgConnectBacktickPat = regexp.MustCompile("failed to connect to `[^`]+`")
	pgKVPattern          = regexp.MustCompile(`\b(user|password|host|hostaddr|dbname|database|passfile|sslkey|sslrootcert)=[^\s"'` + "`" + `),;]+`)
	pgPerDialPattern     = regexp.MustCompile(`(?m)^(\s*)[^\s]+ \([^)]+\): dial error:`)
	pgDialPattern        = regexp.MustCompile(`\b(dial (?:tcp|unix)|lookup) [^\s:]+(?::\d+)?`)
)

// redactPostgresText strips PostgreSQL DSNs, libpq credential pairs, and
// connection dial hosts from error strings so top-level "err" and "cause" logs
// never leak database hosts, users, or passwords.
func redactPostgresText(s string) string {
	if s == "" {
		return s
	}
	s = pgURLPattern.ReplaceAllString(s, "[redacted-db-dsn]")
	s = pgConnectBacktickPat.ReplaceAllString(s, "failed to connect to `[redacted]`")
	s = pgKVPattern.ReplaceAllString(s, "$1=[redacted]")
	s = pgPerDialPattern.ReplaceAllString(s, "${1}[redacted-db-host]: dial error:")
	s = pgDialPattern.ReplaceAllString(s, "$1 [redacted]")
	return s
}

// describeForLog renders PostgreSQL driver errors safely in cause chains
// without connection strings, hosts, or credentials (FU-299 / FU-303).
func describeForLog(err error) (string, bool) {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return fmt.Sprintf("%s (SQLSTATE %s)", redactPostgresText(pgErr.Message), pgErr.Code), true
	}
	var connectErr *pgconn.ConnectError
	if errors.As(err, &connectErr) {
		return "could not connect to the database", true
	}
	return "", false
}

// postgresRedactingHandler wraps the underlying slog.Handler (below logx.Wrap)
// so both logx-formatted "err"/"error" strings and "cause" slices strip any
// PostgreSQL DSNs or connect credentials even on joined or driver errors.
type postgresRedactingHandler struct {
	next slog.Handler
}

func newPostgresRedactingHandler(next slog.Handler) slog.Handler {
	return &postgresRedactingHandler{next: next}
}

func (h *postgresRedactingHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h *postgresRedactingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &postgresRedactingHandler{next: h.next.WithAttrs(redactDBAttrs(attrs))}
}

func (h *postgresRedactingHandler) WithGroup(name string) slog.Handler {
	return &postgresRedactingHandler{next: h.next.WithGroup(name)}
}

func (h *postgresRedactingHandler) Handle(ctx context.Context, record slog.Record) error {
	out := slog.NewRecord(record.Time, record.Level, record.Message, record.PC)
	record.Attrs(func(attr slog.Attr) bool {
		out.AddAttrs(redactDBAttr(attr))
		return true
	})
	return h.next.Handle(ctx, out)
}

func redactDBAttrs(attrs []slog.Attr) []slog.Attr {
	out := make([]slog.Attr, len(attrs))
	for i, a := range attrs {
		out[i] = redactDBAttr(a)
	}
	return out
}

func redactDBAttr(attr slog.Attr) slog.Attr {
	if attr.Key != "err" && attr.Key != "error" && attr.Key != "cause" {
		return attr
	}
	switch attr.Value.Kind() {
	case slog.KindString:
		return slog.String(attr.Key, redactPostgresText(attr.Value.String()))
	case slog.KindAny:
		switch v := attr.Value.Any().(type) {
		case error:
			return slog.String(attr.Key, redactPostgresText(v.Error()))
		case []string:
			clean := make([]string, len(v))
			for i, item := range v {
				clean[i] = redactPostgresText(item)
			}
			return slog.Any(attr.Key, clean)
		}
	}
	return attr
}

func shutdownObservability(provider *observability.Provider, logger *slog.Logger) bool {
	if provider == nil {
		return true
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := provider.Shutdown(shutdownCtx); err != nil {
		if logger != nil {
			logger.Error("observability shutdown error", "err", err)
		}
		return false
	}
	return true
}
