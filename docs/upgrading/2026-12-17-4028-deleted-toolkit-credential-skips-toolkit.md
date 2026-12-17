# Chat: a toolkit whose credential was deleted is left out of the turn, not the turn refused (#4028, #4029, #4030)

**What changed.**

- **elitea-main (#4028).** When a toolkit's saved credential cannot be resolved
  for the person running the turn (deleted, or not shared with them), agent
  admission no longer refuses the whole turn with 422
  `unsupported_agent_execution` ("This agent turn requires the current execution
  path"). The toolkit is frozen into the execution input as a left-out entry:
  its identity and display name, empty `settings`, and
  `"unavailable_reason": "toolkit.credential_unavailable"`. Main logs
  `agent_toolkit_skipped reason_code=toolkit.credential_unavailable`. Every
  other settings failure (a malformed reference, a recursion, a sealed secret)
  still refuses the turn. A governed run (ADR-0039) also still refuses, with
  its named credential-admission reason: that is the decided behaviour, not a
  gap. This applies to chat
  toolkits, an agent's own toolkits, nested agents and Regenerate.
- **elitea-worker-rust (#4028).** The worker never builds a left-out entry. The
  run's `skipped_capabilities` notice and the model's opening notice name it
  with the new `reason_code: toolkit.credential_unavailable` (a registered fault code) and the reason "the
  credential this toolkit uses was deleted or is not shared with you: …". A
  saved pipeline whose LLM node selects such a toolkit runs without it; a
  Toolkit node on it is refused before the run as an unavailable tool. A direct tool run
  refuses a left-out entry; Main never sends one there.
- **Web (#4030).** A refused Regenerate shows the reason on the answer and keeps
  the earlier answer. An answer of the regenerate contract route that states a
  reason (a JSON body with `error`, `code`, `message` or `safe_message`; any
  status but 404/405) is now final: the client no longer falls back to the
  older trigger, which elitea-main answers 400. A bare failure (a proxy's
  502, no answer at all) still falls back.
- **Web (#4029).** The chat's Participants panel marks a toolkit whose
  credential is not found, with "Check the toolkit".

**Who is affected.** Chat users and API clients that start agent turns. A turn
that used to answer 422 for a deleted credential now runs. Clients that read
the execution input or the worker events see the new left-out entry and notice
reason. The desktop app (which wraps the web build) gets the web changes. The
mobile app runs the turn the same way but has no notice for left-out toolkits
yet; that, and a warning on an agent participant whose own toolkit's
credential is gone, are tracked in #4044.

**What to do.** Upgrade elitea-main and the worker together. A worker older
than this change does not know the left-out entry: it tries to build the
toolkit with empty settings and, for most toolkit types, leaves it out with a
generic "settings or credential are not usable" reason. No configuration,
migration or contract change.
