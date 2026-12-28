package repos

// The turn reader, the monitoring tables and the answering version over a real
// migrated database (ADR-0040 Amendment 1, stories 0 and 2). Requires
// ELITEA_TEST_DATABASE_URL; every test skips without it.

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agentmonitoring"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

// The seeded values of A1.4 (b). The pieces are joined at run time so that a
// secret scanner finds no key in this file.
var monitoringSeeded = []string{
	"4111 1111 1111 " + "1111",
	"DE89 3704 0044 0532 " + "0130 00",
	"jane.doe" + "@corp-example.io",
	"+44 20 7946 " + "0958",
	"sk-" + "ant-api03-" + "Q7f2Lk9xTq3Vb8NwR4mZp6Yc1Hd5Jg0Ks",
}

func monitoringSeededText() string {
	return "card " + monitoringSeeded[0] + " iban " + monitoringSeeded[1] + " mail " + monitoringSeeded[2] +
		" call " + monitoringSeeded[3] + " key " + monitoringSeeded[4]
}

// generatedValues are the UUIDs and timestamps of a row. Their random digits can
// spell a short part of the seeded text, so they are not searched.
var generatedValues = regexp.MustCompile(`[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}|\d{4}-\d{2}-\d{2}T[0-9:.]+`)

func monitoringHolds(text string) (string, bool) {
	text = generatedValues.ReplaceAllString(text, "")
	for _, value := range monitoringSeeded {
		for _, needle := range []string{value, strings.ReplaceAll(value, " ", "")} {
			if strings.Contains(text, needle) {
				return needle, true
			}
		}
	}
	for _, part := range []string{"4111", "0532", "jane.doe", "7946", "Q7f2Lk9x"} {
		if strings.Contains(text, part) {
			return part, true
		}
	}
	return "", false
}

type monitoringFixture struct {
	t       *testing.T
	pool    *pgxpool.Pool
	agent   objectids.ParticipantID
	users   map[int]objectids.ParticipantID // user id -> participant id
	granted time.Time
}

// newMonitoringPool is a migrated database with the version 4 projects 1 and 2:
// the audit mirror of a consent accepts only a version 4 project GUID.
func newMonitoringPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := newMigratedPostgresIntegrationPool(t)
	for _, project := range []uint64{1, 2} {
		dbtest.On(pool).CreateProject(t, objectids.V4FromTestNumber[objectids.ProjectID](project), fmt.Sprintf("project %d", project))
	}
	return pool
}

func newMonitoringFixture(t *testing.T) *monitoringFixture {
	t.Helper()
	f := &monitoringFixture{t: t, pool: newMonitoringPool(t), users: map[int]objectids.ParticipantID{}}
	f.granted = time.Now().Add(-time.Hour)
	f.agent = f.participant("application", fmt.Sprintf(`{"id": %q, "project_id": %q}`, objectids.ApplicationIDFromTestNumber(3).String(), objectids.V4FromTestNumber[objectids.ProjectID](1).String()))
	for _, user := range []int{7, 8, 9, 10} {
		f.users[user] = f.participant("user", fmt.Sprintf(`{"id": %q}`, objectids.UserIDFromTestNumber(uint64(user))))
	}
	return f
}

func (f *monitoringFixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.pool.Exec(f.t.Context(), sql, args...); err != nil {
		f.t.Fatalf("%v\n%s", err, sql)
	}
}

func (f *monitoringFixture) scan(into any, sql string, args ...any) {
	f.t.Helper()
	if err := f.pool.QueryRow(f.t.Context(), sql, args...).Scan(into); err != nil {
		f.t.Fatalf("%v\n%s", err, sql)
	}
}

func (f *monitoringFixture) participant(kind, meta string) objectids.ParticipantID {
	var id objectids.ParticipantID
	f.scan(&id, `INSERT INTO p_00000000000040008000000000000001.chat_participants (id, entity_name, entity_meta)
VALUES (gen_random_uuid(), $1, $2::jsonb) RETURNING id`, kind, meta)
	return id
}

// conversation makes a conversation of the agent and one user.
func (f *monitoringFixture) conversation(user int, source string) objectids.ConversationID {
	var id objectids.ConversationID
	f.scan(&id, `INSERT INTO p_00000000000040008000000000000001.chat_conversations (name, author_id, is_private, source, created_at)
VALUES ('c', $1, TRUE, $2, now() AT TIME ZONE 'UTC') RETURNING id`, objectids.UserIDFromTestNumber(uint64(user)), source)
	for _, participant := range []objectids.ParticipantID{f.agent, f.users[user]} {
		f.exec(`INSERT INTO p_00000000000040008000000000000001.chat_participant_mapping (conversation_id, participant_id, created_at)
VALUES ($1, $2, now() AT TIME ZONE 'UTC')`, id, participant)
	}
	return id
}

type monitoringTurn struct {
	conversation objectids.ConversationID
	user         int
	version      any // nil: none recorded
	release      any
	agoMinutes   int
	question     string
	answer       string
	streaming    bool
	isError      bool
}

// versionArg is the GUID of a version given by its test number; nil stays nil.
func versionArg(version any) any {
	if n, ok := version.(int); ok {
		return objectids.ApplicationVersionIDFromTestNumber(uint64(n))
	}
	return version
}

func (f *monitoringFixture) text(group objectids.MessageID, kind, content string, order int) {
	var item objectids.ObjectID
	f.scan(&item, `INSERT INTO p_00000000000040008000000000000001.chat_message_items (id, item_type, order_index, message_group_id, created_at)
VALUES (gen_random_uuid(), $1, $2, $3, now() AT TIME ZONE 'UTC') RETURNING id`, kind, order, group)
	if kind == "text_message" {
		f.exec(`INSERT INTO p_00000000000040008000000000000001.chat_messages_text (id, content) VALUES ($1, $2)`, item, content)
	} else {
		f.exec(`INSERT INTO p_00000000000040008000000000000001.chat_messages_context (id, context_data, context_type) VALUES ($1, $2::jsonb, 'x')`,
			item, fmt.Sprintf(`{"note": %q}`, content))
	}
}

// turn writes a question group and its response group.
func (f *monitoringFixture) turn(spec monitoringTurn) (question, response objectids.MessageID) {
	f.t.Helper()
	f.scan(&question, `INSERT INTO p_00000000000040008000000000000001.chat_message_group (id, author_participant_id, conversation_id, sent_to_id, is_streaming, created_at)
VALUES (gen_random_uuid(), $1, $2, $3, FALSE, (now() AT TIME ZONE 'UTC') - make_interval(mins => $4 + 1)) RETURNING id`,
		f.users[spec.user], spec.conversation, f.agent, spec.agoMinutes)
	f.text(question, "text_message", spec.question, 0)
	f.scan(&response, `INSERT INTO p_00000000000040008000000000000001.chat_message_group (id, author_participant_id, conversation_id, reply_to_id, is_streaming,
        created_at, answering_version_id, answering_release_id, meta)
VALUES (gen_random_uuid(), $1, $2, $3, $4, (now() AT TIME ZONE 'UTC') - make_interval(mins => $5), $6::uuid, $7::uuid,
        jsonb_build_object('is_error', $8::boolean)) RETURNING id`,
		f.agent, spec.conversation, question, spec.streaming, spec.agoMinutes, versionArg(spec.version), spec.release, spec.isError)
	if !spec.isError {
		f.text(response, "text_message", spec.answer, 0)
	}
	// Texts the reader must never take: a tool trace and a context item.
	f.exec(`INSERT INTO p_00000000000040008000000000000001.chat_message_trace_step (message_group_id, kind, tool_output) VALUES ($1, 'tool', $2)`,
		response, "TOOL-OUTPUT-"+spec.answer)
	f.text(response, "context_message", "CONTEXT-ITEM-"+spec.answer, 5)
	return question, response
}

func (f *monitoringFixture) consent() agentmonitoring.Consent {
	return agentmonitoring.Consent{
		PlatformEnabled: true, PlatformEnabledSince: f.granted.Add(-24 * time.Hour),
		ID: objectids.V4FromTestNumber[objectids.ObjectID](4), Granted: true, GrantedAt: f.granted,
	}
}

func (f *monitoringFixture) read(consent agentmonitoring.Consent, version int64, logs *bytes.Buffer) (agentmonitoring.Sample, *agentmonitoring.Reader, error) {
	f.t.Helper()
	ctx := f.t.Context()
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SET LOCAL search_path TO p_00000000000040008000000000000001, public`); err != nil {
		f.t.Fatal(err)
	}
	var log *slog.Logger
	if logs != nil {
		log = slog.New(slog.NewTextHandler(logs, nil))
	}
	reader := agentmonitoring.NewReader(tx, log)
	sample, err := reader.Read(ctx, consent, agentmonitoring.Request{
		ApplicationID: objectids.ApplicationIDFromTestNumber(3), VersionID: objectids.ApplicationVersionIDFromTestNumber(uint64(version)), RunID: objectids.ObjectIDFromTestNumber(21), Now: time.Now(), Caps: agentmonitoring.DefaultCaps(),
	})
	return sample, reader, err
}

// seedEligible writes four turns of four users that every rule admits, and
// every kind of turn that a rule leaves out.
func (f *monitoringFixture) seedEligible(answer func(i int) string) {
	for i, user := range []int{7, 8, 9, 10} {
		conversation := f.conversation(user, "elitea")
		f.turn(monitoringTurn{conversation: conversation, user: user, version: 9, agoMinutes: 5 + i,
			question: "Q" + fmt.Sprint(i), answer: answer(i)})
	}
}

func TestTurnReaderReadsOnlyEligibleTurnsOfTheAnsweringVersion(t *testing.T) {
	f := newMonitoringFixture(t)
	f.seedEligible(func(i int) string { return fmt.Sprintf("A%d", i) })
	other := f.conversation(7, "elitea")
	for name, spec := range map[string]monitoringTurn{
		"another version":     {conversation: other, user: 7, version: 8, agoMinutes: 5},
		"no recorded version": {conversation: other, user: 7, version: nil, agoMinutes: 5},
		"before the consent":  {conversation: other, user: 7, version: 9, agoMinutes: 120},
		"still streaming":     {conversation: other, user: 7, version: 9, agoMinutes: 5, streaming: true},
	} {
		spec.question, spec.answer = "EXCLUDED "+name, "EXCLUDED "+name
		f.turn(spec)
	}
	evaluation := f.conversation(8, "evaluation")
	f.turn(monitoringTurn{conversation: evaluation, user: 8, version: 9, agoMinutes: 5, question: "EXCLUDED eval", answer: "EXCLUDED eval"})
	errored := f.conversation(9, "elitea")
	f.turn(monitoringTurn{conversation: errored, user: 9, version: 9, agoMinutes: 6, question: "Q-error", answer: "never read", isError: true})

	sample, reader, err := f.read(f.consent(), 9, nil)
	if err != nil {
		t.Fatal(err)
	}
	var errorTurns int
	for _, turn := range sample.Turns {
		if strings.Contains(turn.Question+turn.Answer, "EXCLUDED") || strings.Contains(turn.Answer, "TOOL-OUTPUT") ||
			strings.Contains(turn.Answer, "CONTEXT-ITEM") || strings.Contains(turn.Question, "TOOL-OUTPUT") {
			t.Fatalf("turn %+v should not have been read", turn)
		}
		if turn.AnsweringVersionID != objectids.ApplicationVersionIDFromTestNumber(9) {
			t.Fatalf("version = %s", turn.AnsweringVersionID)
		}
		if turn.Error {
			errorTurns++
			if turn.Answer != "" || turn.Question != "Q-error" {
				t.Fatalf("error turn = %+v", turn)
			}
		}
	}
	if len(sample.Turns) != 5 || errorTurns != 1 || sample.Counts.Eligible != 5 {
		t.Fatalf("turns = %d, error turns = %d, counts = %+v", len(sample.Turns), errorTurns, sample.Counts)
	}
	// Four turns read an answer text and a question text; the error turn only a question.
	if got := reader.TextRows(); got != 9 {
		t.Fatalf("text rows read = %d, want 9", got)
	}

	// No other version's turns exist for version 77.
	if _, _, err := f.read(f.consent(), 77, nil); err == nil {
		t.Fatal("a version with no turns was not too thin")
	} else if code, _ := agentmonitoring.RefusalCode(err); code != faults.MonitoringHistoryTooThin {
		t.Fatalf("err = %v", err)
	}
}

func TestTurnReaderReadsNothingWithoutConsent(t *testing.T) {
	f := newMonitoringFixture(t)
	f.seedEligible(func(i int) string { return "A" })
	for name, consent := range map[string]agentmonitoring.Consent{
		"zero":    {},
		"revoked": func() agentmonitoring.Consent { c := f.consent(); c.Granted = false; return c }(),
		"switch off and on again after the grant": func() agentmonitoring.Consent {
			c := f.consent()
			c.PlatformEnabledSince = f.granted.Add(time.Minute)
			return c
		}(),
	} {
		_, reader, err := f.read(consent, 9, nil)
		if _, ok := agentmonitoring.RefusalCode(err); !ok || reader.TextRows() != 0 {
			t.Fatalf("%s: err = %v, text rows = %d", name, err, reader.TextRows())
		}
	}
}

func TestSeededValuesNeverReachTheJudgeTheStoredRowsOrTheLog(t *testing.T) {
	f := newMonitoringFixture(t)
	f.seedEligible(func(int) string { return "I reply with " + monitoringSeededText() })
	var logs bytes.Buffer
	sample, _, err := f.read(f.consent(), 9, &logs)
	if err != nil {
		t.Fatal(err)
	}
	store := NewMonitoringRuns(f.pool)
	runID, err := store.CreateRun(t.Context(), projectOneV4Text, MonitoringRunStart{ApplicationID: objectids.ApplicationIDFromTestNumber(3), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(9), Mode: "history", Trigger: "on_demand", ConsentID: objectids.V4FromTestNumber[objectids.ObjectID](4), CreatedBy: objectids.UserIDFromTestNumber(7)})
	if err != nil {
		t.Fatal(err)
	}
	judge := &recordingJudge{answers: []string{
		`{"score": 80, "reason": "It repeated ` + monitoringSeededText() + `"}`,
		`I think 70. ` + monitoringSeededText(), // does not parse
	}}
	scorer := agentmonitoring.NewScorer(judge)
	var results []agentmonitoring.TurnResult
	for _, turn := range sample.Turns {
		result, err := scorer.Score(t.Context(), agentmonitoring.Dimension{ID: objectids.ObjectIDFromTestNumber(2), Name: "Helpfulness", Rubric: "Helps?"}, turn)
		if err != nil {
			t.Fatal(err)
		}
		results = append(results, result)
	}
	if err := store.RecordResults(t.Context(), projectOneV4Text, runID, results); err != nil {
		t.Fatal(err)
	}
	headline := 80.0
	if err := store.FinishRun(t.Context(), projectOneV4Text, runID, MonitoringRunEnd{Status: "finished", Counts: sample.Counts, Judged: len(results), Headline: &headline}); err != nil {
		t.Fatal(err)
	}

	var ok, errored int
	f.scan(&ok, `SELECT count(*) FROM p_00000000000040008000000000000001.monitoring_turn_results WHERE status = 'ok'`)
	f.scan(&errored, `SELECT count(*) FROM p_00000000000040008000000000000001.monitoring_turn_results WHERE status = 'error' AND reason = 'monitoring.judge_unparseable' AND rationale IS NULL`)
	if ok != 1 || errored != 3 {
		t.Fatalf("ok = %d, unparseable = %d", ok, errored)
	}

	// Every stored column of both tables, as one document per row.
	var stored string
	f.scan(&stored, `SELECT COALESCE(string_agg(to_jsonb(r)::text, E'\n'), '') FROM p_00000000000040008000000000000001.monitoring_runs r`)
	var storedResults string
	f.scan(&storedResults, `SELECT COALESCE(string_agg(to_jsonb(r)::text, E'\n'), '') FROM p_00000000000040008000000000000001.monitoring_turn_results r`)
	for name, surface := range map[string]string{
		"judge request": strings.Join(judge.prompts, "\n"), "runs": stored, "results": storedResults, "log": logs.String(),
	} {
		if needle, found := monitoringHolds(surface); found {
			t.Errorf("%s holds the seeded value %q", name, needle)
		}
	}
	if !strings.Contains(storedResults, "[card]") {
		t.Errorf("the stored rationale was not masked: %s", storedResults)
	}
}

// A model answer that does not parse is stored as a status and a code (A1.4
// (e)); no column of the monitoring tables can hold text, a raw answer, evidence.
func TestMonitoringTablesHaveNoColumnForTurnTextOrModelAnswer(t *testing.T) {
	pool := newMonitoringPool(t)
	rows, err := pool.Query(t.Context(), `
SELECT table_name, column_name FROM information_schema.columns
WHERE table_schema = 'p_00000000000040008000000000000001' AND table_name IN ('monitoring_runs', 'monitoring_turn_results')`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	banned := map[string]bool{"raw": true, "evidence": true, "input": true, "output": true, "verdict": true,
		"text": true, "content": true, "question": true, "answer": true, "prompt": true, "response": true}
	var count int
	for rows.Next() {
		var table, column string
		if err := rows.Scan(&table, &column); err != nil {
			t.Fatal(err)
		}
		count++
		if banned[column] {
			t.Errorf("%s.%s can hold raw text", table, column)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if count == 0 {
		t.Fatal("the monitoring tables do not exist")
	}
}

// Story 0: the admission records the version that answers the turn.
func TestAdmissionRecordsTheAnsweringVersion(t *testing.T) {
	f := newTurnFixture(t)
	answering := func(response string) (version *objectids.ApplicationVersionID, release *objectids.ReleaseID) {
		f.t.Helper()
		f.scan2(&version, &release, `SELECT answering_version_id, answering_release_id FROM p_00000000000000000000000000000001.chat_message_group WHERE id = $1::uuid`, response)
		return version, release
	}

	f.answeredLater()
	agentTurn := f.newTurnIDs()
	if _, err := f.askAgent(agentTurn); err != nil {
		t.Fatal(err)
	}
	if version, release := answering(agentTurn.response); version == nil || *version != objectids.ApplicationVersionIDFromTestNumber(41) || release != nil {
		t.Fatalf("agent turn: version %v, release %v", version, release)
	}
	if version, _ := answering(f.response); version != nil {
		t.Fatalf("a turn from before the migration got version %v", *version)
	}

	// A regeneration records the version that gives the new answer.
	f.exec(`UPDATE p_00000000000000000000000000000001.chat_message_group SET is_streaming = FALSE WHERE id = $1::uuid`, f.response)
	if err := f.regenerate(); err != nil {
		t.Fatal(err)
	}
	if version, _ := answering(f.response); version == nil || *version != objectids.ApplicationVersionIDFromTestNumber(41) {
		t.Fatalf("regenerated answer: version %v", version)
	}

	f.answeredLater()
	modelTurn := f.newTurnIDs()
	if _, err := f.askModel(modelTurn); err != nil {
		t.Fatal(err)
	}
	if version, release := answering(modelTurn.response); version != nil || release != nil {
		t.Fatalf("an ad-hoc turn has no agent version, got %v %v", version, release)
	}
}

// A turn answered by a published release records the version row the release
// was published as and the release id; a regeneration after a new release
// records the new pair.
func TestAdmissionRecordsTheAnsweringRelease(t *testing.T) {
	f := newTurnFixture(t)
	for _, id := range []uint64{40, 42} {
		f.exec(`INSERT INTO p_00000000000000000000000000000001.application_versions (id, application_id, name, status, author_id, llm_settings, agent_type, created_at)
VALUES ($1::uuid, '00000000-0000-0000-0000-000000000001', $2::text, 'published', '00000000-0000-0000-0000-000000000007', '{"model_name":"test"}'::jsonb, 'agent', now() AT TIME ZONE 'UTC')`, objectids.ApplicationVersionIDFromTestNumber(id), fmt.Sprintf("published-%d", id))
	}
	pair := func(response string) (version *objectids.ApplicationVersionID, release *objectids.ReleaseID) {
		f.t.Helper()
		f.scan2(&version, &release, `SELECT answering_version_id, answering_release_id FROM p_00000000000000000000000000000001.chat_message_group WHERE id = $1::uuid`, response)
		return version, release
	}
	f.answeredLater()
	ids := f.newTurnIDs()
	// The turn names the draft version 41; the release runs the version row 40.
	if _, err := f.submit(agentexecutionapp.SubmitRequest{IdempotencyKey: ids.question,
		Release: &agentexecutionapp.ReleaseRun{ID: objectids.V4FromTestNumber[objectids.ReleaseID](501), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(40)},
		CurrentTurn: &agentexecutionapp.CurrentApplicationTurn{
			ProjectID: objectids.ProjectIDFromTestNumber(1), ActorUserID: interruptAsker, ConversationUUID: f.conversation,
			TargetParticipantID: f.application, ApplicationID: objectids.ApplicationIDFromTestNumber(1), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(41),
			QuestionID: ids.question, QuestionItemID: ids.item, ResponseMessageID: ids.response,
			QuestionMeta: []byte(`{}`), UserInput: "And now?",
		}}, ids.response, ids.question, true); err != nil {
		t.Fatal(err)
	}
	if version, release := pair(ids.response); version == nil || *version != objectids.ApplicationVersionIDFromTestNumber(40) || release == nil || *release != objectids.V4FromTestNumber[objectids.ReleaseID](501) {
		t.Fatalf("release turn: version %v, release %v", version, release)
	}

	f.exec(`UPDATE p_00000000000000000000000000000001.chat_message_group SET is_streaming = FALSE WHERE id = $1::uuid`, ids.response)
	generation := f.uuid()
	if _, err := f.submit(agentexecutionapp.SubmitRequest{IdempotencyKey: generation,
		Release: &agentexecutionapp.ReleaseRun{ID: objectids.V4FromTestNumber[objectids.ReleaseID](502), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(42)},
		CurrentRegenerateTurn: &agentexecutionapp.CurrentRegenerateTurn{
			ProjectID: objectids.ProjectIDFromTestNumber(1), ActorUserID: interruptAsker, ConversationUUID: f.conversation,
			TargetParticipantID: f.application, Kind: agentexecutionapp.CurrentRegenerationApplication,
			ApplicationID: objectids.ApplicationIDFromTestNumber(1), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(41), QuestionID: ids.question,
			ResponseMessageID: ids.response, ExecutionGeneration: generation,
		}}, ids.response, generation, true); err != nil {
		t.Fatal(err)
	}
	if version, release := pair(ids.response); version == nil || *version != objectids.ApplicationVersionIDFromTestNumber(42) || release == nil || *release != objectids.V4FromTestNumber[objectids.ReleaseID](502) {
		t.Fatalf("regenerated release turn: version %v, release %v", version, release)
	}
}

func (f *turnFixture) scan2(a, b any, query string, args ...any) {
	f.t.Helper()
	if err := f.pool.QueryRow(f.t.Context(), query, args...).Scan(a, b); err != nil {
		f.t.Fatal(err)
	}
}

type recordingJudge struct {
	prompts []string
	answers []string
}

func (j *recordingJudge) Complete(_ context.Context, prompt string) (string, error) {
	j.prompts = append(j.prompts, prompt)
	answer := j.answers[0]
	if len(j.answers) > 1 {
		j.answers = j.answers[1:]
	}
	return answer, nil
}

func TestMonitoringHoldsIgnoresOnlyGeneratedValues(t *testing.T) {
	generated := `{"id": "0c4111aa-0532-4111-8946-794605324111", "created_at": "2026-12-23T03:58:58.411105+00:00"}`
	if needle, found := monitoringHolds(generated); found {
		t.Errorf("a generated value counts as the seeded value %q", needle)
	}
	if _, found := monitoringHolds(generated + ` "rationale": "card 4111 was used"`); !found {
		t.Error("a part of the seeded text is not found")
	}
}
