package securitysignal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"go.opentelemetry.io/otel/metric"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// CanonicalForm names the chained form of a ledger row written after the
// switch to GUIDs (ADR-0068): it hashes the GUID of the project. It is the
// first field of every canonical document, so a later form is told apart.
const CanonicalForm = "elitea.security_signal.v2"

// LegacyCanonicalForm names the chained form of a row written before the
// switch: it hashes the project number. Such a row is never rewritten, and the
// verifier reads it as it was chained.
const LegacyCanonicalForm = "elitea.security_signal.v1"

// PlatformPartition is the partition of a signal with no project, a derived
// signal that spans projects and every platform.* signal: the nil GUID.
const PlatformPartition = "00000000-0000-0000-0000-000000000000"

// LegacyPlatformPartition is the platform partition of the chain that the
// switch closed (project number 0). Nothing is appended to it any more.
const LegacyPlatformPartition = "0"

// PartitionFor is the chain partition of a project: the lower-case GUID of its
// id, or the nil GUID (PlatformPartition) for no project.
func PartitionFor(projectID objectids.ProjectID) string {
	return projectID.String()
}

// IsPlatformPartition reports the platform partition of either chain: the nil
// GUID, or the number "0" of the chain the switch closed.
func IsPlatformPartition(partition string) bool {
	return partition == PlatformPartition || partition == LegacyPlatformPartition
}

// Actor is who the signal is about. For a person (type "user" or
// "principal") ID is a surrogate that the subjects table issued, never a
// user id or an email (ADR-0058 decision 7, subjects.go).
type Actor struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	// Role is "subject" (the actor did the thing) or "affected" (the
	// actor's run met the thing).
	Role string `json:"role,omitempty"`
}

// Target is what the signal is about: an agent and its release, or a
// person (type "user": the account that received a membership), whose ID is
// a surrogate the subjects table issued, never a user id.
type Target struct {
	Type      string `json:"type,omitempty"`
	ID        string `json:"id,omitempty"`
	ReleaseID string `json:"release_id,omitempty"`
}

// Correlation ties the signal to a run and a trace.
type Correlation struct {
	// CorrelationID is the execution id.
	CorrelationID  string `json:"correlation_id,omitempty"`
	ConversationID string `json:"conversation_id,omitempty"`
	TraceID        string `json:"trace_id,omitempty"`
}

// Signal is the signal object of the envelope (ADR-0058 decision 1), as the
// ledger chains it. Its JSON names are the envelope's.
type Signal struct {
	Type            string            `json:"type"`
	TaxonomyVersion string            `json:"taxonomy_version"`
	Category        string            `json:"category"`
	Severity        Severity          `json:"severity"`
	DefaultSeverity Severity          `json:"default_severity,omitempty"`
	Confidence      Confidence        `json:"confidence,omitempty"`
	Disposition     Disposition       `json:"disposition,omitempty"`
	Detector        *SignalDetector   `json:"detector,omitempty"`
	Provenance      *SignalProvenance `json:"provenance,omitempty"`
	Locator         *SignalLocator    `json:"locator,omitempty"`
	Attribution     string            `json:"attribution,omitempty"`
	Labels          []string          `json:"labels,omitempty"`
	Count           int64             `json:"count,omitempty"`
	FirstSeen       string            `json:"first_seen,omitempty"`
	LastSeen        string            `json:"last_seen,omitempty"`
	Folded          []string          `json:"folded,omitempty"`
	DedupKey        string            `json:"dedup_key,omitempty"`
	Origin          string            `json:"origin,omitempty"`
	Evidence        *SignalEvidence   `json:"evidence,omitempty"`
	// API is the route template or the operation a refused call named
	// (OCSF api of API Activity, ADR-0058 decision 1): the Name grammar,
	// never a full URL. Optional and additive (#2366): a row without it
	// chains the bytes it always did.
	API string `json:"api,omitempty"`
	// SrcEndpoint is where a refused call came from (OCSF src_endpoint).
	// Optional and additive (#2366).
	SrcEndpoint *SignalEndpoint `json:"src_endpoint,omitempty"`
}

// SignalEndpoint is the source of a refused call. SvcName names the calling
// workload of an internal call, from the closed set SourceServices. It is
// an object so that later members (the exported form of an outside
// caller's address, #2365) are additive and need no new envelope version.
type SignalEndpoint struct {
	SvcName string `json:"svc_name,omitempty"`
}

// SourceServices are the workloads signal.src_endpoint.svc_name may name.
var SourceServices = []string{
	"elitea-main", "elitea-worker", "elitea-llm-gateway", "elitea-scheduler",
	"elitea-egress-proxy", "elitea-subapp-host",
}

// SignalDetector is the detector of a signal.
type SignalDetector struct {
	Component string `json:"component"`
	Name      string `json:"name"`
	Type      string `json:"type"`
}

// SignalProvenance is where the content of a signal came from. Author is a
// subject surrogate; Digest is a keyed digest.
type SignalProvenance struct {
	Kind         string `json:"kind"`
	Toolkit      string `json:"toolkit,omitempty"`
	MCPServer    string `json:"mcp_server,omitempty"`
	DocumentID   string `json:"document_id,omitempty"`
	URLHost      string `json:"url_host,omitempty"`
	Author       string `json:"author,omitempty"`
	SelfSupplied *bool  `json:"self_supplied,omitempty"`
	Digest       string `json:"digest,omitempty"`
	Claimed      *bool  `json:"claimed,omitempty"`
}

// SignalLocator is the content-free locator of a matched span.
type SignalLocator struct {
	StepRef   string `json:"step_ref,omitempty"`
	PartIndex *int   `json:"part_index,omitempty"`
	ByteStart *int   `json:"byte_start,omitempty"`
	ByteEnd   *int   `json:"byte_end,omitempty"`
}

// SignalEvidence is the digest of a whole stored artifact and its reference.
type SignalEvidence struct {
	Digest string `json:"digest,omitempty"`
	Ref    string `json:"ref,omitempty"`
}

// Entry is one signal to append. Ingest (E0.4) builds it: it has already
// checked the type against the registry, resolved the owning project and
// replaced the actor by a surrogate.
type Entry struct {
	EventID string
	Time    time.Time
	// ProjectID owns the signal; 0 is the platform partition.
	ProjectID   objectids.ProjectID
	Actor       Actor
	Target      *Target
	Correlation *Correlation
	// ClientKeyDigest is the keyed digest of the client key; it is chained.
	ClientKeyDigest string
	// ClientKey is the clear client key; a side column, not chained.
	ClientKey string
	// ClientKeyPrefixDigest is the keyed digest of the level above the
	// client key (the /24 of an IPv4 key, the /48 of an IPv6 one;
	// browserauth.ClientKeyLevelsOf), for the rules that key on both levels
	// (ADR-0058 decision 5, E2.8). It equals ClientKeyDigest when the key
	// already is that prefix. Neither stored nor chained: ingest computes it
	// for the rule counters only. Empty when the key has no upper level.
	ClientKeyPrefixDigest string
	Signal                Signal
}

// Canonical is the chained form of a ledger row written after the switch:
// what the hash covers. Field order is the JSON order and is part of the form.
// ProjectGUID is the lower-case GUID text of the project, the nil GUID for the
// platform.
type Canonical struct {
	Form            string       `json:"form"`
	Partition       string       `json:"partition"`
	Epoch           int64        `json:"epoch"`
	PartitionSeq    int64        `json:"partition_seq"`
	EventID         string       `json:"event_id"`
	Time            string       `json:"time"`
	ProjectGUID     string       `json:"project_guid"`
	Actor           Actor        `json:"actor"`
	Target          *Target      `json:"target,omitempty"`
	Correlation     *Correlation `json:"correlation,omitempty"`
	ClientKeyDigest string       `json:"client_key_digest,omitempty"`
	Signal          Signal       `json:"signal"`
}

// LegacyCanonical is the chained form of a ledger row written before the
// switch (LegacyCanonicalForm): the project is a number, 0 for the platform.
// Nothing writes it any more; the verifier and the readers decode it.
type LegacyCanonical struct {
	Form            string       `json:"form"`
	Partition       string       `json:"partition"`
	Epoch           int64        `json:"epoch"`
	PartitionSeq    int64        `json:"partition_seq"`
	EventID         string       `json:"event_id"`
	Time            string       `json:"time"`
	ProjectID       int64        `json:"project_id"`
	Actor           Actor        `json:"actor"`
	Target          *Target      `json:"target,omitempty"`
	Correlation     *Correlation `json:"correlation,omitempty"`
	ClientKeyDigest string       `json:"client_key_digest,omitempty"`
	Signal          Signal       `json:"signal"`
}

// DecodedCanonical is a chained form of either generation, decoded. ProjectGUID
// is set for the form of a row after the switch, and ProjectNumber for the form
// before it (and then ProjectGUID is empty): a number names no GUID, so a reader
// that needs one asks the mapping of the upgrade, never this type.
type DecodedCanonical struct {
	Form            string
	Partition       string
	Epoch           int64
	PartitionSeq    int64
	EventID         string
	Time            string
	ProjectGUID     string
	ProjectNumber   int64
	Actor           Actor
	Target          *Target
	Correlation     *Correlation
	ClientKeyDigest string
	Signal          Signal
}

// Legacy reports a row chained before the switch.
func (d DecodedCanonical) Legacy() bool { return d.Form == LegacyCanonicalForm }

// ErrUnknownForm is DecodeCanonical on a form of neither generation.
var ErrUnknownForm = errors.New("unknown chained form")

// DecodeCanonical decodes the chained form of a row of the ledger, whichever
// generation wrote it. A link row has its own form (LinkCanonical).
func DecodeCanonical(raw []byte) (DecodedCanonical, error) {
	var head struct {
		Form string `json:"form"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return DecodedCanonical{}, errors.New("the chained form does not decode")
	}
	switch head.Form {
	case CanonicalForm:
		var c Canonical
		if err := json.Unmarshal(raw, &c); err != nil {
			return DecodedCanonical{}, errors.New("the chained form does not decode")
		}
		return DecodedCanonical{Form: c.Form, Partition: c.Partition, Epoch: c.Epoch, PartitionSeq: c.PartitionSeq,
			EventID: c.EventID, Time: c.Time, ProjectGUID: c.ProjectGUID, Actor: c.Actor, Target: c.Target,
			Correlation: c.Correlation, ClientKeyDigest: c.ClientKeyDigest, Signal: c.Signal}, nil
	case LegacyCanonicalForm:
		var c LegacyCanonical
		if err := json.Unmarshal(raw, &c); err != nil {
			return DecodedCanonical{}, errors.New("the chained form does not decode")
		}
		return DecodedCanonical{Form: c.Form, Partition: c.Partition, Epoch: c.Epoch, PartitionSeq: c.PartitionSeq,
			EventID: c.EventID, Time: c.Time, ProjectNumber: c.ProjectID, Actor: c.Actor, Target: c.Target,
			Correlation: c.Correlation, ClientKeyDigest: c.ClientKeyDigest, Signal: c.Signal}, nil
	}
	return DecodedCanonical{}, fmt.Errorf("%w %q", ErrUnknownForm, head.Form)
}

// Row is one stored ledger row.
type Row struct {
	ID           int64
	Partition    string
	Epoch        int64
	PartitionSeq int64
	EventID      string
	Canonical    []byte
	PrevHash     securityaudit.Hash
	Hash         securityaudit.Hash
	RecordedAt   time.Time
}

// ErrNoTransaction refuses an append outside a transaction.
var ErrNoTransaction = errors.New("security signal append requires a transaction")

// ErrInvalidEntry refuses an entry that does not fit the ledger. Its text
// names the field, never the value.
var ErrInvalidEntry = errors.New("security signal entry is invalid")

// ErrDuplicateEvent reports an event id the ledger already holds. The
// transaction is aborted; ingest (E0.4) checks for the event id first.
var ErrDuplicateEvent = errors.New("security signal event id is already stored")

// ErrAppendFailed wraps every database failure of an append.
var ErrAppendFailed = errors.New("security signal append failed")

// timeLayout is the canonical time: UTC, six fractional digits (the
// precision of timestamptz), so
// the same instant always gives the same bytes.
const timeLayout = "2006-01-02T15:04:05.000000Z"

// maxCanonicalBytes is the ledger column's bound.
const maxCanonicalBytes = 65536

func (e Entry) validate() error {
	bad := func(field string) error { return fmt.Errorf("%w: %s", ErrInvalidEntry, field) }
	if _, err := uuid.Parse(e.EventID); err != nil {
		return bad("event_id")
	}
	if e.Time.IsZero() {
		return bad("time")
	}
	s := e.Signal
	if len(s.Type) > maxTypeName || !typeNamePattern.MatchString(s.Type) {
		return bad("signal.type")
	}
	if s.Type == "platform.sink_test" {
		// The sink test event is sent to one sink and is never a ledger
		// row (ADR-0058 decision 1).
		return bad("signal.type (platform.sink_test is not stored)")
	}
	if category, _, _ := strings.Cut(s.Type, "."); s.Category != category {
		return bad("signal.category")
	}
	if strings.TrimSpace(s.TaxonomyVersion) == "" || len(s.TaxonomyVersion) > 32 {
		return bad("signal.taxonomy_version")
	}
	if !s.Severity.Valid() {
		return bad("signal.severity")
	}
	if s.DefaultSeverity != "" && !s.DefaultSeverity.Valid() {
		return bad("signal.default_severity")
	}
	if s.Disposition != "" && !s.Disposition.Valid() {
		return bad("signal.disposition")
	}
	if s.Confidence != "" && !s.Confidence.Valid() {
		return bad("signal.confidence")
	}
	if s.Category == "platform" && !e.ProjectID.IsZero() {
		// Every platform.* signal belongs to the platform partition
		// (ADR-0058 decision 4, "Which project owns a signal").
		return bad("project_id (a platform signal belongs to the platform partition)")
	}
	if !actorTypes[e.Actor.Type] {
		return bad("actor.type")
	}
	if personActor(e.Actor.Type) {
		// A person is named by an issued surrogate only; Append checks
		// that the subjects table issued it.
		if !surrogateForm(e.Actor.ID) {
			return bad("actor.id (a person is named by a subject surrogate)")
		}
	} else if e.Actor.ID == "" || !notAPersonsIdentity(e.Actor.Type, e.Actor.ID) {
		return bad("actor.id")
	}
	if t := e.Target; t != nil && personActor(t.Type) && !surrogateForm(t.ID) {
		return bad("target.id (a person is named by a subject surrogate)")
	}
	if p := s.Provenance; p != nil {
		if p.Author != "" && !surrogateForm(p.Author) {
			return bad("signal.provenance.author (a subject surrogate)")
		}
		if p.Digest != "" && !keyedShaped(p.Digest) {
			return bad("signal.provenance.digest (a keyed digest)")
		}
	}
	if ev := s.Evidence; ev != nil && ev.Digest != "" && !keyedShaped(ev.Digest) {
		return bad("signal.evidence.digest (a keyed digest)")
	}
	if s.API != "" && !RouteShaped(s.API) {
		if norm, ok := Name(s.API); !ok || norm != s.API {
			return bad("signal.api")
		}
	}
	if ep := s.SrcEndpoint; ep != nil && !slices.Contains(SourceServices, ep.SvcName) {
		return bad("signal.src_endpoint.svc_name")
	}
	if s.DedupKey != "" && !keyedShaped(s.DedupKey) {
		return bad("signal.dedup_key (a keyed digest)")
	}
	if e.ClientKeyDigest != "" && !keyedShaped(e.ClientKeyDigest) {
		return bad("client_key_digest (a keyed digest)")
	}
	if e.ClientKeyPrefixDigest != "" && !keyedShaped(e.ClientKeyPrefixDigest) {
		return bad("client key prefix digest (a keyed digest)")
	}
	if c := e.Correlation; c != nil {
		if c.ConversationID != "" {
			if _, err := uuid.Parse(c.ConversationID); err != nil {
				return bad("correlation.conversation_id")
			}
		}
		if len(c.CorrelationID) > 128 {
			return bad("correlation.correlation_id")
		}
	}
	if len(e.ClientKey) > 64 {
		return bad("client_key")
	}
	return nil
}

// normalized gives every value the one form the database stores, so the
// chained form and the queryable columns agree byte for byte: ids in their
// lower-case hyphenated form, the time in UTC at the microsecond precision of
// timestamptz. validate has accepted the ids.
func (e Entry) normalized() Entry {
	e.EventID = uuid.MustParse(e.EventID).String()
	e.Time = e.Time.UTC().Truncate(time.Microsecond)
	if e.Correlation != nil {
		c := *e.Correlation
		if c.ConversationID != "" {
			c.ConversationID = uuid.MustParse(c.ConversationID).String()
		}
		e.Correlation = &c
	}
	return e
}

// actorTypes is the closed set of actor.type of elitea.audit.v1.
var actorTypes = map[string]bool{"user": true, "principal": true, "agent": true, "system": true, "unknown": true}

// personActor reports an actor type that names a person, whose id must be a
// subject surrogate (ADR-0058 decision 7).
func personActor(actorType string) bool { return actorType == "user" || actorType == "principal" }

// notAPersonsIdentity refuses, in the id of an actor that is not a person,
// the shapes a person's identity has in this platform: the chained form can
// never be corrected or erased, so such a value must not get in. An email is
// refused for every type. A bare number is refused for a system or unknown
// actor, where it could only be a user id; an agent's id is the GUID of its
// application (a row of the chain before the switch holds the number), so it
// may be either.
func notAPersonsIdentity(actorType, id string) bool {
	if strings.Contains(id, "@") || len(id) > 128 {
		return false
	}
	if actorType == "agent" {
		return true
	}
	if _, err := strconv.ParseUint(id, 10, 64); err == nil {
		return false
	}
	return true
}

// subjectSurrogates are the values of e that must be surrogates the
// subjects table issued: a person actor's id, a person target's id and the
// provenance author.
func (e Entry) subjectSurrogates() []subjectField {
	var out []subjectField
	if personActor(e.Actor.Type) {
		out = append(out, subjectField{"actor.id", e.Actor.ID})
	}
	if t := e.Target; t != nil && personActor(t.Type) {
		out = append(out, subjectField{"target.id", t.ID})
	}
	if p := e.Signal.Provenance; p != nil && p.Author != "" {
		out = append(out, subjectField{"signal.provenance.author", p.Author})
	}
	return out
}

type subjectField struct{ name, surrogate string }

// lockSubjectSQL reads a surrogate's mapping row and holds a share lock on
// it until the append's transaction ends, so between this check and the
// commit the row can be neither deleted (erasure) nor marked
// erasure_pending: FOR SHARE conflicts with both, where FOR KEY SHARE would
// let the marker's UPDATE through.
const lockSubjectSQL = `
SELECT erasure_pending FROM elitea_runtime.security_signal_subjects
 WHERE surrogate = $1::text::uuid FOR SHARE`

// checkSubjects refuses a subject field whose surrogate the subjects table
// did not issue (ErrInvalidEntry), or whose mapping is kept only for a
// legal hold (ErrSubjectErasurePending, which ingest handles).
func checkSubjects(ctx context.Context, tx pgx.Tx, e Entry) error {
	for _, f := range e.subjectSurrogates() {
		var pending bool
		err := tx.QueryRow(ctx, lockSubjectSQL, f.surrogate).Scan(&pending)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: %s (not a surrogate the subjects table issued)", ErrInvalidEntry, f.name)
		}
		if err != nil {
			return fmt.Errorf("%w: check subject: %w", ErrAppendFailed, err)
		}
		if pending {
			return fmt.Errorf("%w: %s", ErrSubjectErasurePending, f.name)
		}
	}
	return nil
}

// canonical is the chained form of e at one chain position.
func (e Entry) canonical(partition string, epoch, partitionSeq int64) ([]byte, error) {
	raw, err := json.Marshal(Canonical{
		Form: CanonicalForm, Partition: partition, Epoch: epoch, PartitionSeq: partitionSeq,
		EventID: e.EventID, Time: e.Time.Format(timeLayout),
		ProjectGUID: e.ProjectID.String(), Actor: e.Actor, Target: e.Target, Correlation: e.Correlation,
		ClientKeyDigest: e.ClientKeyDigest, Signal: e.Signal,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: canonical form: %w", ErrInvalidEntry, err)
	}
	if len(raw) > maxCanonicalBytes {
		return nil, fmt.Errorf("%w: canonical form is larger than %d bytes", ErrInvalidEntry, maxCanonicalBytes)
	}
	return raw, nil
}

// createHeadSQL creates the partition head on first use; lockHeadSQL then
// locks it. Two first writers of a partition both insert-or-skip and then
// serialise on the row lock, so neither reads last_seq 0 twice. Unlike ON
// CONFLICT DO UPDATE, an existing head gets no extra row version per append.
//
// The head of a partition that an old one was closed to (the switch, shared
// 0433) starts at the hash of the closure record of the old partition, so the
// first row of the new chain is chained over the last row of the old one and the
// verifier checks the join (verify.go, checkJoin). The platform partition
// follows the old partition "0"; a project's GUID follows the partition of its
// number. A partition with no closed predecessor starts at the zero hash.
//
// createHeadGuardSQL is run first: a new GUID head is refused (false) while an old
// head is still open, or when the old head closed to it has no closure record. The
// new chain would start at the zero hash and the join to the old chain would be
// lost for good.
const createHeadGuardSQL = `
SELECT EXISTS (SELECT 1 FROM elitea_runtime.security_signal_heads WHERE partition = $1::text)
    OR NOT (
        EXISTS (SELECT 1 FROM elitea_runtime.security_signal_heads o
                 WHERE o.partition ~ '^(0|[1-9][0-9]{0,18})$' AND o.closed_to IS NULL)
        OR EXISTS (SELECT 1 FROM elitea_runtime.security_signal_heads o
                    WHERE o.closed_to = $1::text
                      AND NOT EXISTS (SELECT 1 FROM elitea_runtime.security_signal_chain_closures c WHERE c.partition = o.partition)))`

const createHeadSQL = `
INSERT INTO elitea_runtime.security_signal_heads (partition, last_hash)
SELECT $1::text, coalesce((
    SELECT c.last_hash
      FROM elitea_runtime.security_signal_heads AS o
      JOIN elitea_runtime.security_signal_chain_closures AS c ON c.partition = o.partition
     WHERE o.closed_to = $1::text AND (o.partition = '0') = ($1::text = '` + PlatformPartition + `')
     LIMIT 1), decode(repeat('00', 32), 'hex'))
ON CONFLICT (partition) DO NOTHING`

// errOldChainNotClosed is the refusal of a new head over an old chain that the
// switch has not closed.
var errOldChainNotClosed = errors.New("an old signal chain is not closed to this partition")

// createHead creates the head of the partition on first use (createHeadSQL), after
// the guard of createHeadGuardSQL.
func createHead(ctx context.Context, tx pgx.Tx, partition string) error {
	var ok bool
	if err := tx.QueryRow(ctx, createHeadGuardSQL, partition).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return errOldChainNotClosed
	}
	_, err := tx.Exec(ctx, createHeadSQL, partition)
	return err
}

// lockHeadSQL also reads when the open epoch started (the recorded_at of its
// first row, NULL for an empty epoch) and the database clock, for the
// rotation rule of epoch.go. Both times come from the database, which also
// stamps recorded_at, so a replica whose own clock is off neither rotates on
// every append nor never.
const lockHeadSQL = `
SELECT h.epoch, h.last_seq, h.last_hash,
       (SELECT s.recorded_at FROM elitea_runtime.security_signals AS s
         WHERE s.partition = h.partition AND s.epoch = h.epoch AND s.partition_seq = 1),
       clock_timestamp()
  FROM elitea_runtime.security_signal_heads AS h
 WHERE h.partition = $1 FOR UPDATE OF h`

// rotateHeadSQL moves the head to an empty next epoch, the one move besides
// a one-row advance that the head guard of shared 0294 admits. The link row
// is appended right after it, in the same transaction, as an ordinary
// one-row advance.
const rotateHeadSQL = `
UPDATE elitea_runtime.security_signal_heads
   SET epoch = epoch + 1, last_seq = 0, last_hash = decode(repeat('00', 32), 'hex'),
       updated_at = clock_timestamp()
 WHERE partition = $1 AND epoch = $2`

// insertSignalSQL appends the row and moves the head in one statement. A row
// after the switch has project_guid and no project number (shared 0433).
// Columns 16 to 20 are the legal hold keys (hold.go, shared 0308 and 0433);
// the last is trace_id, the queryable copy of correlation.trace_id outside the
// chained form (shared 0323, ADR-0058 E8.24).
const insertSignalSQL = `
WITH appended AS (
    INSERT INTO elitea_runtime.security_signals
        (partition, epoch, partition_seq, event_id, project_guid, signal_type, category, severity,
         occurred_at, conversation_id, execution_id, canonical, prev_hash, hash, client_key,
         actor_surrogate, target_surrogate, author_surrogate, agent_guid, actor_agent_guid, trace_id)
    VALUES ($1, $2, $3, $4::text::uuid, $5::text::uuid, $6, $7, $8, $9, $10::text::uuid, $11, $12, $13, $14, $15,
            $16::text::uuid, $17::text::uuid, $18::text::uuid, $19::text::uuid, $20::text::uuid, $21)
    RETURNING id, recorded_at
), moved AS (
    UPDATE elitea_runtime.security_signal_heads
       SET last_seq = $3, last_hash = $14, updated_at = clock_timestamp()
     WHERE partition = $1 AND epoch = $2 AND last_seq = $3::bigint - 1
    RETURNING 1
)
SELECT appended.id, appended.recorded_at, (SELECT count(*) FROM moved)
  FROM appended`

// lockPartitionHead creates and locks a partition's head row, as Append
// does first, without appending. Coalescing (E0.5a) takes it before a window
// row, so every writer locks a partition head before any window row and a
// fold never waits on a window while holding nothing an append needs. The
// lock is held until the caller's transaction ends; a later Append in the
// same transaction locks the row again at no cost.
func (a *Appender) lockPartitionHead(ctx context.Context, tx pgx.Tx, partition string) error {
	started := time.Now()
	err := createHead(ctx, tx, partition)
	if err == nil {
		_, err = tx.Exec(ctx, lockHeadSQL, partition)
	}
	recordHeadLockWait(ctx, a.headLockWait, partition, err, time.Since(started))
	if err != nil {
		return fmt.Errorf("%w: lock partition head: %w", ErrAppendFailed, err)
	}
	return nil
}

// Appender writes ledger rows. Ingest (E0.4) is its only production caller.
type Appender struct {
	headLockWait metric.Float64Histogram
	links        metric.Int64Counter
	// now replaces the database clock in the epoch rotation rule
	// (epoch.go); nil, the production default, uses the database clock.
	now func() time.Time
	// signer signs the epoch link of a rotation (epoch_link.go); nil or a
	// signer with no key writes the link unsigned.
	signer LinkSigner
}

// AppenderConfig builds an Appender.
type AppenderConfig struct {
	// Meter may be nil for the global meter.
	Meter metric.Meter
	// Now is a test clock for the epoch rotation rule; nil means the
	// database clock read under the head lock.
	Now func() time.Time
	// Signer signs epoch links; nil writes every link unsigned.
	Signer LinkSigner
}

// NewAppender builds the appender; meter may be nil for the global meter.
func NewAppender(meter metric.Meter) *Appender {
	return NewAppenderWith(AppenderConfig{Meter: meter})
}

// NewAppenderWithClock is NewAppender with a test clock for the epoch
// rotation rule; nil means the database clock read under the head lock.
func NewAppenderWithClock(meter metric.Meter, now func() time.Time) *Appender {
	return NewAppenderWith(AppenderConfig{Meter: meter, Now: now})
}

// NewAppenderWith builds the appender from cfg.
func NewAppenderWith(cfg AppenderConfig) *Appender {
	return &Appender{headLockWait: newHeadLockWait(cfg.Meter), links: newEpochLinkCounter(cfg.Meter), now: cfg.Now, signer: cfg.Signer}
}

// Append chains e after its partition's head, in the current epoch, inside
// the caller's transaction: one head-row lock, prev_hash, hash, the row and
// the head move. When the open epoch is due to close (EpochRotationDue), the
// head first moves to an empty next epoch, the signed link row that closes
// the old epoch is its partition_seq 1 (epoch_link.go), and the row is
// partition_seq 2, chained from the link. An error means nothing is written, and the caller's transaction must be
// rolled back.
//
// A person actor's id and the provenance author must be surrogates the
// subjects table issued (SurrogateFor); anything else is ErrInvalidEntry.
// A surrogate whose mapping is pending erasure under a legal hold is
// refused with ErrSubjectErasurePending: ingest (E0.4a) owns what happens to
// such a signal and must not drop it silently.
//
// The head lock is held until the caller's transaction ends. A transaction
// that appends to several partitions must lock them in ascending partition
// order, or two such transactions can deadlock: use AppendAll for that.
func (a *Appender) Append(ctx context.Context, tx pgx.Tx, e Entry) (Row, error) {
	if tx == nil {
		return Row{}, ErrNoTransaction
	}
	if err := e.validate(); err != nil {
		return Row{}, err
	}
	e = e.normalized()
	if err := checkSubjects(ctx, tx, e); err != nil {
		return Row{}, err
	}
	partition := PartitionFor(e.ProjectID)
	var (
		epoch, lastSeq int64
		lastHash       []byte
		epochStart     *time.Time
		dbNow          time.Time
	)
	started := time.Now()
	err := createHead(ctx, tx, partition)
	if err == nil {
		err = tx.QueryRow(ctx, lockHeadSQL, partition).Scan(&epoch, &lastSeq, &lastHash, &epochStart, &dbNow)
	}
	recordHeadLockWait(ctx, a.headLockWait, partition, err, time.Since(started))
	if err != nil {
		return Row{}, fmt.Errorf("%w: lock partition head: %w", ErrAppendFailed, err)
	}
	if len(lastHash) != len(securityaudit.Hash{}) {
		return Row{}, fmt.Errorf("%w: partition head hash has length %d", ErrAppendFailed, len(lastHash))
	}
	var prev securityaudit.Hash
	copy(prev[:], lastHash)
	now := dbNow
	if a.now != nil {
		now = a.now()
	}
	if lastSeq > 0 && epochStart != nil && EpochRotationDue(partition, *epochStart, now) {
		link, signed, err := a.rotate(ctx, tx, partition, epoch, lastSeq, prev, now)
		if err != nil {
			return Row{}, err
		}
		// Counted at write: the caller owns the transaction, so a rollback
		// that undoes the rotation (and the next append's retry) counts
		// again. The idle rotator counts after its own commit.
		countEpochLink(ctx, a.links, partition, signed)
		epoch, lastSeq, prev = link.Epoch, link.PartitionSeq, link.Hash
	}

	seq := lastSeq + 1
	canonical, err := e.canonical(partition, epoch, seq)
	if err != nil {
		return Row{}, err
	}
	hash := securityaudit.ChainHash(prev, canonical)
	row := Row{
		Partition: partition, Epoch: epoch, PartitionSeq: seq, EventID: e.EventID,
		Canonical: canonical, PrevHash: prev, Hash: hash,
	}
	var conversationID, executionID, traceID *string
	if c := e.Correlation; c != nil {
		if c.ConversationID != "" {
			conversationID = &c.ConversationID
		}
		if c.CorrelationID != "" {
			executionID = &c.CorrelationID
		}
		// Ingest has checked the id (grammar.go TraceID); one that is not a
		// W3C trace id is never copied (the column's CHECK would refuse the
		// whole append), and the chained form keeps what it was given.
		if id, ok := TraceID(c.TraceID); ok {
			traceID = &id
		}
	}
	var clientKey *string
	if e.ClientKey != "" {
		clientKey = &e.ClientKey
	}
	var moved int64
	args := append([]any{
		partition, epoch, seq, row.EventID, e.ProjectID.String(), e.Signal.Type, e.Signal.Category,
		string(e.Signal.Severity), e.Time, conversationID, executionID, canonical,
		prev[:], hash[:], clientKey,
	}, holdKeysOf(e.Actor, e.Target, e.Signal.Provenance).args()...)
	args = append(args, traceID)
	err = tx.QueryRow(ctx, insertSignalSQL, args...).Scan(&row.ID, &row.RecordedAt, &moved)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "security_signals_event_id_key" {
			return Row{}, ErrDuplicateEvent
		}
		return Row{}, fmt.Errorf("%w: insert signal: %w", ErrAppendFailed, err)
	}
	if moved != 1 {
		// The head moved under a lock this transaction holds: only a writer
		// that bypassed the head lock does that. Fail; never fork a chain.
		return Row{}, fmt.Errorf("%w: partition head moved during the append", ErrAppendFailed)
	}
	return row, nil
}

// AppendAll appends several entries in one transaction, locking their
// partitions in ascending order (the partition text) so that two batches over the
// same partitions never deadlock. Entries of one partition keep their input
// order. The rows are returned in input order.
func (a *Appender) AppendAll(ctx context.Context, tx pgx.Tx, entries []Entry) ([]Row, error) {
	order := make([]int, len(entries))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(i, j int) bool {
		return PartitionFor(entries[order[i]].ProjectID) < PartitionFor(entries[order[j]].ProjectID)
	})
	rows := make([]Row, len(entries))
	for _, i := range order {
		row, err := a.Append(ctx, tx, entries[i])
		if err != nil {
			return nil, err
		}
		rows[i] = row
	}
	return rows, nil
}

// rotate closes epoch of partition (head prev at lastSeq) under the head
// lock the caller holds: it moves the head to an empty next epoch and
// appends the link row there as partition_seq 1, in the caller's
// transaction. The returned row is the link row, and signed reports whether
// it carries a signature; the caller counts it. A missing signing key
// writes the link unsigned; it never fails the rotation.
func (a *Appender) rotate(ctx context.Context, tx pgx.Tx, partition string, epoch, lastSeq int64, prev securityaudit.Hash, at time.Time) (Row, bool, error) {
	tag, err := tx.Exec(ctx, rotateHeadSQL, partition, epoch)
	if err != nil {
		return Row{}, false, fmt.Errorf("%w: rotate the partition epoch: %w", ErrAppendFailed, err)
	}
	if tag.RowsAffected() != 1 {
		return Row{}, false, fmt.Errorf("%w: partition head moved during the epoch rotation", ErrAppendFailed)
	}
	next := epoch + 1
	link, signed := buildEpochLink(a.signer, partition, epoch, next, prev, lastSeq)
	at = at.UTC().Truncate(time.Microsecond)
	canonical, eventID, err := linkCanonical(partition, next, at, link)
	if err != nil {
		return Row{}, false, err
	}
	hash := securityaudit.ChainHash(securityaudit.ZeroHash, canonical)
	row := Row{
		Partition: partition, Epoch: next, PartitionSeq: 1, EventID: eventID,
		Canonical: canonical, PrevHash: securityaudit.ZeroHash, Hash: hash,
	}
	var moved int64
	// A link names nobody: its hold keys are NULL.
	args := append([]any{
		partition, next, int64(1), eventID, partition, EpochLinkType, epochLinkCategory,
		string(SeverityInfo), at, nil, nil, canonical,
		securityaudit.ZeroHash[:], hash[:], nil,
	}, HoldKeys{}.args()...)
	// A link belongs to no request: no trace id.
	args = append(args, nil)
	err = tx.QueryRow(ctx, insertSignalSQL, args...).Scan(&row.ID, &row.RecordedAt, &moved)
	if err != nil {
		return Row{}, false, fmt.Errorf("%w: insert the epoch link: %w", ErrAppendFailed, err)
	}
	if moved != 1 {
		return Row{}, false, fmt.Errorf("%w: partition head moved during the epoch link", ErrAppendFailed)
	}
	return row, signed, nil
}

// NilGUIDSQL is the nil GUID as an SQL literal: the platform's project.
const NilGUIDSQL = `'00000000-0000-0000-0000-000000000000'::uuid`

// RowProjectSQL is the SQL expression of the project GUID that a stored
// signal row belongs to, for the row of table alias alias: a row of the new
// form holds it in project_guid, and a row of the old form belongs to the old
// partition that the switch closed to its GUID (the nil GUID for the platform
// and for a project the switch found gone). A row of an old partition that is
// not closed yet (before the switch) has no GUID, and answers the nil GUID.
func RowProjectSQL(alias string) string {
	return "COALESCE(" + alias + ".project_guid, (SELECT h.closed_to::uuid FROM elitea_runtime.security_signal_heads h WHERE h.partition = " +
		alias + ".partition), " + NilGUIDSQL + ")"
}
