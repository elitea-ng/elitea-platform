package repos

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/pipelinelimits"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

type stubRow struct {
	enabled bool
	err     error
}

func (r stubRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if ptr, ok := dest[0].(*bool); ok {
		*ptr = r.enabled
	}
	return nil
}

type projectRuleKey struct {
	projectID objectids.ProjectID
	name      string
}

type stubHTTPRuleQuerier struct {
	rules   map[projectRuleKey]stubRow
	queries int
}

func (q *stubHTTPRuleQuerier) QueryRow(_ context.Context, _ string, args ...any) pgx.Row {
	q.queries++
	projectID, _ := args[0].(objectids.ProjectID)
	name, _ := args[1].(string)
	if row, ok := q.rules[projectRuleKey{projectID: projectID, name: name}]; ok {
		return row
	}
	return stubRow{err: pgx.ErrNoRows}
}

func TestCheckHTTPActionOperations(t *testing.T) {
	const httpPipeline = `entry_point: fetch
nodes:
  - id: fetch
    type: http
    revision: 2
    operation: billing.list_invoices
    request: {}
    response:
      mode: json
    output: [invoices]
    transition: END
`
	t.Run("non-http pipeline makes zero queries", func(t *testing.T) {
		q := &stubHTTPRuleQuerier{}
		if err := CheckHTTPActionOperations(t.Context(), q, objectids.ProjectIDFromTestNumber(42), "nodes:\n  - id: s\n    type: state_modifier\n"); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if q.queries != 0 {
			t.Fatalf("queries = %d, want 0", q.queries)
		}
	})

	t.Run("enabled rule is admitted", func(t *testing.T) {
		q := &stubHTTPRuleQuerier{rules: map[projectRuleKey]stubRow{{projectID: objectids.ProjectIDFromTestNumber(42), name: "billing.list_invoices"}: {enabled: true}}}
		if err := CheckHTTPActionOperations(t.Context(), q, objectids.ProjectIDFromTestNumber(42), httpPipeline); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if q.queries != 1 {
			t.Fatalf("queries = %d, want 1", q.queries)
		}
	})

	t.Run("rule in another project is refused as unknown", func(t *testing.T) {
		q := &stubHTTPRuleQuerier{rules: map[projectRuleKey]stubRow{{projectID: objectids.ProjectIDFromTestNumber(99), name: "billing.list_invoices"}: {enabled: true}}}
		err := CheckHTTPActionOperations(t.Context(), q, objectids.ProjectIDFromTestNumber(42), httpPipeline)
		refusal := pipelinelimits.Refusal(err)
		if refusal == nil || refusal.Code != pipelinelimits.CodeHTTPNodeInvalid {
			t.Fatalf("got %v, want %s", err, pipelinelimits.CodeHTTPNodeInvalid)
		}
		if !strings.Contains(refusal.Message, `"fetch"`) || !strings.Contains(refusal.Message, "does not exist") {
			t.Fatalf("unexpected message: %s", refusal.Message)
		}
	})

	t.Run("unknown rule is refused with readable error", func(t *testing.T) {
		q := &stubHTTPRuleQuerier{rules: map[projectRuleKey]stubRow{}}
		err := CheckHTTPActionOperations(t.Context(), q, objectids.ProjectIDFromTestNumber(42), httpPipeline)
		refusal := pipelinelimits.Refusal(err)
		if refusal == nil || refusal.Code != pipelinelimits.CodeHTTPNodeInvalid {
			t.Fatalf("got %v, want %s", err, pipelinelimits.CodeHTTPNodeInvalid)
		}
		if !strings.Contains(refusal.Message, `"fetch"`) || !strings.Contains(refusal.Message, `"billing.list_invoices"`) || !strings.Contains(refusal.Message, "does not exist") {
			t.Fatalf("unexpected message: %s", refusal.Message)
		}
	})

	t.Run("disabled rule is refused with readable error", func(t *testing.T) {
		q := &stubHTTPRuleQuerier{rules: map[projectRuleKey]stubRow{{projectID: objectids.ProjectIDFromTestNumber(42), name: "billing.list_invoices"}: {enabled: false}}}
		err := CheckHTTPActionOperations(t.Context(), q, objectids.ProjectIDFromTestNumber(42), httpPipeline)
		refusal := pipelinelimits.Refusal(err)
		if refusal == nil || refusal.Code != pipelinelimits.CodeHTTPNodeInvalid {
			t.Fatalf("got %v, want %s", err, pipelinelimits.CodeHTTPNodeInvalid)
		}
		if !strings.Contains(refusal.Message, `"fetch"`) || !strings.Contains(refusal.Message, `"billing.list_invoices"`) || !strings.Contains(refusal.Message, "disabled") {
			t.Fatalf("unexpected message: %s", refusal.Message)
		}
	})

	t.Run("database errors surface without masking", func(t *testing.T) {
		boom := errors.New("connection lost")
		q := &stubHTTPRuleQuerier{rules: map[projectRuleKey]stubRow{{projectID: objectids.ProjectIDFromTestNumber(42), name: "billing.list_invoices"}: {err: boom}}}
		err := CheckHTTPActionOperations(t.Context(), q, objectids.ProjectIDFromTestNumber(42), httpPipeline)
		if !errors.Is(err, boom) {
			t.Fatalf("got %v, want wrapped boom", err)
		}
	})
}

func TestCheckHTTPActionOperationRefsTenantSchemaParsing(t *testing.T) {
	ops := []pipelinelimits.HTTPNodeOperation{{NodeID: "fetch", Operation: "billing.list_invoices"}}

	quoted1, err := tenantschema.Quote(objectids.ProjectIDFromTestNumber(1).String())
	if err != nil {
		t.Fatalf("tenantschema.Quote(1): %v", err)
	}
	quoted7, err := tenantschema.Quote(objectids.ProjectIDFromTestNumber(7).String())
	if err != nil {
		t.Fatalf("tenantschema.Quote(7): %v", err)
	}

	t.Run("accepts canonical quoted and unquoted tenant schemas", func(t *testing.T) {
		cases := []struct {
			name      string
			schema    string
			projectID objectids.ProjectID
		}{
			{name: "quoted p_1", schema: quoted1, projectID: objectids.ProjectIDFromTestNumber(1)},
			{name: "quoted p_7", schema: quoted7, projectID: objectids.ProjectIDFromTestNumber(7)},
			{name: "unquoted p_7", schema: strings.Trim(quoted7, `"`), projectID: objectids.ProjectIDFromTestNumber(7)},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				q := &stubHTTPRuleQuerier{
					rules: map[projectRuleKey]stubRow{
						{projectID: tc.projectID, name: "billing.list_invoices"}: {enabled: true},
					},
				}
				if err := checkHTTPActionOperationRefs(t.Context(), q, tc.schema, ops); err != nil {
					t.Fatalf("schema %q refused: %v", tc.schema, err)
				}
				if q.queries != 1 {
					t.Fatalf("schema %q queries = %d, want 1", tc.schema, q.queries)
				}
			})
		}
	})

	t.Run("rejects malformed, zero, leading-zero, and injection schemas fail-closed", func(t *testing.T) {
		badSchemas := []string{
			"",
			"\"\"",
			"\"p_1\"\"x\"",
			"\"p_1\"; DROP TABLE x;--\"",
			"p_0",
			"\"p_0\"",
			"p_01",
			"\"p_01\"",
			"p_-1",
			"\"p_-1\"",
			"p_1\"",
			"\"p_1",
			" p_1 ",
			"\" p_1 \"",
			"promptlib_public",
			"\"promptlib_public\"",
			"p_99999999999999999999",
			// The old numeric form, the nil GUID, upper case and the dashed form.
			"p_7",
			"\"p_7\"",
			"p_" + strings.Repeat("0", 32),
			"p_" + strings.ToUpper(strings.ReplaceAll(objectids.ProjectIDFromTestNumber(1).String(), "-", "")),
			"p_" + objectids.ProjectIDFromTestNumber(1).String(),
		}
		for _, bad := range badSchemas {
			q := &stubHTTPRuleQuerier{
				rules: map[projectRuleKey]stubRow{
					{projectID: objectids.ProjectIDFromTestNumber(1), name: "billing.list_invoices"}: {enabled: true},
				},
			}
			err := checkHTTPActionOperationRefs(t.Context(), q, bad, ops)
			var apiErr *apierr.APIError
			if !errors.As(err, &apiErr) || apiErr.Status != 400 || apiErr.Message != "invalid project id" {
				t.Fatalf("schema %q: got %v, want 400 invalid project id", bad, err)
			}
			if q.queries != 0 {
				t.Fatalf("schema %q queried DB %d times, want 0", bad, q.queries)
			}
		}
	})
}
