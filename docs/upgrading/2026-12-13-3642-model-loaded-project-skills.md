# The model finds project skills; + → Skills pins (#3642)

**What changes.**

- An agent chat turn, a model chat turn and an Orchestrator turn can get the
  skill catalogue: the model lists project skills with `list_skills` and
  loads one with `load_skill` (ADR-0050 Amendment 3). The catalogue holds
  only skills the person the turn runs for can read (the caller, or the
  mandate holder on an unattended or heartbeat run), never one marked
  `disable_model_invocation`, never an untrusted skill and never an unpinned
  Marketplace listing. The same exclusions now apply to the Orchestrator's
  catalogue.
- An agent chat gets the catalogue only when its version has
  `meta.use_project_skills: true` ("Use project skills"). A new agent's first
  draft gets it on. **Existing agent versions keep the catalogue off until the
  owner turns it on** in a draft and publishes: a version without the key,
  and a draft made from one, is off, and a republish, a promotion or the
  demotion publish never turns it on.
- The conversation setting "Let the model use project skills" is on by
  default. It is stored in the new tenant table `conversation_skill_settings`
  (tenant migration 0260); a conversation with no row is on. Off means pins
  and picks only, for every agent and model of the conversation, the
  Orchestrator included.
- New route `PUT /api/v2/elitea_core/conversation_skill_settings/prompt_lib/{project_id}/{conversation_id}`
  (`updateConversationSkillSettings`), under `models.chat.conversation.update`
  and the conversation's write rule. `listConversationSkills` answers
  `model_skills`. Client contract 1.121.
- `list_skills` answers at most 50 entries and 16 KiB, each description cut to
  512 characters. A load past five skills or 64 KiB of skill text in a turn is
  refused to the model with the limit, and the turn goes on. A turn's
  catalogue holds at most 64 skills; a skill too large for its text budget is
  skipped and the next one taken.
- The Orchestrator's `search_capabilities` no longer returns skills: skills
  reach the model through `list_skills` only, so a search total counts what it
  can return. On a mandated run whose holder is not the caller the
  Orchestrator gets no project skills.
- When the conversation setting cannot be read, the turn runs without the
  catalogue and `listConversationSkills` answers `model_skills: false`; the
  turn is not refused.
- A skill the model loaded is recorded in `metadata.invoked_skills` with
  `loaded_by_model: true` and the `skill_version_id` it read.
- Both settings are audited: the version setting on the version saves, the
  conversation setting on its route.
- The web **+** menu's **Skills** row is a submenu (search, Create Skill, the
  project's skills); a switch pins or unpins.

**Who is affected.** Owners of agents who want the model to find project
skills; anyone who relies on a model chat or the Orchestrator using only
pinned and picked skills.

**What to do.** Nothing for existing agents: their versions stay off. To keep
a conversation on pins and picks only, turn its setting off. To let an
existing agent find skills, turn on **Use project skills** in a draft and
publish.

**Rollback.** An older release ignores `meta.use_project_skills` and the
`conversation_skill_settings` table and offers no catalogue to agent and
model chats; the Orchestrator's catalogue goes back to its earlier rules. The
table can stay.
