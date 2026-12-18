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
  the web app, on its Entities tab searched for the entity
  (`/inventory/{toolkit}?tab=entities&q=…`). For a stored answer the app reads those
  calls' outputs once with `getMessageTrace` and keeps only the entity names.
- **DeepWiki reading (#3994 L9).** Settings › **Wikis** lists the project's
  wiki toolkits. A wiki opens with its versions (newest first, **Latest**
  marked) and its page tree from the version 3 manifest; a page shows its
  Markdown, citation links (pinned to the wiki's commit) and its Mermaid
  diagrams, drawn in a sandboxed WebView (`react-native-webview`). A link to a
  section (`#slug`, from a citation or a Sources chip) scrolls to its heading.
  Read only: generating, editing and the wiki chat stay in the web app.
- **Diagrams draw offline.** The app ships Mermaid 12.4.1 (the web app's
  version, the `mermaid` dependency; `postinstall` copies its single-file build
  to an app asset) and runs it with `securityLevel: 'strict'` in a WebView whose
  content security policy allows no source at all and which never navigates
  away. Nothing is fetched to draw a diagram, and its source stays on the
  device. A diagram that fails to draw within 15 seconds shows its source with
  **View in the web app**. A page link opens at the section it names, and a
  link to a page the open version does not hold says so and offers the page
  tree.
- **Web links need a web sign-in.** An Inventory entity chip and **View in the
  web app** open the web app in the in-app browser, which does not share the
  app's sign-in: the first one asks the person to sign in there.

**Shared code.** The marker parser, source links, repository filter, page tree,
version list, skipped-capability parsing and the toolkit credential check moved
from apps/elitea-web into `@elitea/client-core` (`./wiki`, `./toolkit`,
`./stream`). The web app imports them from there; its behaviour is unchanged.

**Who is affected.** Mobile users, from the app build that carries this change.
The app adds `getToolkit`, `listObjects` and `downloadObject` to its declared
operations (contract/client-operations.json); they already exist in v2.yaml.
The Wikis row needs a workspace on client contract 1.65 or later. The desktop
app wraps the web build and is unchanged.

**What to do.** Nothing on the server. Ship a new store build: this change adds
native code (`react-native-webview` 14.0.1 and `expo-asset` ~58.0.21, the
versions Expo SDK 58 pins), so an over-the-air JavaScript update to an older
binary is not enough. An older binary that received this JavaScript could not
draw diagrams.
