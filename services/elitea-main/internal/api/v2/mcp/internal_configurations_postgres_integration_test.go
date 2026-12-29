package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	configurationsapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/configurations"
	secretsapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/secrets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestInternalConfigurationLifecyclePersistsWithActorAndPartialUpdate(t *testing.T) {
	pool := newInternalApplicationsPool(t)
	// The type of this row is an AI instruction, a platform text: the actor
	// holds platform.texts.manage (see the refusal test below).
	executor := newHandlerInternalConfigurationExecutor(configurationsapi.NewHandler(pool,
		configurationsapi.WithPermissionResolver(platformTextsActor{adminaccess.PlatformTextsManage})), nil)
	ctx := context.Background()

	created, err := executor.Execute(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(73), internalCreateConfiguration, map[string]any{
		"elitea_title": "internal_prompt",
		"label":        "Internal prompt",
		"type":         "service_prompt",
		"shared":       false,
		"data": map[string]any{
			"key": "router_assistant", "prompt": "Route this request.",
		},
	})
	if err != nil || created.status != http.StatusCreated {
		t.Fatalf("create configuration: status=%d error=%v body=%s", created.status, err, created.body)
	}
	var createdBody map[string]any
	if err := json.Unmarshal(created.body, &createdBody); err != nil {
		t.Fatalf("decode created configuration: %v", err)
	}
	configurationID := scalarArgument(createdBody["id"])
	if configurationID == "" {
		t.Fatalf("created configuration identity = %#v", createdBody)
	}

	var storedAuthor objectids.UserID
	var storedSection string
	if err := pool.QueryRow(ctx, `
		SELECT author_id, section FROM p_00000000000000000000000000000001.configuration WHERE id = $1`, configurationID).
		Scan(&storedAuthor, &storedSection); err != nil {
		t.Fatalf("read created configuration: %v", err)
	}
	if storedAuthor != objectids.UserIDFromTestNumber(73) || storedSection != "service_prompts" {
		t.Fatalf("stored actor/section = %s/%q, want 73/service_prompts", storedAuthor, storedSection)
	}

	updated, err := executor.Execute(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(73), internalUpdateConfiguration, map[string]any{
		"config_id": configurationID,
		"label":     "Renamed prompt",
		"shared":    true,
	})
	if err != nil || updated.status != http.StatusOK {
		t.Fatalf("update configuration: status=%d error=%v body=%s", updated.status, err, updated.body)
	}
	var storedLabel string
	var storedShared bool
	var storedData []byte
	if err := pool.QueryRow(ctx, `
		SELECT label, shared, data FROM p_00000000000000000000000000000001.configuration WHERE id = $1`, configurationID).
		Scan(&storedLabel, &storedShared, &storedData); err != nil {
		t.Fatalf("read updated configuration: %v", err)
	}
	if storedLabel != "Renamed prompt" || !storedShared ||
		!json.Valid(storedData) || !bytes.Contains(storedData, []byte("Route this request.")) {
		t.Fatalf("partial update changed unexpected data: label=%q shared=%v data=%s",
			storedLabel, storedShared, storedData)
	}

	read, err := executor.Execute(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(73), internalGetConfiguration, map[string]any{
		"config_id": configurationID,
	})
	if err != nil || read.status != http.StatusOK || !json.Valid(read.body) {
		t.Fatalf("get configuration: status=%d error=%v body=%s", read.status, err, read.body)
	}

	listed, err := executor.Execute(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(73), internalListConfigurations, map[string]any{
		"type": []any{"service_prompt"}, "limit": json.Number("10"),
	})
	if err != nil || listed.status != http.StatusOK || !json.Valid(listed.body) ||
		!bytes.Contains(listed.body, []byte("internal_prompt")) {
		t.Fatalf("list configuration: status=%d error=%v body=%s", listed.status, err, listed.body)
	}
}

func TestInternalConfigurationTracingContainmentMatchesCurrentPlatform(t *testing.T) {
	pool := newInternalApplicationsPool(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
		INSERT INTO public.auth_core__user (id, email, name)
		VALUES ('00000000-0000-0000-0000-000000000073', 'tracing-member@example.test', 'Tracing member')
		ON CONFLICT (id) DO NOTHING`); err != nil {
		t.Fatalf("seed tracing actor: %v", err)
	}
	assignConfigurationRole(t, pool, objectids.UserIDFromTestNumber(73), "editor")

	sealer, err := repos.NewCurrentSecretVaultRepository(pool, nil,
		repos.WithProjectVaultCreator(secretsapi.NewHandler(pool)))
	if err != nil {
		t.Fatal(err)
	}
	executor := newHandlerInternalConfigurationExecutor(
		configurationsapi.NewHandler(pool, configurationsapi.WithSecretSealer(sealer)), nil)
	createArguments := map[string]any{
		"elitea_title": "internal_tracing",
		"label":        "Internal tracing",
		"type":         "langfuse",
		"data": map[string]any{
			"base_url":   "https://tracing.example.test",
			"public_key": "fixture-public-key", "secret_key": "fixture-secret-key",
		},
	}
	refused, err := executor.Execute(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(73), internalCreateConfiguration, createArguments)
	if err != nil || refused.status != http.StatusForbidden {
		t.Fatalf("editor tracing create: status=%d error=%v body=%s", refused.status, err, refused.body)
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM p_00000000000000000000000000000001.configuration WHERE elitea_title = 'internal_tracing'`).
		Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("refused create persisted rows=%d error=%v", rows, err)
	}

	assignConfigurationRole(t, pool, objectids.UserIDFromTestNumber(73), "admin")
	created, err := executor.Execute(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(73), internalCreateConfiguration, createArguments)
	if err != nil || created.status != http.StatusCreated {
		t.Fatalf("admin tracing create: status=%d error=%v body=%s", created.status, err, created.body)
	}
	var createdBody map[string]any
	if err := json.Unmarshal(created.body, &createdBody); err != nil {
		t.Fatalf("decode tracing configuration: %v", err)
	}
	configurationID := scalarArgument(createdBody["id"])

	assignConfigurationRole(t, pool, objectids.UserIDFromTestNumber(73), "editor")
	read, err := executor.Execute(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(73), internalGetConfiguration, map[string]any{
		"config_id": configurationID,
	})
	if err != nil || read.status != http.StatusNotFound {
		t.Fatalf("editor tracing read: status=%d error=%v body=%s", read.status, err, read.body)
	}
	updated, err := executor.Execute(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(73), internalUpdateConfiguration, map[string]any{
		"config_id": configurationID, "label": "must not update",
	})
	if err != nil || updated.status != http.StatusForbidden {
		t.Fatalf("editor tracing update: status=%d error=%v body=%s", updated.status, err, updated.body)
	}

	if _, err := pool.Exec(ctx, `UPDATE centry.project SET name = 'project_user_00000000-0000-0000-0000-000000000073' WHERE id = $1`, dbtest.DefaultProject); err != nil {
		t.Fatalf("mark personal project: %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM public.auth_core__project_user_role WHERE project_id = $1 AND user_id = '00000000-0000-0000-0000-000000000073'`, dbtest.DefaultProject); err != nil {
		t.Fatalf("remove personal-project role assignment: %v", err)
	}
	read, err = executor.Execute(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(73), internalGetConfiguration, map[string]any{
		"config_id": configurationID,
	})
	if err != nil || read.status != http.StatusOK {
		t.Fatalf("personal-project tracing read: status=%d error=%v body=%s", read.status, err, read.body)
	}
	updated, err = executor.Execute(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(73), internalUpdateConfiguration, map[string]any{
		"config_id": configurationID, "label": "Personal tracing",
	})
	if err != nil || updated.status != http.StatusOK {
		t.Fatalf("personal-project tracing update: status=%d error=%v body=%s", updated.status, err, updated.body)
	}
}

// platformTextsActor answers the permissions it holds in every mode.
type platformTextsActor []string

func (a platformTextsActor) ResolvePermissions(context.Context, auth.User, string, string) (auth.PermissionResolution, error) {
	return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(73), Permissions: []string(a)}, nil
}

// The internal tools post_configurations_configurations and
// put_configurations_configuration (and the builder operations of the same
// names, which call the same executor) write a platform text only for an actor
// who holds platform.texts.manage; the project's own rights do not. Reads of
// the row stay open to the actor.
func TestInternalConfigurationToolsWritePlatformTextsOnlyWithThePermission(t *testing.T) {
	pool := newInternalApplicationsPool(t)
	ctx := context.Background()
	project, actor := objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(73)
	projectRights := []string{
		"configurations.configuration.create", "configurations.configuration.update",
		"configurations.configuration.delete", "configurations.configurations.list",
		"configurations.configuration.details", "models.project_settings.edit",
	}
	member := newHandlerInternalConfigurationExecutor(configurationsapi.NewHandler(pool,
		configurationsapi.WithPermissionResolver(platformTextsActor(projectRights))), nil)
	manager := newHandlerInternalConfigurationExecutor(configurationsapi.NewHandler(pool,
		configurationsapi.WithPermissionResolver(platformTextsActor(append(
			append([]string{}, projectRights...), adminaccess.PlatformTextsManage)))), nil)
	prompt := map[string]any{
		"elitea_title": "internal_prompt", "label": "Internal prompt", "type": "service_prompt",
		"data": map[string]any{"key": "router_assistant", "prompt": "Route this request."},
	}
	display := map[string]any{
		"elitea_title": "internal_display", "label": "Internal display", "type": "environment_settings",
		"data": map[string]any{"system_sender_name": "Helper", "error_toast_duration": json.Number("8000")},
	}

	for _, arguments := range []map[string]any{prompt, display} {
		refused, err := member.Execute(ctx, project, actor, internalCreateConfiguration, arguments)
		if err != nil || refused.status != http.StatusForbidden {
			t.Fatalf("create %v without the permission: status=%d error=%v body=%s", arguments["type"], refused.status, err, refused.body)
		}
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM p_00000000000000000000000000000001.configuration
		WHERE type IN ('service_prompt', 'environment_settings')`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("a refused create persisted rows=%d error=%v", rows, err)
	}

	var ids []string
	for _, arguments := range []map[string]any{prompt, display} {
		created, err := manager.Execute(ctx, project, actor, internalCreateConfiguration, arguments)
		if err != nil || created.status != http.StatusCreated {
			t.Fatalf("create %v with the permission: status=%d error=%v body=%s", arguments["type"], created.status, err, created.body)
		}
		var body map[string]any
		if err := json.Unmarshal(created.body, &body); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, scalarArgument(body["id"]))
	}

	for _, id := range ids {
		updated, err := member.Execute(ctx, project, actor, internalUpdateConfiguration, map[string]any{"config_id": id, "label": "Not allowed"})
		if err != nil || updated.status != http.StatusForbidden {
			t.Fatalf("update %s without the permission: status=%d error=%v body=%s", id, updated.status, err, updated.body)
		}
		read, err := member.Execute(ctx, project, actor, internalGetConfiguration, map[string]any{"config_id": id})
		if err != nil || read.status != http.StatusOK {
			t.Fatalf("read %s without the permission: status=%d error=%v body=%s", id, read.status, err, read.body)
		}
		allowed, err := manager.Execute(ctx, project, actor, internalUpdateConfiguration, map[string]any{"config_id": id, "label": "Allowed"})
		if err != nil || allowed.status != http.StatusOK {
			t.Fatalf("update %s with the permission: status=%d error=%v body=%s", id, allowed.status, err, allowed.body)
		}
	}
	listed, err := member.Execute(ctx, project, actor, internalListConfigurations, map[string]any{
		"type": []any{"service_prompt", "environment_settings"}, "limit": json.Number("10"),
	})
	if err != nil || listed.status != http.StatusOK || !bytes.Contains(listed.body, []byte("internal_prompt")) {
		t.Fatalf("list without the permission: status=%d error=%v body=%s", listed.status, err, listed.body)
	}
}

func assignConfigurationRole(t *testing.T, pool interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, userID objectids.UserID, role string) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
		INSERT INTO public.auth_core__project_role (project_id, name)
		VALUES ($1, 'admin'), ($1, 'editor')
		ON CONFLICT (project_id, name) DO NOTHING`, dbtest.DefaultProject); err != nil {
		t.Fatalf("seed project roles: %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM public.auth_core__project_user_role WHERE project_id = $1 AND user_id = $2`, dbtest.DefaultProject, userID); err != nil {
		t.Fatalf("clear actor roles: %v", err)
	}
	command, err := pool.Exec(ctx, `
		INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id)
		SELECT $1, $2, id
		FROM public.auth_core__project_role
		WHERE project_id = $1 AND name = $3`, dbtest.DefaultProject, userID, role)
	if err != nil {
		t.Fatalf("assign %s role: %v", role, err)
	}
	if command.RowsAffected() != 1 {
		t.Fatalf("assign %s role affected %d rows", role, command.RowsAffected())
	}
}
