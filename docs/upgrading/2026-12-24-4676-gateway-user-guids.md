# LLM gateway, grants and signals: users are GUIDs (#4676, ADR-0068 Amendment 3)

**What changed.** Everywhere the LLM gateway names a user, the user is its GUID: the signed `X-Elitea-User-Id` header, the credential
grant and its scope token (now version 3; version 2 is refused), the member budget scope (`{project GUID}:{user GUID}`, 73 characters),
throttle and guardrail rules (`scope.user_ids`), rate-limit buckets, the request log, the usage ledger and the security signals. Three
gRPC messages carry a user as GUID text under new field numbers (`ReportedSignalV1.actor_user_id`, `UnattendedGrantV1.owner_user_id`,
`DeleteMemoryUserRequest.user_id`).

**Who is affected.** Every operator. Roll elitea-main, the gateway, the scheduler, the worker and elitea-vector together: a grant of the
old version, a number in the user header or a message with the old field is not accepted. A request with a user header that is not the
GUID of a user is refused with `403` and the code `user_id_unreadable` (edge signal `reason:user_id_unreadable`); an empty header still
means a call that has no user.

**What to do.** Run the normal upgrade. The upgrade job converts stored rules: a throttle or guardrail rule whose `user_ids` holds a
value that is not a GUID is rejected whole (reason `user_id_unreadable`) and shows in the gateway log; fix or remove that rule.
