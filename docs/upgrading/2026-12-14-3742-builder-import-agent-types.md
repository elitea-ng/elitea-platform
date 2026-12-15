# Agents: the builder, import and fork refuse agent types the runtime cannot run (#3742)

**What changed.** The Agent & Pipeline Builder offered ten agent types
(`react`, `elitea`, `dial`, `openai`, `codemie`, `raw`, `autogen`, `llama`,
`pipeline`, `xml`), and import and fork also stored `react` and `dial`. The
runtime runs only a plain agent (stored as `openai`) and `pipeline`, so an
agent created with any other type answered "Request refused: Configuration
type is not supported". The builder tool schema, the internal version update,
the internal application create, the REST application create and version
create/update routes, import and fork now share one list
(`openai`, `pipeline`). A write with another `agent_type` is refused with an
error that names the allowed values; omit `agent_type` for a plain agent.

**Who is affected.** API clients and files that set `agent_type`:

- Importing a file (or forking) whose `agent_type` is anything other than
  `agent`, `openai`, `pipeline` or empty is now refused on the agents error
  channel: `Import function has been failed: invalid agent_type: ...`.
- Builder create and update changesets, and the internal create and update
  version tools, answer 400 for another type.
- REST `POST /applications` (a version in `versions`), `POST /versions/...`
  and `PUT /version/...` answer 400 for an `agent_type` other than `openai` or
  `pipeline`. A value equal to the one the stored row already has is still
  accepted, so saving an older agent unchanged keeps working. An omitted or
  empty `agent_type` behaves as before.
- Agents already stored with another type are not changed, and editing them
  without changing `agent_type` still works.

`agent` (the runtime's name for a plain agent) is still accepted on every one of
these paths and is stored as `openai`.

**What to do.** Nothing on upgrade. Change `agent_type` in files you import to
`agent` or `pipeline`.
