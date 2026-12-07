package auditexport

// The identity mode source never reads a failure as identified (ADR-0058
// E0.9a, issue 2336): a failed or timed-out read and an unreadable mode
// fail the batch, the cache keeps the last good mode, and only a sink with
// no record is identified.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// modeRows answers the sink identity query with the next scripted result.
type modeRows struct {
	mode  string
	keyID string
	err   error
	reads int
}

func (m *modeRows) QueryRow(context.Context, string, ...any) pgx.Row {
	m.reads++
	return modeRow{m: *m}
}

type modeRow struct{ m modeRows }

func (r modeRow) Scan(dest ...any) error {
	if r.m.err != nil {
		return r.m.err
	}
	*dest[0].(*string) = r.m.mode
	*dest[1].(*string) = r.m.keyID
	return nil
}

func newTestModeSource(db *modeRows, now *time.Time) *PostgresModeSource {
	return &PostgresModeSource{DB: db, TTL: 5 * time.Second, Now: func() time.Time { return *now }}
}

func TestModeSourceNoRecordIsIdentified(t *testing.T) {
	now := time.Unix(1000, 0)
	src := newTestModeSource(&modeRows{err: pgx.ErrNoRows}, &now)
	got, err := src.SinkIdentity(context.Background(), "otlp")
	if err != nil || got.Mode != IdentityIdentified {
		t.Fatalf("no record: %+v, %v; want identified", got, err)
	}
}

func TestModeSourceFailedReadIsAnError(t *testing.T) {
	now := time.Unix(1000, 0)
	for name, readErr := range map[string]error{
		"failed":    errors.New("connection reset"),
		"timed out": context.DeadlineExceeded,
	} {
		t.Run(name, func(t *testing.T) {
			src := newTestModeSource(&modeRows{err: readErr}, &now)
			got, err := src.SinkIdentity(context.Background(), "webhook")
			if err == nil || got.Mode == IdentityIdentified {
				t.Fatalf("a %s read gave %+v, %v; want an error and no mode", name, got, err)
			}
		})
	}
}

func TestModeSourceUnreadableModeIsAnError(t *testing.T) {
	now := time.Unix(1000, 0)
	for _, mode := range []string{"", "anonymous", "IDENTIFIED"} {
		src := newTestModeSource(&modeRows{mode: mode}, &now)
		got, err := src.SinkIdentity(context.Background(), "webhook")
		if !errors.Is(err, ErrUnreadableIdentityMode) || got.Mode != "" {
			t.Fatalf("mode %q gave %+v, %v; want ErrUnreadableIdentityMode", mode, got, err)
		}
	}
}

func TestModeSourceRefreshErrorKeepsTheLastGoodMode(t *testing.T) {
	now := time.Unix(1000, 0)
	db := &modeRows{mode: IdentityPseudonymous, keyID: "k1"}
	src := newTestModeSource(db, &now)
	if got, err := src.SinkIdentity(context.Background(), "webhook"); err != nil || got.Mode != IdentityPseudonymous {
		t.Fatalf("first read: %+v, %v", got, err)
	}
	// The cache expires and the refresh fails: this batch fails, it is not
	// identified, and the cached pseudonymous mode is not replaced.
	now = now.Add(6 * time.Second)
	db.err = errors.New("connection reset")
	if got, err := src.SinkIdentity(context.Background(), "webhook"); err == nil || got.Mode == IdentityIdentified {
		t.Fatalf("failed refresh: %+v, %v; want an error", got, err)
	}
	src.mu.Lock()
	cached := src.cache["webhook"]
	src.mu.Unlock()
	if cached.identity.Mode != IdentityPseudonymous || cached.identity.KeyID != "k1" {
		t.Fatalf("the cache lost the last good mode: %+v", cached.identity)
	}
	// An unreadable value on refresh does not replace it either.
	db.err, db.mode = nil, "anonymous"
	if _, err := src.SinkIdentity(context.Background(), "webhook"); !errors.Is(err, ErrUnreadableIdentityMode) {
		t.Fatalf("unreadable refresh: %v", err)
	}
	src.mu.Lock()
	cached = src.cache["webhook"]
	src.mu.Unlock()
	if cached.identity.Mode != IdentityPseudonymous {
		t.Fatalf("an unreadable refresh replaced the cache: %+v", cached.identity)
	}
}

// failingModes is a ModeSource whose read fails.
type failingModes struct{ err error }

func (f failingModes) SinkIdentity(context.Context, string) (SinkIdentity, error) {
	return SinkIdentity{}, f.err
}

func TestIdentitySinkSendsNothingWhenTheModeCannotBeRead(t *testing.T) {
	for name, modes := range map[string]ModeSource{
		"failed read": failingModes{err: errors.New("connection reset")},
		"timed out":   failingModes{err: context.DeadlineExceeded},
		"no mode":     fixedModes{"webhook": {}},
		"unreadable":  newTestModeSource(&modeRows{mode: "anonymous"}, new(time.Time)),
	} {
		t.Run(name, func(t *testing.T) {
			raw := &modeProbeSink{name: "webhook"}
			sink := NewIdentitySink(raw, "webhook", modes, fixedPseudonymKeys{}, fixedSubjects{})
			if err := sink.Send(context.Background(), fourSources()); err == nil {
				t.Fatal("Send succeeded")
			}
			if raw.sends != 0 {
				t.Fatalf("the receiver got %d sends; a mode that cannot be read must send nothing", raw.sends)
			}
		})
	}
}

type modeProbeSink struct {
	name  string
	sends int
}

func (c *modeProbeSink) Name() string { return c.name }

func (c *modeProbeSink) Send(context.Context, []Event) error {
	c.sends++
	return nil
}
