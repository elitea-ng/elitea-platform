package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	signalresponse "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/response"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// countRow scans one count(*) value.
type countRow struct{ n int64 }

func (r countRow) Scan(dest ...any) error {
	*(dest[0].(*int64)) = r.n
	return nil
}

// throttleQuerier answers the two existence counts and the insert.
type throttleQuerier struct {
	fakeQuerier
	users, agents int64
	agentErr      error
	countSQL      []string
}

func (q *throttleQuerier) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "auth_core__user"):
		q.countSQL = append(q.countSQL, sql)
		return countRow{n: q.users}
	case strings.Contains(sql, ".applications"):
		q.countSQL = append(q.countSQL, sql)
		if q.agentErr != nil {
			return &fakeRow{scanErr: q.agentErr}
		}
		return countRow{n: q.agents}
	}
	return q.fakeQuerier.QueryRow(ctx, sql, args...)
}

func throttleBody(t *testing.T, typ string, scope map[string]any) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"type": typ, "name": "throttle",
		"data": map[string]any{"scope": scope, "rate_limit": map[string]any{"requests_per_min": 5}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestThrottleScopeShapeIsValidated(t *testing.T) {
	ids := make([]any, maxThrottleScopeIDs+1)
	for i := range ids {
		ids[i] = objectids.UserIDFromTestNumber(uint64(i + 1)).String()
	}
	cases := []struct {
		name  string
		typ   string
		scope map[string]any
		want  string
	}{
		{"agent ids without a project", "rate_limit", map[string]any{"agent_ids": []any{govAgent3.String()}}, "exactly one entry"},
		{"agent ids with two projects", "rate_limit", map[string]any{"project_ids": []any{govProject1.String(), govProject2.String()}, "agent_ids": []any{govAgent3.String()}}, "exactly one entry"},
		{"an agent by number", "rate_limit", map[string]any{"project_ids": []any{govProject7.String()}, "agent_ids": []any{3}}, "is not the GUID of an agent"},
		{"an agent by old number text", "rate_limit", map[string]any{"project_ids": []any{govProject7.String()}, "agent_ids": []any{"3"}}, "is not the GUID of an agent"},
		{"an agent in upper case", "rate_limit", map[string]any{"project_ids": []any{govProject7.String()}, "agent_ids": []any{"00000000-0000-0000-0000-00000000000A"}}, "is not the GUID of an agent"},
		{"an agent that is the nil GUID", "rate_limit", map[string]any{"project_ids": []any{govProject7.String()}, "agent_ids": []any{"00000000-0000-0000-0000-000000000000"}}, "is not the GUID of an agent"},
		{"a project by number", "rate_limit", map[string]any{"project_ids": []any{7}}, "is not the GUID of a project"},
		{"a project by number on a budget", "budget", map[string]any{"project_ids": []any{7}}, "is not the GUID of a project"},
		{"one bad project among good ones", "rate_limit", map[string]any{"project_ids": []any{govProject7.String(), "x"}}, "is not the GUID of a project"},
		{"a fractional id", "rate_limit", map[string]any{"user_ids": []any{1.5}}, "is not the GUID of a person"},
		{"a negative id", "rate_limit", map[string]any{"user_ids": []any{-1}}, "is not the GUID of a person"},
		{"not a list", "rate_limit", map[string]any{"user_ids": 4}, "must be a list"},
		{"too many ids", "rate_limit", map[string]any{"user_ids": ids}, "the limit is 100"},
		{"on a budget", "budget", map[string]any{"user_ids": []any{"00000000-0000-0000-0000-000000000004"}}, "rate_limit entries only"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			q := &throttleQuerier{users: 1, agents: 1}
			rr := doJSON(NewGovernanceHandler(q), http.MethodPost, "/governance", throttleBody(t, tc.typ, tc.scope))
			if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), tc.want) {
				t.Fatalf("status %d body %s, want 400 naming %q", rr.Code, rr.Body.String(), tc.want)
			}
			if len(q.countSQL) != 0 {
				t.Fatal("a malformed scope reached the database")
			}
		})
	}
}

func TestThrottleIDsMustExist(t *testing.T) {
	now := time.Unix(0, 0).UTC()
	saved := okRow("1", "rate_limit", "throttle", map[string]any{}, true)
	saved.vals[6], saved.vals[7] = &now, &now

	t.Run("an unknown user", func(t *testing.T) {
		q := &throttleQuerier{users: 1}
		rr := doJSON(NewGovernanceHandler(q), http.MethodPost, "/governance",
			throttleBody(t, "rate_limit", map[string]any{"user_ids": []any{"00000000-0000-0000-0000-000000000004", "00000000-0000-0000-0000-000000000005"}}))
		if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "user that does not exist") {
			t.Fatalf("status %d body %s", rr.Code, rr.Body.String())
		}
	})
	t.Run("an unknown agent", func(t *testing.T) {
		q := &throttleQuerier{agents: 0}
		rr := doJSON(NewGovernanceHandler(q), http.MethodPost, "/governance",
			throttleBody(t, "rate_limit", map[string]any{"project_ids": []any{govProject7.String()}, "agent_ids": []any{govAgent3.String()}}))
		if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "agent that does not exist") {
			t.Fatalf("status %d body %s", rr.Code, rr.Body.String())
		}
		if !strings.Contains(strings.Join(q.countSQL, " "), `"`+govSchema7()+`".applications`) &&
			!strings.Contains(strings.Join(q.countSQL, " "), govSchema7()+`.applications`) {
			t.Fatalf("the agents were not looked up in project 7's schema: %v", q.countSQL)
		}
	})
	t.Run("a project with no schema", func(t *testing.T) {
		q := &throttleQuerier{agentErr: &pgconn.PgError{Code: "42P01"}}
		rr := doJSON(NewGovernanceHandler(q), http.MethodPost, "/governance",
			throttleBody(t, "rate_limit", map[string]any{"project_ids": []any{govProject7.String()}, "agent_ids": []any{govAgent3.String()}}))
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("status %d body %s", rr.Code, rr.Body.String())
		}
	})
	t.Run("ids that exist are saved", func(t *testing.T) {
		q := &throttleQuerier{users: 2, agents: 1}
		q.rowResult = saved
		rr := doJSON(NewGovernanceHandler(q), http.MethodPost, "/governance",
			throttleBody(t, "rate_limit", map[string]any{"project_ids": []any{govProject7.String()}, "agent_ids": []any{govAgent3.String()}, "user_ids": []any{"00000000-0000-0000-0000-000000000004", "00000000-0000-0000-0000-000000000005", "00000000-0000-0000-0000-000000000004"}}))
		if rr.Code != http.StatusOK {
			t.Fatalf("status %d body %s", rr.Code, rr.Body.String())
		}
		if len(q.countSQL) != 2 {
			t.Fatalf("existence checks = %d, want 2", len(q.countSQL))
		}
	})
	t.Run("an update is checked too", func(t *testing.T) {
		q := &throttleQuerier{users: 0}
		rr := doJSON(NewGovernanceHandler(q), http.MethodPut, "/governance/1",
			throttleBody(t, "rate_limit", map[string]any{"user_ids": []any{"00000000-0000-0000-0000-000000000004"}}))
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("status %d body %s", rr.Code, rr.Body.String())
		}
	})
}

// flatThrottleBody puts the throttle keys at the top level of data, where the
// gateway also reads them when data has no scope object.
func flatThrottleBody(t *testing.T, typ string, data map[string]any) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"type": typ, "name": "throttle", "data": data})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The gateway reads agent_ids and user_ids from the top level of data when the
// scope object is absent or empty. Main must check them there too.
func TestTopLevelThrottleKeysAreValidated(t *testing.T) {
	cases := []struct {
		name string
		typ  string
		data map[string]any
		want string
	}{
		{"top-level agent ids without a project", "rate_limit",
			map[string]any{"agent_ids": []any{govAgent3.String()}}, "exactly one entry"},
		{"top-level agent ids beside an empty scope", "rate_limit",
			map[string]any{"scope": map[string]any{}, "agent_ids": []any{govAgent3.String()}}, "exactly one entry"},
		{"a top-level fractional user id", "rate_limit",
			map[string]any{"user_ids": []any{1.5}}, "is not the GUID of a person"},
		{"top-level user ids on a budget", "budget",
			map[string]any{"user_ids": []any{"00000000-0000-0000-0000-000000000004"}}, "rate_limit entries only"},
		{"top-level team ids", "rate_limit",
			map[string]any{"team_ids": []any{1}}, "team_ids is not supported"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			q := &throttleQuerier{users: 1, agents: 1}
			rr := doJSON(NewGovernanceHandler(q), http.MethodPost, "/governance", flatThrottleBody(t, tc.typ, tc.data))
			if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), tc.want) {
				t.Fatalf("status %d body %s, want 400 naming %q", rr.Code, rr.Body.String(), tc.want)
			}
		})
	}

	t.Run("a top-level unknown user", func(t *testing.T) {
		q := &throttleQuerier{users: 0}
		rr := doJSON(NewGovernanceHandler(q), http.MethodPost, "/governance",
			flatThrottleBody(t, "rate_limit", map[string]any{"user_ids": []any{"00000000-0000-0000-0000-000000000004"}}))
		if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "user that does not exist") {
			t.Fatalf("status %d body %s", rr.Code, rr.Body.String())
		}
	})
	t.Run("a top-level agent of the top-level project is looked up there", func(t *testing.T) {
		q := &throttleQuerier{agents: 0}
		rr := doJSON(NewGovernanceHandler(q), http.MethodPost, "/governance",
			flatThrottleBody(t, "rate_limit", map[string]any{"project_ids": []any{govProject7.String()}, "agent_ids": []any{govAgent3.String()}}))
		if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "agent that does not exist") {
			t.Fatalf("status %d body %s", rr.Code, rr.Body.String())
		}
		if !strings.Contains(strings.Join(q.countSQL, " "), govSchema7()) {
			t.Fatalf("the agents were not looked up in project 7's schema: %v", q.countSQL)
		}
	})
	t.Run("a non-empty scope wins over the top level, as in the gateway", func(t *testing.T) {
		// The gateway ignores top-level keys when scope has any key, so they
		// are not checked here either: they have no effect.
		q := &throttleQuerier{users: 1}
		rr := doJSON(NewGovernanceHandler(q), http.MethodPost, "/governance",
			flatThrottleBody(t, "rate_limit", map[string]any{
				"scope":     map[string]any{"user_ids": []any{"00000000-0000-0000-0000-000000000004"}},
				"agent_ids": []any{govAgent3.String()},
			}))
		if rr.Code == http.StatusBadRequest && strings.Contains(rr.Body.String(), "agent_ids") {
			t.Fatalf("a top-level key the gateway ignores was refused: %s", rr.Body.String())
		}
	})
}

// The throttle the security signal response engine writes (ADR-0058
// E5.14a #2416) is an entry this surface would accept: its JSON round trip
// passes validateGovernanceRow and checkThrottleIDsExist, so the gateway
// compiles it as a per-user rate limit.
func TestSecuritySignalThrottleEntryCompiles(t *testing.T) {
	raw, err := json.Marshal(signalresponse.GovernanceData(objectids.UserIDFromTestNumber(42), 5))
	if err != nil {
		t.Fatal(err)
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}
	row := GovernanceRow{Type: signalresponse.GovernanceType, Section: signalresponse.GovernanceSection,
		Name: signalresponse.GovernanceName(objectids.V4FromTestNumber[objectids.ObjectID](7)), Data: data, Enabled: true}
	if err := validateGovernanceRow(row); err != nil {
		t.Fatalf("the engine's entry is refused: %v", err)
	}
	ts, err := parseThrottleScope(row.Data)
	if err != nil || len(ts.userIDs) != 1 || ts.userIDs[0] != objectids.UserIDFromTestNumber(42) {
		t.Fatalf("scope = %+v, err = %v", ts, err)
	}
	q := &throttleQuerier{users: 1}
	rr := httptest.NewRecorder()
	if !NewGovernanceHandler(q).checkThrottleIDsExist(context.Background(), rr, row.Data) {
		t.Fatalf("the engine's user check failed: %d %s", rr.Code, rr.Body.String())
	}
	if !slices.Contains(policyRuleTypes, row.Type) {
		t.Fatalf("%s is not a policy rule type", row.Type)
	}
}
