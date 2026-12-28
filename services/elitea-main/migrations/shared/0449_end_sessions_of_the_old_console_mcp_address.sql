-- 0449_end_sessions_of_the_old_console_mcp_address.sql — the console's MCP
-- endpoint is /mcp/console. A sign-in or a session that was issued for
-- the endpoint at its previous path names a resource that no endpoint of this
-- release serves, and the setting that switches the endpoint off would no longer
-- find it. They end here, with the reason the switch uses (setting_off): the
-- sign-in requests that are not exchanged expire now, and every live session is
-- revoked the way nativeauth revokes a family (the access-token anchor and its
-- project binding go, the refresh successors are cleared, the assembler key
-- goes). An agent client signs in again at the new address.
--
-- The resource is compared by its path under any origin, like RevokeAudience.
-- No other resource is touched.

UPDATE elitea_auth.native_authorizations
SET expires_at = LEAST(expires_at, now()),
    code_expires_at = LEAST(code_expires_at, now())
WHERE status IN ('pending', 'approved')
  AND resource IS NOT NULL
  AND regexp_replace(resource, '^https?://[^/]+', '') = '/mcp/admin';

-- The tables below are present in a database that runs the whole corpus. The
-- token tables are absent when elitea-migrate runs this corpus against a
-- database that holds nothing else (see 0141), so each is guarded.
DO $$
DECLARE
    old_ids uuid[];
    old_tokens text[];
BEGIN
    SELECT coalesce(array_agg(id), '{}'), coalesce(array_agg(token_id::text) FILTER (WHERE token_id IS NOT NULL), '{}')
    INTO old_ids, old_tokens
    FROM elitea_auth.native_sessions
    WHERE revoked_at IS NULL
      AND resource IS NOT NULL
      AND regexp_replace(resource, '^https?://[^/]+', '') = '/mcp/admin';

    UPDATE elitea_auth.native_sessions
    SET revoked_at = now(), revoke_reason = 'setting_off', token_id = NULL
    WHERE id = ANY (old_ids);

    IF to_regclass('elitea_identity.token_project_binding') IS NOT NULL THEN
        EXECUTE 'DELETE FROM elitea_identity.token_project_binding WHERE token_id::text = ANY ($1)'
            USING old_tokens;
    END IF;
    IF to_regclass('public.auth_core__token') IS NOT NULL THEN
        EXECUTE 'DELETE FROM public.auth_core__token WHERE id::text = ANY ($1)'
            USING old_tokens;
    END IF;

    UPDATE elitea_auth.native_refresh_tokens
    SET successor_sealed = NULL
    WHERE session_id = ANY (old_ids) AND successor_sealed IS NOT NULL;

    IF to_regclass('elitea_auth.native_device_assembler_keys') IS NOT NULL THEN
        EXECUTE 'DELETE FROM elitea_auth.native_device_assembler_keys WHERE session_id = ANY ($1)'
            USING old_ids;
    END IF;
END
$$;
