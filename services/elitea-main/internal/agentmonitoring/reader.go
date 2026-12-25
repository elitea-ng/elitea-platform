package agentmonitoring

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"strconv"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/excerpt/mask"
)

// EvaluationSource is the source value of a conversation that an evaluation run
// created itself. Such a conversation is never a real turn (ADR-0040 A1.3).
// Evaluation creates no conversation today; the rule holds for one that does.
const EvaluationSource = "evaluation"

// scanLimit bounds the metadata rows one read counts. The caps cut far below
// it; it only bounds the work of a project with a very long history.
const scanLimit = 5000

// Querier is the part of a pgx connection or transaction that the reader uses.
// Its search path is the project's tenant schema (tenant.BindProject).
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// Request names what one read scores.
type Request struct {
	// ApplicationID is the watched agent and VersionID the version whose
	// answers the run scores. A turn that another version answered, or that
	// no version is recorded for, is not eligible.
	ApplicationID objectids.ApplicationID
	VersionID     objectids.ApplicationVersionID
	// RunID seeds the sampler: the same run id gives the same sample.
	RunID objectids.ObjectID
	// Now is the time of the read; the look-back window ends here.
	Now time.Time
	// Caps are the caps the project runs under (Tighten of the platform's).
	Caps Caps
}

// Turn is one chat turn as the judge may see it: MASKED text only. It holds no
// user id and no mapping from Label to a person.
type Turn struct {
	ConversationID    objectids.ConversationID
	ConversationUUID  string
	QuestionGroupUUID string
	ResponseGroupUUID string
	// Label is "User 1": local to one read, with no stored mapping.
	Label string
	// Question and Answer are masked. Answer is empty when Error is set.
	Question string
	Answer   string
	// Error is true when the response ended in an error; the turn then has
	// no answer text.
	Error              bool
	AnsweringVersionID objectids.ApplicationVersionID
	AnsweringReleaseID objectids.ReleaseID
	// Digest is the sha256 of the masked question and answer.
	Digest [sha256.Size]byte
}

// Sample is what Read returns.
type Sample struct {
	Turns  []Turn
	Counts Counts
}

// Reader is the turn reader: the only code that reads the text of a stored chat
// message for a purpose other than showing it to a participant (A1.1).
type Reader struct {
	src      source
	log      *slog.Logger
	textRows atomic.Int64
}

// NewReader returns the reader over a tenant-bound connection. A nil logger
// logs nothing. The reader logs counts and reason codes only, never text.
func NewReader(q Querier, log *slog.Logger) *Reader {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Reader{src: &pgSource{q: q}, log: log}
}

// TextRows is the number of message texts the reader has read. It stays zero
// for every read that is refused, which is how a test proves "no read".
func (r *Reader) TextRows() int64 { return r.textRows.Load() }

// Read returns the masked sample of the turns the request names. The consent
// argument is checked first and fails closed: the zero Consent reads nothing
// and returns a Refusal (monitoring.consent_missing or
// monitoring.platform_disabled). Caps outside their hard bounds read nothing
// (monitoring.caps_invalid). Too few turns after the caps and the masker
// return the counts and a Refusal of monitoring.history_too_thin, with no
// turns.
func (r *Reader) Read(ctx context.Context, consent Consent, req Request) (Sample, error) {
	if err := consent.check(); err != nil {
		return Sample{}, err
	}
	if err := req.Caps.Validate(); err != nil {
		return Sample{}, err
	}
	if !req.ApplicationID.Valid() || !req.VersionID.Valid() || !req.RunID.Valid() || req.Now.IsZero() {
		return Sample{}, errors.New("agent monitoring: the request names no agent, version, run or time")
	}

	// A turn written before the consent was granted is never read, whatever
	// the look-back says (A1.2).
	from := req.Now.AddDate(0, 0, -req.Caps.LookbackDays)
	candidates, limited, err := r.src.candidates(ctx, candidateQuery{
		applicationID: req.ApplicationID,
		versionID:     req.VersionID,
		from:          from,
		grantedAt:     consent.GrantedAt,
	})
	if err != nil {
		return Sample{}, fmt.Errorf("agent monitoring: list the eligible turns: %w", err)
	}

	picked, users, counts := sample(candidates, req.Caps, req.RunID)
	counts.ScanLimited = limited

	raw, rowsRead, err := r.src.texts(ctx, picked)
	r.textRows.Add(int64(rowsRead))
	if err != nil {
		return Sample{}, fmt.Errorf("agent monitoring: read the turn texts: %w", err)
	}

	labels := map[objectids.UserID]string{}
	for _, c := range picked {
		if _, ok := labels[c.userKey]; ok {
			continue
		}
		labels[c.userKey] = ""
	}
	next := 1
	for _, user := range users {
		if _, ok := labels[user]; ok {
			labels[user] = "User " + strconv.Itoa(next)
			next++
		}
	}

	turns := make([]Turn, 0, len(picked))
	for _, c := range picked {
		text := raw[c.responseGroupID]
		question, qOK := maskText(text.question)
		answer, aOK := "", true
		if !c.isError {
			answer, aOK = maskText(text.answer)
		}
		if !qOK || !aOK {
			counts.Unmaskable++
			continue
		}
		turn := Turn{
			ConversationID: c.conversationID, ConversationUUID: c.conversationUUID,
			QuestionGroupUUID: c.questionUUID, ResponseGroupUUID: c.responseUUID,
			Label: labels[c.userKey], Question: question, Answer: answer, Error: c.isError,
			AnsweringVersionID: c.versionID, AnsweringReleaseID: c.releaseID,
		}
		turn.Digest = digestOf(question, answer)
		turns = append(turns, turn)
	}
	if counts.Unmaskable > 0 {
		r.log.Warn("agent monitoring left turns out of the sample",
			slog.String("code", string(faults.MonitoringTurnUnmaskable)),
			slog.Int("unmaskable", counts.Unmaskable), slog.String("application_id", req.ApplicationID.String()))
	}
	r.log.Info("agent monitoring read a sample",
		slog.String("application_id", req.ApplicationID.String()), slog.String("version_id", req.VersionID.String()),
		slog.Int("eligible", counts.Eligible), slog.Int("sampled", counts.Sampled), slog.Int("turns", len(turns)))

	if len(turns) < req.Caps.MinTurns {
		return Sample{Counts: counts}, &Refusal{Code: faults.MonitoringHistoryTooThin}
	}
	return Sample{Turns: turns, Counts: counts}, nil
}

// digestOf is the digest of a masked question and answer.
func digestOf(question, answer string) [sha256.Size]byte {
	h := sha256.New()
	h.Write([]byte(question))
	h.Write([]byte{0})
	h.Write([]byte(answer))
	var out [sha256.Size]byte
	copy(out[:], h.Sum(nil))
	return out
}

// TurnRef names a stored turn by the uuids of its two message groups.
type TurnRef struct{ QuestionUUID, ResponseUUID string }

// currentTextsSQL reads the text of settled message groups by uuid, with the
// same item filter and bound as textsSQL. A group that is still streaming, or
// has no text item, or no longer exists, is not returned.
const currentTextsSQL = `
SELECT g.id::text, left(string_agg(t.content, E'\n' ORDER BY i.order_index, i.seq), $2::int)
FROM chat_message_group AS g
JOIN chat_message_items AS i ON i.message_group_id = g.id AND i.item_type = 'text_message'
JOIN chat_messages_text AS t ON t.id = i.id
WHERE g.id = ANY($1::uuid[]) AND NOT g.is_streaming
GROUP BY g.id`

// CurrentDigests returns, keyed by response group uuid, the digest of the
// masked question and answer as they are stored NOW, with the very masking and
// hashing the reader applied when it sampled them. A turn whose answer was
// replaced or edited, whose question was edited, that is streaming again, or
// that can no longer be masked, is absent: the digest the judge saw is not the
// stored text any more. The text stays inside this package.
//
// The caller holds a lock on the response rows (FOR SHARE) that a regenerate
// must take FOR UPDATE, so what this reads is what stays until the caller's
// transaction ends.
func CurrentDigests(ctx context.Context, q Querier, refs []TurnRef) (map[string][sha256.Size]byte, error) {
	out := make(map[string][sha256.Size]byte, len(refs))
	if len(refs) == 0 {
		return out, nil
	}
	ids := make([]string, 0, 2*len(refs))
	for _, ref := range refs {
		ids = append(ids, ref.QuestionUUID, ref.ResponseUUID)
	}
	rows, err := q.Query(ctx, currentTextsSQL, ids, mask.MaxInputBytes+1)
	if err != nil {
		return nil, fmt.Errorf("agent monitoring: read the current texts: %w", err)
	}
	defer rows.Close()
	byGroup := map[string]string{}
	for rows.Next() {
		var uuid, text string
		if err := rows.Scan(&uuid, &text); err != nil {
			return nil, fmt.Errorf("agent monitoring: read the current texts: %w", err)
		}
		byGroup[uuid] = text
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("agent monitoring: read the current texts: %w", err)
	}
	for _, ref := range refs {
		rawQ, okQ := byGroup[ref.QuestionUUID]
		rawA, okA := byGroup[ref.ResponseUUID]
		if !okQ || !okA {
			continue
		}
		question, qOK := maskText(rawQ)
		answer, aOK := maskText(rawA)
		if qOK && aOK {
			out[ref.ResponseUUID] = digestOf(question, answer)
		}
	}
	return out, nil
}

// maskText masks text with the platform masker and reports false when the turn
// must be dropped: the masker fails closed on a text that is over its size
// bound, is not valid UTF-8, or does not settle, by returning the whole text as
// one [secret] token. The reader never sends such a text to a judge.
func maskText(text string) (string, bool) {
	if len(text) > mask.MaxInputBytes || !utf8.ValidString(text) {
		return "", false
	}
	out, _ := mask.Mask(text)
	if out == mask.TokenSecret && text != mask.TokenSecret {
		return "", false
	}
	if again, _ := mask.Mask(out); again != out {
		return "", false
	}
	return out, true
}

// source is where the reader gets its rows. The one implementation is the
// PostgreSQL one below; the tests use a fake.
type source interface {
	candidates(ctx context.Context, q candidateQuery) ([]candidate, bool, error)
	texts(ctx context.Context, picked []candidate) (map[objectids.MessageID]rawTurn, int, error)
}

type candidateQuery struct {
	applicationID   objectids.ApplicationID
	versionID       objectids.ApplicationVersionID
	from, grantedAt time.Time
}

// rawTurn is the stored text of a turn. It is unexported: no code outside this
// file can hold it, and Read masks it before anything leaves the package.
type rawTurn struct{ question, answer string }

type pgSource struct{ q Querier }

// The eligibility of A1.3, in the query and not in application code. The
// answer's version is the one recorded at admission (tenant/0264); a turn with
// no recorded version never matches. The text is not read here, only that a
// text item exists.
const candidatesSQL = `
SELECT conv.id, conv.id::text, q.id, q.id::text, r.id, r.id::text, r.seq, r.created_at,
       CASE WHEN asker.entity_meta ->> 'id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' THEN (asker.entity_meta ->> 'id')::uuid ELSE '00000000-0000-0000-0000-000000000000'::uuid END,
       r.answering_version_id, r.answering_release_id,
       COALESCE(r.meta ->> 'is_error', 'false') = 'true' AS is_error
FROM chat_message_group AS r
JOIN chat_message_group AS q ON q.id = r.reply_to_id AND q.conversation_id = r.conversation_id
JOIN chat_conversations AS conv ON conv.id = r.conversation_id
JOIN chat_participants AS agent ON agent.id = r.author_participant_id
 AND agent.entity_name = 'application'
 AND agent.entity_meta ->> 'id' = $1::uuid::text
JOIN chat_participant_mapping AS agent_member
  ON agent_member.conversation_id = conv.id AND agent_member.participant_id = agent.id
JOIN chat_participants AS asker ON asker.id = q.author_participant_id
 AND asker.entity_name = 'user'
WHERE r.answering_version_id = $2::uuid
  AND NOT r.is_streaming AND NOT q.is_streaming
  AND r.visibility = 'all' AND q.visibility = 'all'
  AND r.created_at >= ($3::timestamptz AT TIME ZONE 'UTC')
  AND r.created_at > ($4::timestamptz AT TIME ZONE 'UTC')
  AND q.created_at > ($4::timestamptz AT TIME ZONE 'UTC')
  AND conv.source IS DISTINCT FROM '` + EvaluationSource + `'
  AND EXISTS (SELECT 1 FROM chat_message_items AS qi JOIN chat_messages_text AS qt ON qt.id = qi.id
              WHERE qi.message_group_id = q.id AND qi.item_type = 'text_message')
  AND (COALESCE(r.meta ->> 'is_error', 'false') = 'true'
       OR EXISTS (SELECT 1 FROM chat_message_items AS ri JOIN chat_messages_text AS rt ON rt.id = ri.id
                  WHERE ri.message_group_id = r.id AND ri.item_type = 'text_message'))
ORDER BY r.created_at DESC, r.seq DESC
LIMIT 5001`

func (s *pgSource) candidates(ctx context.Context, query candidateQuery) ([]candidate, bool, error) {
	rows, err := s.q.Query(ctx, candidatesSQL, query.applicationID, query.versionID, query.from, query.grantedAt)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var out []candidate
	for rows.Next() {
		var c candidate
		var release *objectids.ReleaseID
		var version *objectids.ApplicationVersionID
		if err := rows.Scan(&c.conversationID, &c.conversationUUID, &c.questionGroupID, &c.questionUUID,
			&c.responseGroupID, &c.responseUUID, &c.responseSeq, &c.createdAt, &c.userKey, &version, &release, &c.isError); err != nil {
			return nil, false, err
		}
		if version == nil || !version.Valid() {
			continue
		}
		c.versionID = *version
		if release != nil {
			c.releaseID = *release
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	limited := len(out) > scanLimit
	if limited {
		out = out[:scanLimit]
	}
	return out, limited, nil
}

// textsSQL reads the question and the response text of the picked turns, and
// nothing else: no tool input or output, no context item, no attachment and no
// thinking text (A1.3). Only `text_message` items count. The text is cut at one
// character more than the masker's bound, so a very long text costs bounded
// memory and is dropped as oversize.
const textsSQL = `
SELECT g.id, left(string_agg(t.content, E'\n' ORDER BY i.order_index, i.seq), $2::int)
FROM chat_message_group AS g
JOIN chat_message_items AS i ON i.message_group_id = g.id AND i.item_type = 'text_message'
JOIN chat_messages_text AS t ON t.id = i.id
WHERE g.id = ANY($1::uuid[])
GROUP BY g.id`

func (s *pgSource) texts(ctx context.Context, picked []candidate) (map[objectids.MessageID]rawTurn, int, error) {
	out := make(map[objectids.MessageID]rawTurn, len(picked))
	if len(picked) == 0 {
		return out, 0, nil
	}
	ids := make([]objectids.MessageID, 0, 2*len(picked))
	for _, c := range picked {
		ids = append(ids, c.questionGroupID)
		if !c.isError {
			ids = append(ids, c.responseGroupID)
		}
	}
	rows, err := s.q.Query(ctx, textsSQL, ids, mask.MaxInputBytes+1)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	byGroup := map[objectids.MessageID]string{}
	for rows.Next() {
		var id objectids.MessageID
		var text string
		if err := rows.Scan(&id, &text); err != nil {
			return nil, len(byGroup), err
		}
		byGroup[id] = text
	}
	if err := rows.Err(); err != nil {
		return nil, len(byGroup), err
	}
	for _, c := range picked {
		out[c.responseGroupID] = rawTurn{question: byGroup[c.questionGroupID], answer: byGroup[c.responseGroupID]}
	}
	return out, len(byGroup), nil
}
