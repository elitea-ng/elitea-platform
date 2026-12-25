package guidswitch_test

// The storage, MCP, notification, suspension and signal objects after the switch
// (story #4683): each object has the GUID its row had in uuid, every column and
// document that names it names that GUID, and the lists keep the order they had
// before it (the old number is in seq).

import (
	"testing"

	"github.com/stretchr/testify/require"
)

const storageSignalRows = `
INSERT INTO elitea_storage.buckets (project_id, name) VALUES (1, 'b1'), (1, 'b2');
INSERT INTO elitea_storage.objects (bucket_id, key, byte_length) VALUES (2, 'k1', 3), (1, 'k2', 4), (2, 'k3', 5);
INSERT INTO elitea_mcp.registered_servers (project_id, name) VALUES (1, 's1'), (1, 's2');
INSERT INTO elitea_mcp.registered_tools (server_id, name, ordinal) VALUES (2, 't1', 0), (2, 't2', 1), (1, 't3', 0);
INSERT INTO elitea_runtime.execution_suspensions (scope, project_id, scope_key, reason, actor_id) VALUES
  ('project', 1, '1', 'first', 1), ('agent', 1, '2', 'second', 1), ('platform', NULL, NULL, 'third', 1);
INSERT INTO elitea_runtime.security_signal_reviews (signal_id, project_id, state, action, suspension_id, reviewer_user_id)
  VALUES (7, 1, 'resolved', 'suspend_agent', 2, 1), (8, 1, 'acknowledged', NULL, NULL, 1);
INSERT INTO elitea_runtime.security_signal_notification_routes (name, min_severity, min_confidence, project_ids, recipient_kind, recipient_user_ids, channels)
  VALUES ('route-a', 'high', 'medium', '{1}', 'users', '{1,2}', '{bell}'), ('route-b', 'low', 'low', '{}', 'users', '{2}', '{bell}');
INSERT INTO elitea_runtime.security_signal_windows (window_key, window_start, window_end, partition, project_id, signal_type, first_event_id, first_seen, last_seen)
  VALUES ('k1', now(), now() + interval '1 hour', '1', 1, 'a', gen_random_uuid(), now(), now()), ('k2', now(), now() + interval '1 hour', '1', 1, 'b', gen_random_uuid(), now(), now());
INSERT INTO elitea_runtime.security_signal_references (reference, window_id, created_at) VALUES (gen_random_uuid(), 2, now());
INSERT INTO centry.connector_requests (project_id, target_kind, target, toolkit_type, requested_by, platform_wide) VALUES
  (1, 'custom_mcp', 'https://one.example/mcp', 'mcp', 1, true), (1, 'custom_mcp', 'https://two.example/mcp', 'mcp', 2, true);
INSERT INTO elitea_lifecycle.attestations (tenant_project_id, kind, subject_type, subject_id, attester, recorded_by)
  VALUES (1, 'architecture', 'connector', '2', 'someone', 1), (1, 'architecture', 'release', '999', 'someone', 1);
INSERT INTO centry.notifications (uuid, is_seen, project_id, user_id, meta, event_type, created_at, updated_at) VALUES
  (gen_random_uuid(), false, 1, 1, '{"bucket_id": 2}', 'bucket_test', now() - interval '3 minutes', now()),
  (gen_random_uuid(), false, 1, 1, '{"suspension_id": 3}', 'suspension_test', now() - interval '2 minutes', now()),
  (gen_random_uuid(), true, 1, 2, '{"unrelated": 1}', 'other_test', now() - interval '1 minute', now());
`

func TestSwitchOfStorageMCPAndSuspensions(t *testing.T) {
	pool := realDatabase(t)
	exec(t, pool, realRows)
	exec(t, pool, storageSignalRows)
	of := func(table string) []string { return column(t, pool, `SELECT uuid::text FROM `+table+` ORDER BY id`) }
	buckets, objects := of("elitea_storage.buckets"), of("elitea_storage.objects")
	servers, tools := of("elitea_mcp.registered_servers"), of("elitea_mcp.registered_tools")
	suspensions := of("elitea_runtime.execution_suspensions")
	apps := of("p_1.applications")
	project1 := scalar[string](t, pool, `SELECT uuid::text FROM centry.project WHERE id = 1`)
	notices := column(t, pool, `SELECT uuid::text FROM centry.notifications ORDER BY id`)

	runCore(t, pool, 2)

	// Every object has the GUID of its row; the old number is the place in the order.
	require.Equal(t, buckets, column(t, pool, `SELECT id::text FROM elitea_storage.buckets ORDER BY seq`))
	require.Equal(t, servers, column(t, pool, `SELECT id::text FROM elitea_mcp.registered_servers ORDER BY seq`))
	require.Equal(t, tools, column(t, pool, `SELECT id::text FROM elitea_mcp.registered_tools ORDER BY seq`))
	require.Equal(t, suspensions, column(t, pool, `SELECT id::text FROM elitea_runtime.execution_suspensions ORDER BY seq`))
	require.Equal(t, notices, column(t, pool, `SELECT id::text FROM centry.notifications ORDER BY seq`), "the bell keeps its order")
	require.ElementsMatch(t, objects, column(t, pool, `SELECT id::text FROM elitea_storage.objects`))

	// The columns that name them.
	require.Equal(t, []string{buckets[1], buckets[0], buckets[1]},
		column(t, pool, `SELECT bucket_id::text FROM elitea_storage.objects ORDER BY created_at, key`))
	require.Equal(t, []string{servers[1], servers[1], servers[0]},
		column(t, pool, `SELECT server_id::text FROM elitea_mcp.registered_tools ORDER BY seq`))
	require.Equal(t, []string{"s1", "s2"}, column(t, pool, `SELECT name FROM elitea_mcp.registered_servers ORDER BY seq`))

	// The key of a suspension names the project or the agent by GUID.
	require.Equal(t, project1, scalar[string](t, pool, `SELECT scope_key FROM elitea_runtime.execution_suspensions WHERE reason = 'first'`))
	require.Equal(t, apps[1], scalar[string](t, pool, `SELECT scope_key FROM elitea_runtime.execution_suspensions WHERE reason = 'second'`))
	require.Zero(t, scalar[int](t, pool, `SELECT count(*) FROM elitea_runtime.execution_suspensions WHERE reason = 'third' AND scope_key IS NOT NULL`))

	// What a review and a notice say of a suspension or a bucket.
	require.Equal(t, suspensions[1], scalar[string](t, pool, `SELECT suspension_id::text FROM elitea_runtime.security_signal_reviews WHERE state = 'resolved'`))
	require.Zero(t, scalar[int](t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_reviews WHERE state = 'acknowledged' AND suspension_id IS NOT NULL`))
	require.JSONEq(t, `{"bucket_id": "`+buckets[1]+`"}`, scalar[string](t, pool, `SELECT meta::text FROM centry.notifications WHERE event_type = 'bucket_test'`))
	require.JSONEq(t, `{"suspension_id": "`+suspensions[2]+`"}`, scalar[string](t, pool, `SELECT meta::text FROM centry.notifications WHERE event_type = 'suspension_test'`))
}

func TestSwitchOfConnectorRequestsAndSignalRoutes(t *testing.T) {
	pool := realDatabase(t)
	exec(t, pool, realRows)
	exec(t, pool, storageSignalRows)
	of := func(table string) []string { return column(t, pool, `SELECT uuid::text FROM `+table+` ORDER BY id`) }
	requests, routes := of("centry.connector_requests"), of("elitea_runtime.security_signal_notification_routes")
	windows := of("elitea_runtime.security_signal_windows")
	project1 := scalar[string](t, pool, `SELECT uuid::text FROM centry.project WHERE id = 1`)
	users := of("public.auth_core__user")

	runCore(t, pool, 2)

	require.Equal(t, requests, column(t, pool, `SELECT id::text FROM centry.connector_requests ORDER BY seq`))
	require.Equal(t, project1+" "+users[0], scalar[string](t, pool, `SELECT project_id::text || ' ' || requested_by::text FROM centry.connector_requests WHERE seq = 1`))

	// The attestation of a connector names the request by GUID. A release that no
	// row has has no GUID, so its row is removed by the list of the object.
	require.Equal(t, requests[1], scalar[string](t, pool, `SELECT subject_id FROM elitea_lifecycle.attestations WHERE subject_type = 'connector'`))
	require.Zero(t, scalar[int](t, pool, `SELECT count(*) FROM elitea_lifecycle.attestations WHERE subject_type = 'release'`), "a release that never existed")

	// A route has a GUID, its order is its place in the list, and it names the
	// people and the projects it sends to by GUID.
	require.ElementsMatch(t, routes, column(t, pool, `SELECT id::text FROM elitea_runtime.security_signal_notification_routes`))
	require.Equal(t, `{`+project1+`}`, scalar[string](t, pool, `SELECT project_ids::text FROM elitea_runtime.security_signal_notification_routes WHERE name = 'route-a'`))
	require.Equal(t, `{`+users[0]+`,`+users[1]+`}`, scalar[string](t, pool, `SELECT recipient_user_ids::text FROM elitea_runtime.security_signal_notification_routes WHERE name = 'route-a'`))

	// A window has a GUID, and a reference of a notice names it.
	require.ElementsMatch(t, windows, column(t, pool, `SELECT id::text FROM elitea_runtime.security_signal_windows`))
	require.Equal(t, windows[1], scalar[string](t, pool, `SELECT window_id::text FROM elitea_runtime.security_signal_references`))
}

// A proposal of the workforce names an agent (a check of the table). When the
// agent is gone, the proposal goes with it, and the upgrade does not stop.
func TestSwitchRemovesAWorkforceProposalOfADeletedAgent(t *testing.T) {
	pool := realDatabase(t)
	exec(t, pool, realRows)
	exec(t, pool, `
INSERT INTO elitea_lifecycle.agent_workforce_proposals (project_id, application_id, kind, stage, source, proposed_by_user_id, rationale, evidence_digest)
VALUES (1, 1, 'dismiss', 'watch', 'person', 1, 'kept', repeat('a', 64)),
       (1, 987654, 'dismiss', 'retire', 'person', 1, 'of an agent that is gone', repeat('b', 64));`)
	apps := column(t, pool, `SELECT uuid::text FROM p_1.applications ORDER BY id`)

	runCore(t, pool, 2)

	require.Equal(t, []string{"kept"}, column(t, pool, `SELECT rationale FROM elitea_lifecycle.agent_workforce_proposals`))
	require.Equal(t, apps[0], scalar[string](t, pool, `SELECT application_id::text FROM elitea_lifecycle.agent_workforce_proposals`))
}
