package auditexport

// The excerpt content level of the signal stream (ADR-0058 decision 7,
// story E7.2c, issue 2684).
//
// A signal whose effective level is excerpt (securitysignal.
// EffectiveContentLevel: the ceiling and the sink at excerpt, and the
// signal's project switch on) and that got a reference here also gets
// signal.evidence.excerpt: at most 256 characters of the stored step part
// around the span its locator names, masked for secrets and personal data
// (excerpt.Build). A content.secret or content.pii signal never carries one.
// When there is no excerpt, the signal keeps its reference and says why with
// one content_unavailable label: reference_only, truncated, range_outside,
// not_text or unreadable (and expired or no_step_content from the reference
// step).
//
// The excerpt lives in memory for one send only: it is set on the sink's own
// copy of the batch after the filter, never in the ledger row, the chained
// form, the windows table or a log line, and every dead-letter write removes
// it first (RecordDeadLetters). The stored object is read once per object
// key per batch, and checked against the row's digest; a mismatch gives no
// excerpt and a log line without content.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"sync/atomic"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/excerpt"
)

// StepContentReader reads a stored step part by its object key
// (storage.RunEvidenceContent).
type StepContentReader interface {
	Get(ctx context.Context, key string) ([]byte, error)
}

// ExcerptStepMeta is what the export reads of one stored step side to cut an
// excerpt from it.
type ExcerptStepMeta struct {
	ObjectKey string
	Digest    []byte
	// Size is the stored size in bytes; a part over excerpt.MaxPartBytes is
	// not read at all.
	Size      int64
	Truncated bool
	Filtered  bool
}

// ExcerptSteps reads the stored step sides the excerpts of a batch need.
type ExcerptSteps interface {
	// ExcerptStepMetas answers the stored side of each key; a key with no
	// stored side (or another project's) is absent from the map.
	ExcerptStepMetas(ctx context.Context, keys []securitysignal.StepKey) (map[securitysignal.StepKey]ExcerptStepMeta, error)
}

// ProjectExcerptSwitches answers the project switches of the batch's
// projects (security_signal_project_content); a project with no row is off.
type ProjectExcerptSwitches interface {
	ExcerptEnabled(ctx context.Context, projectIDs []objectids.ProjectID) (map[objectids.ProjectID]bool, error)
}

// SignalExcerpter builds the excerpts of a batch.
type SignalExcerpter struct {
	Steps    ExcerptSteps
	Switches ProjectExcerptSwitches
	// Content reads the stored parts; nil gives no excerpt (unreadable).
	Content StepContentReader
	Logger  *slog.Logger
}

// excerptLevelAllowed reports whether the ceiling and the sink both allow an
// excerpt; the project switch is read only then.
func excerptLevelAllowed(ceiling, sink string) bool {
	return ceiling == securitysignal.ContentLevelExcerpt && sink == securitysignal.ContentLevelExcerpt
}

// excerptCandidate is one signal event that gets an excerpt or a reason.
type excerptCandidate struct {
	index int
	key   securitysignal.StepKey
}

// Apply sets signal.evidence.excerpt on each signal event of events that has
// a reference and whose effective level is excerpt, or its reason label. A
// failed read of the project switches fails the batch, so the switch is
// never read as on; a failed step read labels the batch's candidates
// unreadable and sends it.
func (x SignalExcerpter) Apply(ctx context.Context, ceiling, sink string, events []Event) error {
	for i := range events {
		if s := events[i].Signal; s != nil && s.Evidence != nil && s.Evidence.Excerpt != "" {
			// An excerpt is the export's to add, per send.
			ev := *s.Evidence
			ev.Excerpt = ""
			s.Evidence = &ev
		}
	}
	if !excerptLevelAllowed(ceiling, sink) {
		return nil
	}
	switches, err := x.switches(ctx, events)
	if err != nil {
		return err
	}
	var candidates []excerptCandidate
	for i := range events {
		e := events[i]
		if e.Source != SourceSecuritySignal || e.Signal == nil || refOfSignal(e.Signal) == "" {
			continue
		}
		level := securitysignal.EffectiveContentLevel(securitysignal.ContentLevelInputs{
			Ceiling: ceiling, Sink: sink, ProjectID: projectOf(e), ExcerptEnabled: switches[projectOf(e)],
		})
		if level != securitysignal.ContentLevelExcerpt || neverExcerpted(e.Signal.Type) {
			continue
		}
		c, ok := candidateOf(i, e)
		if !ok {
			addContentLabel(e.Signal, securitysignal.ContentUnavailableNoStepContent)
			continue
		}
		candidates = append(candidates, excerptCandidate{index: i, key: c.key})
	}
	if len(candidates) == 0 {
		return nil
	}
	x.build(ctx, events, candidates)
	return nil
}

func (x SignalExcerpter) switches(ctx context.Context, events []Event) (map[objectids.ProjectID]bool, error) {
	var projects []objectids.ProjectID
	seen := map[objectids.ProjectID]bool{}
	for _, e := range events {
		if p := projectOf(e); e.Source == SourceSecuritySignal && p.Valid() && !seen[p] {
			seen[p] = true
			projects = append(projects, p)
		}
	}
	if len(projects) == 0 || x.Switches == nil {
		return map[objectids.ProjectID]bool{}, nil
	}
	out, err := x.Switches.ExcerptEnabled(ctx, projects)
	if err != nil {
		return nil, fmt.Errorf("read the project excerpt switches: %w", err)
	}
	return out, nil
}

// neverExcerpted is a type whose finding IS the sensitive value: a secret or
// personal data signal never carries an excerpt (ADR-0058 section 7).
func neverExcerpted(signalType string) bool {
	return signalType == securitysignal.TypeContentSecret || signalType == securitysignal.TypeContentPII
}

func refOfSignal(s *Signal) string {
	if s.Evidence == nil {
		return ""
	}
	return s.Evidence.Ref
}

func (x SignalExcerpter) build(ctx context.Context, events []Event, candidates []excerptCandidate) {
	label := func(c excerptCandidate, reason string) { addContentLabel(events[c.index].Signal, reason) }
	if x.Steps == nil || x.Content == nil {
		for _, c := range candidates {
			label(c, securitysignal.ContentUnavailableUnreadable)
		}
		return
	}
	keys := make([]securitysignal.StepKey, len(candidates))
	for i, c := range candidates {
		keys[i] = c.key
	}
	metas, err := x.Steps.ExcerptStepMetas(ctx, keys)
	if err != nil {
		x.logger().WarnContext(ctx, "auditexport: the stored steps of the excerpts could not be read; the batch goes without excerpts",
			"signals", len(candidates), "error", err)
		for _, c := range candidates {
			label(c, securitysignal.ContentUnavailableUnreadable)
		}
		return
	}
	// One read per object key per batch.
	parts := map[string]*excerpt.Part{}
	for _, c := range candidates {
		meta, ok := metas[c.key]
		if !ok {
			// The reference step saw it stored; it is gone since.
			label(c, securitysignal.ContentUnavailableNoStepContent)
			continue
		}
		if meta.Filtered {
			label(c, securitysignal.ContentUnavailableReferenceOnly)
			continue
		}
		if meta.Size > excerpt.MaxPartBytes {
			// Over what the masker reads whole: not read at all.
			label(c, securitysignal.ContentUnavailableTruncated)
			continue
		}
		part, read := parts[meta.ObjectKey]
		if !read {
			part = x.readPart(ctx, c.key, meta)
			parts[meta.ObjectKey] = part
		}
		if part == nil {
			label(c, securitysignal.ContentUnavailableUnreadable)
			continue
		}
		x.excerptOf(events[c.index].Signal, *part)
	}
}

// readPart reads one stored part and checks its digest; nil when it cannot
// be read or does not match. The log line names the step, never content.
func (x SignalExcerpter) readPart(ctx context.Context, key securitysignal.StepKey, meta ExcerptStepMeta) *excerpt.Part {
	body, err := x.Content.Get(ctx, meta.ObjectKey)
	if err != nil {
		x.logger().WarnContext(ctx, "auditexport: a stored step part could not be read for an excerpt",
			"run_id", key.RunID, "step_id", key.StepID.String(), "side", key.Side, "error", err)
		return nil
	}
	if digest := sha256.Sum256(body); !bytes.Equal(digest[:], meta.Digest) {
		x.logger().ErrorContext(ctx, "auditexport: a stored step part does not match its recorded digest; no excerpt",
			"run_id", key.RunID, "step_id", key.StepID.String(), "side", key.Side)
		return nil
	}
	return &excerpt.Part{Content: body, Truncated: meta.Truncated}
}

// excerptOf sets the excerpt of s from part, or its reason label.
func (x SignalExcerpter) excerptOf(s *Signal, part excerpt.Part) {
	l := s.Locator
	if l == nil || l.ByteStart == nil || l.ByteEnd == nil {
		addContentLabel(s, securitysignal.ContentUnavailableRangeOutside)
		return
	}
	text, reason := excerpt.Build(part, *l.ByteStart, *l.ByteEnd)
	if reason != "" {
		addContentLabel(s, reason)
		return
	}
	ev := *s.Evidence
	ev.Excerpt = text
	s.Evidence = &ev
}

func (x SignalExcerpter) logger() *slog.Logger {
	if x.Logger != nil {
		return x.Logger
	}
	return slog.Default()
}

// stripExcerpts returns events with no signal.evidence.excerpt: what a dead
// letter may hold. The dead-letter table has no content class, so an excerpt
// must never reach it. events itself is not changed.
func stripExcerpts(events []Event) []Event {
	var out []Event
	for i, e := range events {
		if e.Signal == nil || e.Signal.Evidence == nil || e.Signal.Evidence.Excerpt == "" {
			continue
		}
		if out == nil {
			out = append([]Event(nil), events...)
		}
		sig := *e.Signal
		ev := *sig.Evidence
		ev.Excerpt = ""
		sig.Evidence = &ev
		out[i].Signal = &sig
	}
	if out == nil {
		return events
	}
	return out
}

// PostgresExcerptSteps reads the stored step sides from
// elitea_runtime.run_steps, one query per run of the batch.
type PostgresExcerptSteps struct{ DB DB }

const excerptStepsSQL = `
SELECT step_id,
       inputs_object_key, inputs_digest, inputs_size, inputs_truncated, inputs_filtered,
       outputs_object_key, outputs_digest, outputs_size, outputs_truncated, outputs_filtered
  FROM elitea_runtime.run_steps
 WHERE run_id = $1 AND project_id = $2 AND step_id = ANY($3::uuid[])
   AND content_expired_at IS NULL`

// ExcerptStepMetas implements ExcerptSteps.
func (s PostgresExcerptSteps) ExcerptStepMetas(ctx context.Context, keys []securitysignal.StepKey) (map[securitysignal.StepKey]ExcerptStepMeta, error) {
	type runKey struct {
		project int64
		run     string
	}
	runs := map[runKey][]uuid.UUID{}
	var order []runKey
	for _, k := range keys {
		r := runKey{k.ProjectID.Int64(), k.RunID}
		if _, seen := runs[r]; !seen {
			order = append(order, r)
		}
		runs[r] = append(runs[r], k.StepID)
	}
	out := map[securitysignal.StepKey]ExcerptStepMeta{}
	for _, r := range order {
		rows, err := s.DB.Query(ctx, excerptStepsSQL, r.run, r.project, runs[r])
		if err != nil {
			return nil, fmt.Errorf("read the excerpt steps: %w", err)
		}
		for rows.Next() {
			var (
				id                      uuid.UUID
				inKey, outKey           *string
				inDigest, outDigest     []byte
				inSize, outSize         *int64
				inTrunc, outTrunc       bool
				inFiltered, outFiltered bool
			)
			if err := rows.Scan(&id, &inKey, &inDigest, &inSize, &inTrunc, &inFiltered, &outKey, &outDigest, &outSize, &outTrunc, &outFiltered); err != nil {
				rows.Close()
				return nil, fmt.Errorf("read the excerpt steps: %w", err)
			}
			put := func(side string, key *string, digest []byte, size *int64, truncated, filtered bool) {
				if key == nil || *key == "" || digest == nil {
					return
				}
				m := ExcerptStepMeta{ObjectKey: *key, Digest: digest, Truncated: truncated, Filtered: filtered}
				if size != nil {
					m.Size = *size
				}
				out[securitysignal.StepKey{ProjectID: objectids.ProjectIDFromInt64(r.project), RunID: r.run, StepID: id, Side: side}] = m
			}
			put(securitysignal.SideInputs, inKey, inDigest, inSize, inTrunc, inFiltered)
			put(securitysignal.SideOutputs, outKey, outDigest, outSize, outTrunc, outFiltered)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("read the excerpt steps: %w", err)
		}
	}
	return out, nil
}

// PostgresExcerptSwitches reads the project switches from
// elitea_runtime.security_signal_project_content (shared 0383).
type PostgresExcerptSwitches struct{ DB DB }

const excerptSwitchesSQL = `
SELECT project_id FROM elitea_runtime.security_signal_project_content
 WHERE project_id = ANY($1::bigint[]) AND excerpt_enabled`

// ExcerptEnabled implements ProjectExcerptSwitches.
func (s PostgresExcerptSwitches) ExcerptEnabled(ctx context.Context, projectIDs []objectids.ProjectID) (map[objectids.ProjectID]bool, error) {
	numbers := make([]int64, len(projectIDs))
	for i, id := range projectIDs {
		numbers[i] = id.Int64()
	}
	rows, err := s.DB.Query(ctx, excerptSwitchesSQL, numbers)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, err
	}
	out := make(map[objectids.ProjectID]bool, len(ids))
	for _, id := range ids {
		out[objectids.ProjectIDFromInt64(id)] = true
	}
	return out, nil
}

// LateStepContent is a StepContentReader set after boot: the audit export
// starts before the object store is built. Until Set, every read fails and
// an excerpt candidate gets the unreadable label.
type LateStepContent struct {
	reader atomic.Pointer[StepContentReader]
}

// Set installs the reader; nil leaves it unset.
func (l *LateStepContent) Set(r StepContentReader) {
	if r != nil {
		l.reader.Store(&r)
	}
}

// Get implements StepContentReader.
func (l *LateStepContent) Get(ctx context.Context, key string) ([]byte, error) {
	r := l.reader.Load()
	if r == nil {
		return nil, errors.New("auditexport: step content storage is not configured")
	}
	return (*r).Get(ctx, key)
}
