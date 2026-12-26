package guidswitch_test

// The list of allowed targets of a toolkit (ADR-0044 amendment 2, story #4598).
// It holds names and numbers of ANOTHER system: GitHub repositories, Azure
// DevOps project names and qTest project numbers. The switch must not stop on
// them, must not read them as ids of this platform, and must leave them as they
// were, so a list that was saved before the upgrade still means the same after.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

func TestTheListOfAllowedTargetsIsNotAnIdAndStaysAsItWasAfterTheUpgrade(t *testing.T) {
	pool := realDatabase(t)
	ctx := context.Background()
	exec(t, pool, realRows)
	exec(t, pool, `INSERT INTO p_1.elitea_tools (name, type, owner_id, author_id, settings) VALUES
  ('github', 'github', 1, 1, '{"repository": "acme/service", "allowed_targets": ["acme/service", "acme/*"]}'),
  ('qtest', 'qtest', 1, 1, '{"qtest_project_id": 12, "allowed_targets": ["12", "345", 7]}'),
  ('boards', 'ado_boards', 1, 1, '{"project": "My Project", "allowed_targets": ["My Project", "42"]}'),
  ('cleared', 'github', 1, 1, '{"repository": "acme/service", "allowed_targets": null}')`)
	project1 := scalar[string](t, pool, `SELECT uuid::text FROM centry.project WHERE id = 1`)

	runTheSwitch(t, pool, guidswitch.RuntimeSteps(guidswitch.RuntimeOptions{}), guidswitch.RuntimeAfterSteps())

	schema, err := tenantschema.GUIDName(project1)
	require.NoError(t, err)
	list := func(name string) string {
		return scalar[string](t, pool, `SELECT settings -> 'allowed_targets' FROM "`+schema+`".elitea_tools WHERE name = $1`, name)
	}
	require.JSONEq(t, `["acme/service", "acme/*"]`, list("github"))
	require.JSONEq(t, `["12", "345", 7]`, list("qtest"), "a qTest project number is a number of qTest, not an id of this platform")
	require.JSONEq(t, `["My Project", "42"]`, list("boards"))
	require.Equal(t, "null", list("cleared"), "a cleared list stays cleared, so nothing is read as a missing id")

	report, err := guidswitch.Check(ctx, pool, platformmigrations.IDColumns, guidswitch.DefaultRules())
	require.NoError(t, err)
	require.True(t, report.Finished)
	require.Empty(t, report.Problems, "the check of the switch does not stop on a repository name or a project number")
}
