# Cross-tenant refusals raise access.cross_tenant signals (#2656, ADR-0058)

**What changes.**

- A request that reaches into a project outside the caller's reach now
  raises one `access.cross_tenant` signal (`medium`) in the partition of the
  project that was reached. The caller is named by a surrogate, and the
  caller's own project receives nothing. The refusals that raise it:
  - a project route that names a project the caller is not a member of
    (403), when the project exists;
  - an LLM call whose project selector header names a project the caller
    may not use (served from the caller's own project, as before), when the
    project exists and the caller is not a member;
  - an LLM call with a token bound to one project that selects another (400
    `project_scope_conflict`), when the selected project exists and the
    caller is not a member of it;
  - a conversation uuid of another project on any conversation route,
    including the chat attachment routes (404), when the conversation exists
    in exactly one other project and the caller is not a member of it.
- An LLM call with a token bound to an unavailable project (403
  `project_inactive`) raises `access.authz_denied` in the bound project.
- Every status and body is unchanged. The refusing code reads nothing extra;
  the existence and membership checks run when the signal is stored, off the
  request path. An id that exists nowhere, or in two projects, raises
  nothing. A conversation that never ran is not found.
- A foreign-entity signal carries the label `entity:conversation:<uuid>`,
  never a name. A repeated candidate (same reason, caller, project, entity)
  is checked once per minute.

**Who is affected.** SIEM and audit consumers of the signal export: the new
signals reach the ledger and, with the export switch on, the SIEM. A web
client that keeps a stale project selector after its user left the project
raises `selector_not_entitled` signals in that project; this is expected
noise. No migration, no Helm key, no contract change.

**What to do.** Nothing.
