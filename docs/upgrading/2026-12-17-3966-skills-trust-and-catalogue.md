# An agent's own skill is applied again; the model looks for project skills (#3966, #3967)

**What changed.**

- **#3966.** Since #3357 the worker reads a skill snapshot that names a skill
  version and states no trust as untrusted, and shows its text to the model as
  quoted data. The skills an agent version attaches were frozen with no trust,
  so every attached skill, and every skill of a sub-agent, reached the model
  inside an `<untrusted>` envelope and its instructions were ignored.
  elitea-main now states the trust of every attached skill when it freezes the
  version (`trust` on each entry of `version_details.skills`): a version made in
  the project, under any version name, is `trusted`; a version forked from
  another project whose text the project has not trusted (and whose publisher
  is not a trusted publisher) is `untrusted`, as before; a version that cannot
  be found is `untrusted`. A fork's trust is judged on the text that is frozen,
  so trusting a later edit never covers older text. An entry that names no
  version gets no `trust`, and the worker's own rule decides it. A `trust`
  value stored on the version is never taken. The read uses lineage and trust rows only, so it needs no signed-in
  caller and also covers a nested sub-agent's version.
- **#3967.** A turn whose skills come from the skill catalogue (ADR-0050
  amendment 3) now carries one fixed line in its instructions that tells the
  model project skills are available and to call `list_skills` before it
  answers a request a skill may fit. The catalogue itself is still not in the
  instructions. `list_skills` with a `query` now matches the words of the query
  (split at anything that is not a letter or a digit, words of three or more
  characters, a few common words left out) against the words of a skill's
  name, argument hint and a trusted skill's description; a query word matches a
  word that begins with it ("write" finds "writer", "sea" does not find
  "research"). The best matches come first: a skill whose whole name is in the
  query, or whose text holds the whole query as whole words, comes first. The
  line is left out when every catalogue skill is marked to be invoked by a
  person only. Before, the whole query had to appear as one exact phrase, so "sea
  poem" or "haiku poet" missed a skill named `haiku-poet` that is "for a poem
  about the sea".

**Who is affected.** Every agent with attached skills and every sub-agent with
skills: their skills are applied as instructions again. Model chats, the
Orchestrator, and agents with **Use project skills** on: the model now looks
for a project skill that fits. Integrations that read `list_skills` answers see
a different order when they pass a query, and skills that match some words of
the query rather than all of it. The run's **Loaded skill** step shows the
skill's text instead of an `<untrusted …>` envelope.

**What to do.** Nothing. No configuration, migration or API contract change.
The catalogue limits are unchanged: at most 64 skills read per turn (oldest
first; finding a skill past that window is #3656), 50 entries and 16 KiB per
`list_skills` answer.

**Rollback.** An older release freezes attached skills without trust again, so
the worker reads them as untrusted, and `list_skills` matches only an exact
phrase. Nothing is stored that an older release cannot read.
