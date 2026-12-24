# The old create route for an inbound trigger answers 409 (#4552)

**What changed.** `POST /api/v2/pipeline_triggers/prompt_lib/{project_id}/{version_id}` no longer makes a new trigger. For a version with no live trigger it answers 409 with `code: webhook_legacy_create_refused` and `webhooks_url`, the route that creates a webhook: `POST /api/v2/projects/{project_id}/application_versions/{version_id}/inbound_webhooks`. This covers every target kind, including `workspace_thread` and `external_condition_recheck`. A version that already has a live trigger is still rotated by the same call, and the read, reveal and revoke routes are unchanged. The existing trigger addresses keep working.

**Who is affected.** Scripts and clients that create a trigger through the old route, including the **Triggers & schedules** panel of the current web app until it moves to the new routes.

**What to do.** Create webhooks with the new route. The answer shows the secret once, and the new address is `/api/v2/hooks/<id>`. Nothing needs to be done for triggers that already exist. No migration or setting is needed; the rotation sweep job runs by itself.
