# Mobile app: DeepWiki reading, Sources chips and the "tools not available" notice (#4016, #4010, #4044, #3994 L9)

**What changed.** The mobile app (apps/elitea-mobile) catches up with three web
features. Nothing changes on the server: no contract version, migration or
configuration.

- **"Some tools were not available in this reply" (#4044 item 1, #3592).** A
  finished answer shows the notice the web app shows, with each toolkit's name,
  type and reason, for example a toolkit whose credential was deleted
  (`toolkit.credential_unavailable`, #4028). The app reads the worker's
  `skipped_capabilities` from the answering agent's own `agent_start` or final
  frame while the answer streams, and from the answer's `meta` afterwards. One
  left-out tool is named only when the reply called it (#4051).
- **Participants (#4010).** A toolkit in the conversation that cannot run shows
  why under its row in the participants sheet: the reason the newest answer
  gave, or "Credential … is not found." when the toolkit's saved credential is
  gone from its project (the check the web panel makes, #4029). The check
  reads the toolkit (`getToolkit`) and the project's credential titles
  (`listConfigurations`), only while the sheet is open.
- **Sources (#4016).** An answer that cites `<wiki_page: …>`,
  `<code_source: …>` or `<document_source: …>` shows a **Sources** row of
  chips, read by the same parser as web (#4014). A wiki chip opens the page in
  the app's wiki reader when the answer queried exactly one wiki; a code chip is
  a label (a chat answer has no commit to pin lines to). Entities that an
  `inventory_search` call cited show as chips that open the Inventory graph in
  the web app, searched for the entity. For a stored answer the app reads those
  calls' outputs once with `getMessageTrace` and keeps only the entity names.
- **DeepWiki reading (#3994 L9).** Settings › **Wikis** lists the project's
  wiki toolkits. A wiki opens with its versions (newest first, **Latest**
  marked) and its page tree from the version 3 manifest; a page shows its
  Markdown, citation links (pinned to the wiki's commit) and diagrams as their
  source with **View in the web app**. Read only: generating, editing and the
  wiki chat stay in the web app.

**Shared code.** The marker parser, source links, repository filter, page tree,
version list, skipped-capability parsing and the toolkit credential check moved
from apps/elitea-web into `@elitea/client-core` (`./wiki`, `./toolkit`,
`./stream`). The web app imports them from there; its behaviour is unchanged.

**Who is affected.** Mobile users, from the app build that carries this change.
The app adds `getToolkit`, `listObjects` and `downloadObject` to its declared
operations (contract/client-operations.json); they already exist in v2.yaml.
The Wikis row needs a workspace on client contract 1.65 or later. The desktop
app wraps the web build and is unchanged.

**What to do.** Nothing on the server. Ship a new mobile build (JavaScript only;
no native module was added).
