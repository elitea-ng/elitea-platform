# Pipelines: byte-exact `input`, envelopes at the model prompt (#2564, ADR-0058)

This note changes what the note
[2026-12-05-2564-user-turn-envelope-markers](2026-12-05-2564-user-turn-envelope-markers.md)
says for pipeline authors. Agents are not affected.

**What changes.**

- A pipeline's `input` and `messages` hold what the person typed, byte for
  byte. Before, they held the neutralised text (`&lt;untrusted` where the
  person typed `<untrusted`). An HTTP Request, code, database, toolkit, MCP,
  router, state modifier or printer node now reads the typed text
  unchanged.
- Attached files are no longer part of `input`. Before, the runtime joined
  their blocks to `input` after a line break. Now it keeps them apart and
  adds them, as it wrote them, after the person's text in a model prompt
  that includes the current message. **A node that read the attachment text
  from `input` outside a model (for example a code node) no longer sees
  it.**
- The envelope rule now applies where a pipeline builds a model prompt:
  an LLM node, a Decision node, and the task and variables an Agent node
  gives a saved agent. There the person's text is neutralised, and every
  value a node produced (HTTP, code, toolkit, MCP, database, LLM and agent
  output, state modifier, Map, Parallel, split-out and aggregate results)
  goes in an untrusted envelope with `source="pipeline:<kind>"`,
  `provenance="tool"` and `record="state:<key>"`. Before, those values
  reached the prompt as plain text, so content a node fetched could look
  like an envelope or be typed as the person's own text.
- A structured value (an object or a list) a node wrote and an Agent node
  maps into a variable keeps its type, with each string inside it in an
  envelope. A template of the saved agent that compares such a string to a
  fixed value no longer matches; read the field into an LLM node instead.
- So a prompt that interpolates node output now carries envelope tags
  around it, and the model's answers can change slightly. A value copied
  from `input` by a state modifier or code node is node output and is
  enveloped too.

**Paused runs.** A run that paused before the upgrade resumes:

- its stored `input` (neutralised, with attachment blocks joined in) reaches
  a model prompt neutralised as a whole, so attachment blocks saved in it
  arrive as plain text, not as attachment blocks;
- an LLM node waiting for a tool approval matches the prompt digest it saved
  and continues with the prompt built now; a fixed Parallel or Map branch
  frozen before the upgrade is thawed with its texts neutralised;
- an Agent node whose saved agent started before the upgrade continues with
  the arguments it started with.

**Replayed text.** Text a session or checkpoint saved before the upgrade
(the earlier turns of an agent conversation, a paused agent or pipeline run)
is neutralised when it is replayed to a model, as a fresh turn is. The
earlier note's limit ("replay their stored text as it was") no longer
applies. Text stored already neutralised is not escaped twice. One case
stays: an earlier message whose whole text is exactly a well-formed
participant envelope, with no attachment, cannot be told from one the worker
wrote and is read as an envelope.

**Rolling upgrade.** A worker of the previous release cannot read a fixed
Parallel or Map branch that a new worker froze. Do not run both releases on
the same runs; upgrade every worker before resuming paused runs.

**What to do.** Review pipelines that read attachment text from `input` in
a non-model node, and prompts whose wording assumes node output appears as
plain text. No migration, no setting. The envelope grammar stays version 1.
