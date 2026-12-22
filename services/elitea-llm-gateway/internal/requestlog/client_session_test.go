package requestlog

// The client session label (#4298): client input that reaches one log column
// and nothing else.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

const sampleClientSession = "0193f0aa-1111-7222-8333-444455556666:9f86d081"

func TestTheMiddlewareRecordsOnlyAWellFormedClientSession(t *testing.T) {
	for name, row := range map[string]struct {
		sent []string
		want string
	}{
		"a Pi session": {[]string{sampleClientSession}, sampleClientSession},
		"the longest":  {[]string{strings.Repeat("a", 128)}, strings.Repeat("a", 128)},
		"none":         {nil, ""},
		"too long":     {[]string{strings.Repeat("a", 129)}, ""},
		"a line break": {[]string{"a\nlevel=ERROR forged"}, ""},
		"a space":      {[]string{"a b"}, ""},
		"a formula":    {[]string{"=1+2"}, ""},
		"not ASCII":    {[]string{"séance"}, ""},
		"two values":   {[]string{"one", "two"}, ""},
	} {
		request := httptest.NewRequest(http.MethodPost, "/llm/v1/chat/completions", nil)
		for _, value := range row.sent {
			request.Header.Add(headerClientSession, value)
		}
		served := false
		record := serveThrough(t, func(w http.ResponseWriter, _ *http.Request) {
			served = true
			w.WriteHeader(http.StatusOK)
		}, request)
		if !served || record.Status != http.StatusOK {
			t.Errorf("%s: the label changed the answer: served %v, status %d", name, served, record.Status)
		}
		if record.ClientSession != row.want {
			t.Errorf("%s: recorded %q, want %q", name, record.ClientSession, row.want)
		}
	}
}

// The label is bound last, and a row without a well-formed one binds NULL.
func TestWriteBatch_BindsTheClientSession(t *testing.T) {
	db := &capturingExecer{}
	records := []Record{
		{EventID: uuid.New(), TraceID: sampleTraceID, ClientSession: sampleClientSession},
		{EventID: uuid.New()},
		{EventID: uuid.New(), ClientSession: "not a label"},
	}
	if err := NewStore(db).WriteBatch(context.Background(), records); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(db.sql, "trace_id, client_session)") {
		t.Fatalf("the statement does not name client_session after trace_id: %s", db.sql)
	}
	perRow := columnsPerRow + 3
	if len(db.args) != 3*perRow {
		t.Fatalf("bound %d args, want %d", len(db.args), 3*perRow)
	}
	if db.args[perRow-1] != sampleClientSession || db.args[2*perRow-1] != nil || db.args[3*perRow-1] != nil {
		t.Fatalf("labels bound as %v, %v and %v", db.args[perRow-1], db.args[2*perRow-1], db.args[3*perRow-1])
	}
}

func TestWriteBatch_ABatchWithNoClientSessionDoesNotNameTheColumn(t *testing.T) {
	db := &capturingExecer{}
	if err := NewStore(db).WriteBatch(context.Background(), []Record{{EventID: uuid.New()}}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(db.sql, clientSessionColumn) {
		t.Fatalf("a batch with no label named the column: %s", db.sql)
	}
}

// Before shared 0402 a row loses only its label, for one latch interval.
func TestWriteBatch_FallsBackWhenTheClientSessionColumnIsAbsent(t *testing.T) {
	db := &missingColumnExecer{column: clientSessionColumn}
	store := NewStore(db)
	records := []Record{{EventID: uuid.New(), TraceID: sampleTraceID, ClientSession: sampleClientSession}}
	if err := store.WriteBatch(context.Background(), records); err != nil {
		t.Fatalf("a missing client_session must not lose the batch: %v", err)
	}
	if len(db.statements) != 2 || strings.Contains(db.statements[1], clientSessionColumn) || !strings.Contains(db.statements[1], traceIDColumn) {
		t.Fatalf("the retry must drop only client_session: %v", db.statements)
	}
	if !store.latched(&store.clientSessionUntil) || store.latched(&store.traceIDUntil) {
		t.Fatal("the refusal must latch client_session and nothing else")
	}
}
