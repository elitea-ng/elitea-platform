package securitysignal

// The summary signal of a closed coalescing window (ADR-0058 decision 4
// step 4, story E0.5b, issue #2629).
//
// A summary is an ordinary ledger row: chained, exported, written through
// ingest (Input.Summary) in the sweeper's transaction. It repeats the facts
// of the window's first ledger row (the type, the partition, the actor and
// target surrogates, the detector, the provenance, the keyed digests and the
// dedup key) and adds the coalescing fields:
//
//   - count: the number of later signals the window folded (the first is
//     its own ledger row), so 100 equal signals give a first row and a
//     summary with count 99;
//   - first_seen and last_seen: the earliest and the latest signal time of
//     the window, the first signal included;
//   - folded: the event ids of at most the first 20 folded signals.
//
// The dedup key is the first row's, copied and not computed again, so the
// summary carries the key id the window was opened with even when the
// deployment key rotated in between. The event id is derived from the window
// key and start, so a retried sweep finds the summary it already wrote.
//
// A person the first row names who is now pending erasure, or erased, is
// withheld from the summary as ingest withholds them from a new signal: the
// actor becomes {unknown, erased-subject} and the dedup key is left out, a
// target person or an author is left out. The summary is still written.

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// summaryNamespace derives the event id of a window's summary.
var summaryNamespace = uuid.MustParse("6f1c8f2e-5b0d-4c55-9a64-2b1d6e0c9a31")

// errNoFirstRow: the window's first ledger row is gone (deleted with its
// project) or does not match the window, so no summary can repeat it.
var errNoFirstRow = errors.New("security signal window has no matching first ledger row")

// summaryFacts are the first row's facts a summary repeats.
type summaryFacts struct {
	first Entry
	// clientKey is the first row's clear client key side column (set only
	// for a signal with no person subject).
	clientKey string
}

// sweptWindow is one claimed window and its first ledger row.
type sweptWindow struct {
	id           objectids.ObjectID
	key          string
	start        time.Time
	partition    string
	projectID    objectids.ProjectID
	signalType   string
	firstEventID string
	firstSeen    time.Time
	lastSeen     time.Time
	count        int64
	folded       []string
	// canonical is the first row's chained form; nil when the row is gone.
	canonical []byte
	clientKey *string
}

// summaryEventID is the event id of a window's summary: the same window
// always gives the same id.
func summaryEventID(key string, start time.Time) string {
	return uuid.NewSHA1(summaryNamespace, []byte(key+"|"+start.UTC().Format(time.RFC3339Nano))).String()
}

// summaryInput builds the summary Input of a window from its first row.
func summaryInput(w sweptWindow) (Input, error) {
	if w.canonical == nil {
		return Input{}, errNoFirstRow
	}
	c, err := DecodeCanonical(w.canonical)
	if err != nil {
		return Input{}, fmt.Errorf("%w: %w", errNoFirstRow, err)
	}
	// A row of the old form names its project by number: the window's own
	// project (converted by the switch) stands for it, and the partition
	// text must still agree. A row of the new form names the GUID.
	if c.EventID != w.firstEventID || c.Signal.Type != w.signalType || c.Partition != w.partition ||
		(!c.Legacy() && c.ProjectGUID != w.projectID.String()) {
		return Input{}, errNoFirstRow
	}
	at, err := time.Parse(timeLayout, c.Time)
	if err != nil {
		return Input{}, fmt.Errorf("%w: %w", errNoFirstRow, err)
	}
	first := Entry{
		EventID: c.EventID, Time: at, ProjectID: w.projectID, Actor: c.Actor, Target: c.Target,
		Correlation: c.Correlation, ClientKeyDigest: c.ClientKeyDigest, Signal: c.Signal,
	}
	facts := &summaryFacts{first: first}
	if w.clientKey != nil {
		facts.clientKey = *w.clientKey
	}
	return Input{
		EventID: summaryEventID(w.key, w.start), Time: w.lastSeen, ProjectID: w.projectID,
		Type: w.signalType, Disposition: c.Signal.Disposition, Origin: c.Signal.Origin,
		Summary:   &Summary{Count: w.count, FirstSeen: w.firstSeen, LastSeen: w.lastSeen, Folded: slices.Clone(w.folded)},
		summaryOf: facts,
	}, nil
}

// prepareSummary is prepare for a summary: the severity, the confidence and
// the origin are the first row's, which ingest already decided.
func (i *Ingester) prepareSummary(tx pgx.Tx, in Input) (prepared, error) {
	if _, ok := i.registry.Lookup(in.Type); !ok {
		return prepared{}, reject("type", fmt.Errorf("%w: %s", ErrUnknownType, in.Type))
	}
	if s := in.Summary; s == nil || s.Count < 1 || len(s.Folded) > maxFolded {
		return prepared{}, reject("entry", fmt.Errorf("%w: summary", ErrInvalidEntry))
	}
	if _, err := uuid.Parse(in.EventID); err != nil || in.Time.IsZero() {
		return prepared{}, reject("entry", fmt.Errorf("%w: summary event", ErrInvalidEntry))
	}
	if tx == nil {
		return prepared{}, ErrNoTransaction
	}
	if _, err := currentDigestKey(i.keys); err != nil {
		// The sweeper retries it after a backoff and never gives the window
		// up for it: the summary is written once the key is back.
		return prepared{}, reject(ReasonKeyMissing, err)
	}
	i.lost.keyBack()
	in.EventID = uuid.MustParse(in.EventID).String()
	f := in.summaryOf.first
	return prepared{
		in: in, projectID: f.ProjectID, severity: f.Signal.Severity, defaultSeverity: f.Signal.DefaultSeverity,
		confidence: f.Signal.Confidence, origin: f.Signal.Origin,
	}, nil
}

// summaryEntry builds the summary's ledger entry from the first row's facts.
func summaryEntry(ctx context.Context, tx pgx.Tx, p prepared) (Entry, entryNotes, error) {
	f := p.in.summaryOf
	e := f.first
	e.EventID, e.Time, e.ClientKey = p.in.EventID, p.in.Time, f.clientKey
	if t := e.Target; t != nil {
		c := *t
		e.Target = &c
	}
	if c := e.Correlation; c != nil {
		cc := *c
		e.Correlation = &cc
	}
	sig := e.Signal
	sig.Labels = slices.Clone(sig.Labels)
	if ep := sig.SrcEndpoint; ep != nil {
		c := *ep
		sig.SrcEndpoint = &c
	}
	if pv := sig.Provenance; pv != nil {
		c := *pv
		sig.Provenance = &c
	}
	s := p.in.Summary
	sig.Count, sig.Folded = s.Count, slices.Clone(s.Folded)
	sig.FirstSeen, sig.LastSeen = "", ""
	if !s.FirstSeen.IsZero() {
		sig.FirstSeen = s.FirstSeen.UTC().Truncate(time.Microsecond).Format(timeLayout)
	}
	if !s.LastSeen.IsZero() {
		sig.LastSeen = s.LastSeen.UTC().Truncate(time.Microsecond).Format(timeLayout)
	}

	var named []string
	if personActor(e.Actor.Type) {
		named = append(named, e.Actor.ID)
	}
	if t := e.Target; t != nil && personActor(t.Type) {
		named = append(named, t.ID)
	}
	if pv := sig.Provenance; pv != nil && pv.Author != "" {
		named = append(named, pv.Author)
	}
	live, err := liveSurrogates(ctx, tx, named)
	if err != nil {
		return Entry{}, entryNotes{}, err
	}
	withheld := false
	if personActor(e.Actor.Type) && !live[e.Actor.ID] {
		e.Actor = Actor{Type: "unknown", ID: WithheldActorID, Role: e.Actor.Role}
		// The dedup key was built over the person's surrogate.
		sig.DedupKey = ""
		withheld = true
	}
	if t := e.Target; t != nil && personActor(t.Type) && !live[t.ID] {
		e.Target = nil
		withheld = true
	}
	if pv := sig.Provenance; pv != nil && pv.Author != "" && !live[pv.Author] {
		pv.Author, pv.SelfSupplied = "", nil
		withheld = true
	}
	e.Signal = sig
	return e, entryNotes{withheld: withheld}, nil
}

const liveSurrogatesSQL = `
SELECT surrogate::text FROM elitea_runtime.security_signal_subjects
 WHERE surrogate::text = ANY ($1::text[]) AND NOT erasure_pending`

// liveSurrogates answers which surrogates still name a person a new signal
// may name: issued, not erased and not pending erasure. It reads under a
// savepoint, so a failed read leaves tx usable.
func liveSurrogates(ctx context.Context, tx pgx.Tx, surrogates []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(surrogates) == 0 {
		return out, nil
	}
	err := pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
		rows, err := sp.Query(ctx, liveSurrogatesSQL, surrogates)
		if err != nil {
			return err
		}
		live, err := pgx.CollectRows(rows, pgx.RowTo[string])
		for _, s := range live {
			out[s] = true
		}
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("%w: read subject state: %w", ErrAppendFailed, err)
	}
	return out, nil
}
