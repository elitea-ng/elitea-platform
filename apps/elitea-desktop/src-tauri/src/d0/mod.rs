//! The temporary D0 assembler (ADR-0029 delivery phase D0): the first
//! runnable LOCAL agent turn, isolated in this one module.
//!
//! It composes the shared runtime's host interface
//! (`elitea_agent_runtime::host`) from desktop adapters and runs one
//! ordinary agent turn on the patched adk 2.2. Extraction stage 7 moves
//! assembly into the runtime; this module is then deleted and the adapters
//! (`model`, `remote_tools`, `approvals`, `events`) are what the desktop
//! host keeps.
//!
//! * [`api`] — the platform operations (resolved definition, local turn
//!   start/commit, remote toolkit call) over HTTPS with the native token;
//! * [`cache`] — the session's in-memory caches of the agent versions and
//!   the conversations' answering participants (a warm turn's one round trip);
//! * [`attachments`] — the images attached to a turn (#1229): checked,
//!   bounded and held in memory;
//! * [`catalogue`] — the project's chat models a turn's chosen model is
//!   checked against, and the family flag of reasoning replay (#1228);
//! * [`commits`] — a turn's commit after its `done`, one FIFO lane per
//!   conversation, retried with backoff;
//! * [`definition`] — what D0 runs, and the refusals for what it does not;
//! * [`model`] — `ModelTransport` over `/llm` (llm-wire + reqwest);
//! * [`remote_tools`] — `RemoteToolkit` tools (decision 3);
//! * [`child_agent`] — nested agents as cloud child turns (#1239);
//! * [`approvals`] — the person's prompt, bridged to the UI over IPC;
//! * [`memory`] — the person's memories as the runtime's `MemoryStore`
//!   (#1233), over the public memory routes;
//! * [`tools`] — the per-tool events, steps and before-images;
//! * [`subagents`] — the runtime's sub-agents on a workspace turn (#1226);
//! * [`processes`] — a workspace's background processes on the turn's
//!   stream and the `process://event` channel (#1223);
//! * [`lsp`] — a workspace's language servers (#1236): their settings and
//!   the `lsp://event` channel;
//! * [`recorder`] — what the commit and the changed-files card report;
//! * [`events`] — the `agent://event` stream;
//! * [`agent_state`] — a turn's live avatar state, derived from its events
//!   (ADR-0061 decision 4b);
//! * [`exchange`] — the person's Stop and Skip of a routed message's
//!   remaining agents (ADR-0061 decision 2c);
//! * [`mentions`] — the "@" file picker and a turn's referenced paths;
//! * [`skills`] — a skill picked with "/", applied to one turn;
//! * [`slash_commands`] — a custom command picked with "/", expanded and
//!   framed as the person's message;
//! * [`steering`] — the messages the person sends while a turn runs,
//!   taken by the agent loop at its next safe point;
//! * [`framing`] — framing text the instructions carry but do not author;
//! * [`environment`] — the host's `## Environment` section of the prompt;
//! * [`session`] — a turn's session: reopened from `sessions.sqlite`, seeded
//!   from the server conversation when it has nothing (the execution
//!   request's `chat_history` stays empty: the session carries the history);
//! * [`context`] — the model's context limits, the step compaction's budget,
//!   marker and meter (#1217);
//! * [`idle`] — an idle thread compacted while its prompt cache is warm;
//! * [`turn`] — the assembler and the host's turn table;
//! * [`unattended`] — an unattended turn's grant, the questions' waits and
//!   defaults, and the chain of automatic continuations (ADR-0045);
//! * [`goal`] — a chain's run brief and goal check (ADR-0045 decision 11).

pub mod agent_state;
pub mod api;
pub mod approvals;
pub mod attachments;
pub mod brief;
pub mod cache;
pub mod catalogue;
pub mod child_agent;
pub mod command_changes;
pub mod commits;
pub mod consult;
pub mod context;
pub mod definition;
pub mod environment;
pub mod events;
pub mod exchange;
pub mod floor;
pub mod framing;
pub mod goal;
pub mod hand_floor;
pub mod idle;
pub mod lsp;
pub mod memory;
pub mod mentions;
pub mod model;
pub mod outcome_kind;
pub mod processes;
pub mod recorder;
pub mod remote_tools;
pub mod resume;
pub mod run_clock;
pub mod session;
pub mod skills;
pub mod slash_commands;
pub mod steering;
pub mod subagents;
pub mod tools;
pub mod turn;
pub mod unattended;

#[cfg(all(test, unix))]
pub(crate) mod tests;
