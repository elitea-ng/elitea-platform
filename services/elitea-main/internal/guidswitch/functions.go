package guidswitch

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/tenantschema"
)

// ErrFunctionsExpectDigits stops the run: a function or trigger still expects a
// project schema named by digits, and no rewrite of this step covers it.
var ErrFunctionsExpectDigits = errors.New("guidswitch: a function or trigger still expects the number of a project in a schema name")

// The functions and triggers that expect digits (story #4493).
//
// The body of a function is text, and PostgreSQL does not follow a rename or a
// change of type into it. Three things go wrong at the switch, and this step
// settles all three after the schemas have their new names:
//
//   - The tenant migrations write the name of their schema into the body of
//     every function they make ("UPDATE p_7.chat_conversations"). The schema is
//     renamed and the body still names the old one, so every chat trigger would
//     fail. Each function of a project schema is made again with the new name.
//   - A function reads the project from the name of its schema with a pattern of
//     digits, or loops over the schemas that have such a name. After the switch
//     the name is p_ and 32 hexadecimal digits, so the test never passes and the
//     function silently does nothing. The patterns are replaced, and the project
//     the function writes is a uuid, which PostgreSQL reads from the 32 digits.
//   - A function keeps an id in a variable or a parameter of a number type, or
//     reads the uuid column of a table whose id is that uuid now (the own uuid
//     column of an object table goes at the switch).
//
// Every rewrite works on the definition that PostgreSQL has, and does nothing to
// a function that has been rewritten (the run goes on after a stop). A
// definition that has changed so that a rewrite no longer finds its text is not
// guessed at: the leftover scan at the end names it and stops the run.

// A rewrite is the replacement of one piece of text in a definition.
type rewrite struct{ from, to string }

// guidSchemaPattern is what the project schemas are called after the switch.
const guidSchemaPattern = `'^p_[0-9a-f]{32}$'`

// functionRewrites are the definitions that are known to expect digits. The key
// is "<schema>.<name>"; "p_*" is every project schema.
var functionRewrites = map[string][]rewrite{
	"elitea_runtime.grant_gateway_role": {{`'^p_[0-9]+$'`, guidSchemaPattern}},
	// The own uuid column of a notification goes: the id is that uuid.
	"centry.notification_sync_deleted":    {{`OLD.uuid`, `OLD.id`}},
	"elitea_runtime.grant_gateway_tenant": {{`'^p_[0-9]+$'`, guidSchemaPattern}},
	"p_*.agent_memory_vector_journal": {
		{`'^p_[1-9][0-9]{0,8}$'`, guidSchemaPattern},
		{`v_project bigint;`, `v_project uuid;`},
		{`v_agent bigint;`, `v_agent uuid;`},
		{`substr(TG_TABLE_SCHEMA, 3)::bigint`, `substr(TG_TABLE_SCHEMA, 3)::uuid`},
	},
	"p_*.chat_conversation_memory_taint_cleanup": {
		{`'^p_[1-9][0-9]{0,8}$'`, guidSchemaPattern},
		{`project integer;`, `project uuid;`},
		{`substr(TG_TABLE_SCHEMA, 3)::integer`, `substr(TG_TABLE_SCHEMA, 3)::uuid`},
		// The own uuid column of a chat goes: the id is that uuid.
		{`OLD.uuid`, `OLD.id`},
	},
	"p_*.chat_sync_conversation_changed": {{`OLD.uuid`, `OLD.id`}, {`NEW.uuid`, `NEW.id`}},
	"p_*.chat_sync_mapping_changed":      {{`c.uuid`, `c.id`}},
	// The number of a message group is not an id that moves: group_id keeps it. The
	// tombstone names the group by its uuid, which the group keeps, in entity_id.
	"p_*.chat_sync_group_changed": {{
		`VALUES ('message_group', OLD.id, OLD.uuid, OLD.conversation_id, OLD.id)`,
		`VALUES ('message_group', COALESCE(OLD.uuid, gen_random_uuid()), OLD.uuid, OLD.conversation_id, OLD.id)`,
	}},
	// The id of a chat is a uuid: the function takes one. The function with the
	// number stays until the new one exists, and goes after it.
	"p_*.chat_sync_bump_conversation": {{`(target integer)`, `(target uuid)`}},
}

// retypedFunctions are the functions that the rewrite gives other parameter
// types. The old function is dropped. Compare allows either spelling in a fresh
// install until the migrations that come with the stories of the new schema have
// landed.
var retypedFunctions = map[string]string{
	"p_*.chat_sync_bump_conversation": "target integer",
}

const deadLetterProject = `elitea_runtime.audit_export_dead_letter_project`

// deadLetterProjectUUID is the project of a stored envelope after the switch:
// tenant.project_id when it is a GUID, NULL otherwise and for the platform. The column that it fills
// is a uuid.
const deadLetterProjectUUID = `CREATE FUNCTION ` + deadLetterProject + `(event jsonb) RETURNS uuid
    LANGUAGE sql IMMUTABLE
AS $fn$
    SELECT CASE WHEN jsonb_typeof(event #> '{tenant,project_id}') = 'string'
                 AND (event #>> '{tenant,project_id}') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                THEN nullif((event #>> '{tenant,project_id}')::uuid, '00000000-0000-0000-0000-000000000000'::uuid) END
$fn$`

type functionsStep struct{}

func (functionsStep) Name() string { return "functions" }

func (functionsStep) Units(ctx context.Context, env *Env) ([]Unit, error) {
	units := []Unit{{Key: "shared", Group: groupShared, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
		return rewriteSharedFunctions(ctx, tx)
	}}}
	projects, err := renamedProjects(ctx, env.Pool)
	if err != nil {
		return nil, err
	}
	for _, p := range projects {
		units = append(units, Unit{Key: projectKey(p.number), Group: groupProject, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			return rewriteProjectFunctions(ctx, tx, p)
		}})
	}
	// The scan runs last, when every rewrite is done.
	units = append(units, Unit{Key: "leftovers", Group: groupProject + 1, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
		left, err := functionsThatExpectDigits(ctx, tx)
		if err != nil {
			return nil, err
		}
		if len(left) > 0 {
			return nil, fmt.Errorf("%w: %s", ErrFunctionsExpectDigits, strings.Join(first(left), "; "))
		}
		return map[string]any{"functions that expect digits": 0}, nil
	}})
	return units, nil
}

// projectName is a project after the rename: the number that it had, and the
// name of its schema now.
type projectName struct {
	number int64
	schema string
}

// renamedProjects lists the project schemas by the new names, from the map.
func renamedProjects(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}) ([]projectName, error) {
	rows, err := q.Query(ctx, `SELECT old_id, guid::text FROM elitea_switch.guid_map WHERE kind = 'project' ORDER BY old_id`)
	if err != nil {
		return nil, err
	}
	type entry struct {
		number int64
		guid   string
	}
	all, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (entry, error) {
		var e entry
		err := r.Scan(&e.number, &e.guid)
		return e, err
	})
	if err != nil {
		return nil, err
	}
	var out []projectName
	for _, e := range all {
		name, err := tenantschema.GUIDName(e.guid)
		if err != nil {
			return nil, err
		}
		var exists bool
		if err := q.QueryRow(ctx, `SELECT to_regnamespace($1) IS NOT NULL`, name).Scan(&exists); err != nil {
			return nil, err
		}
		if exists {
			out = append(out, projectName{number: e.number, schema: name})
		}
	}
	return out, nil
}

type storedFunction struct {
	oid        uint32
	schema     string
	name       string
	identity   string
	definition string
}

func listFunctions(ctx context.Context, tx pgx.Tx, where string, args ...any) ([]storedFunction, error) {
	rows, err := tx.Query(ctx, `
SELECT p.oid, n.nspname, p.proname, pg_get_function_identity_arguments(p.oid), pg_get_functiondef(p.oid)
  FROM pg_proc AS p JOIN pg_namespace AS n ON n.oid = p.pronamespace
 WHERE p.prokind = 'f' AND `+where+`
   AND NOT EXISTS (SELECT 1 FROM pg_depend AS d WHERE d.classid = 'pg_proc'::regclass AND d.objid = p.oid AND d.deptype = 'e')
 ORDER BY n.nspname, p.proname, p.oid`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (storedFunction, error) {
		var f storedFunction
		err := r.Scan(&f.oid, &f.schema, &f.name, &f.identity, &f.definition)
		return f, err
	})
}

func applyRewrites(definition string, rules []rewrite) string {
	for _, r := range rules {
		definition = strings.ReplaceAll(definition, r.from, r.to)
	}
	return definition
}

func rewriteSharedFunctions(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
	detail := map[string]any{}
	for key, rules := range functionRewrites {
		schema, name, _ := strings.Cut(key, ".")
		if schema == "p_*" {
			continue
		}
		functions, err := listFunctions(ctx, tx, `n.nspname = $1 AND p.proname = $2`, schema, name)
		if err != nil {
			return nil, err
		}
		for _, f := range functions {
			if updated := applyRewrites(f.definition, rules); updated != f.definition {
				if _, err := tx.Exec(ctx, updated); err != nil {
					return nil, fmt.Errorf("replace %s.%s: %w", f.schema, f.name, err)
				}
				detail[key] = "rewritten"
			}
		}
	}
	// The project of a dead letter is a uuid now, and so is its column. The result
	// type of a function cannot change in place.
	var result string
	err := tx.QueryRow(ctx, `SELECT COALESCE((SELECT pg_get_function_result(p.oid) FROM pg_proc AS p WHERE p.oid = to_regprocedure($1)), '')`,
		deadLetterProject+"(jsonb)").Scan(&result)
	if err != nil {
		return nil, err
	}
	if result == "bigint" {
		for _, statement := range []string{`DROP FUNCTION ` + deadLetterProject + `(jsonb)`, deadLetterProjectUUID} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return nil, fmt.Errorf("replace %s: %w", deadLetterProject, err)
			}
		}
		detail[deadLetterProject] = "returns a uuid"
	}
	if retyped, err := retypeApprovalLedgerFunctions(ctx, tx); err != nil {
		return nil, err
	} else if retyped {
		detail["approval ledger functions"] = "take a uuid"
	}
	return detail, nil
}

func rewriteProjectFunctions(ctx context.Context, tx pgx.Tx, p projectName) (map[string]any, error) {
	functions, err := listFunctions(ctx, tx, `n.nspname = $1`, p.schema)
	if err != nil {
		return nil, err
	}
	oldName := regexp.MustCompile(`\bp_` + fmt.Sprint(p.number) + `\b`)
	changed, dropped := 0, 0
	for _, f := range functions {
		updated := oldName.ReplaceAllString(f.definition, p.schema)
		updated = applyRewrites(updated, functionRewrites["p_*."+f.name])
		if updated == f.definition {
			continue
		}
		if _, err := tx.Exec(ctx, updated); err != nil {
			return nil, fmt.Errorf("replace %s.%s(%s): %w", f.schema, f.name, f.identity, err)
		}
		changed++
		if old, retyped := retypedFunctions["p_*."+f.name]; retyped && f.identity == old {
			if _, err := tx.Exec(ctx, fmt.Sprintf(`DROP FUNCTION %s(%s)`, pgx.Identifier{f.schema, f.name}.Sanitize(), old)); err != nil {
				return nil, fmt.Errorf("drop the old %s.%s(%s): %w", f.schema, f.name, old, err)
			}
			dropped++
		}
	}
	return map[string]any{"functions made again": changed, "old functions dropped": dropped}, nil
}

// functionsThatExpectDigits lists the functions whose text still names a project
// schema by its number, or tests for such a name. A comment is not text that runs.
// A schema is named in the text as "p_7." (qualified name) or 'p_7' (a literal);
// a parameter or a variable that happens to be called p_1 is not such a name.
func functionsThatExpectDigits(ctx context.Context, q pgx.Tx) ([]string, error) {
	rows, err := q.Query(ctx, `
SELECT n.nspname || '.' || p.proname || '(' || pg_get_function_identity_arguments(p.oid) || ')'
  FROM pg_proc AS p JOIN pg_namespace AS n ON n.oid = p.pronamespace
 CROSS JOIN LATERAL (SELECT regexp_replace(regexp_replace(p.prosrc, '/\*.*?\*/', '', 'g'), '(^|[[:space:];])--[^\n]*', '\1', 'g') AS text) AS code
 WHERE n.nspname NOT LIKE 'pg\_%' AND n.nspname NOT IN ('information_schema', 'elitea_switch')
   AND p.prolang IN (SELECT oid FROM pg_language WHERE lanname IN ('plpgsql', 'sql'))
   AND NOT EXISTS (SELECT 1 FROM pg_depend AS d WHERE d.classid = 'pg_proc'::regclass AND d.objid = p.oid AND d.deptype = 'e')
   AND (code.text ~ '\mp_[0-9]{1,18}\s*\.' OR code.text ~ '''p_[0-9]{1,18}''' OR code.text ~ '\^p_\[[0-9]' AND code.text !~ '\^p_\[0-9a-f\]\{32\}')
 ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
