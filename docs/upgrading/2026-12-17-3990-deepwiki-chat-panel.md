# DeepWiki chat: docked panel, full-height page, scope and model (#3990)

**What changed.** The DeepWiki chat is a panel beside the reader instead of
a modal drawer, and has a page of its own:

- On screens from 900 px the chat docks to the right of the page (480 px
  wide, resizable from 352 px to 800 px) and the page stays readable and
  scrollable. Below that it opens over the page as before. While it is
  docked, the **On this page** rail folds into its menu to make room.
- A new route, `/deepwiki/<toolkit>/ask`, shows the same chat at full height
  with the toolkit's saved conversations listed beside it.
  `?conversation=<id>` names the open conversation, so a reload or a shared
  link resumes it. The docked chat's expand button opens it; **Dock beside
  the wiki** returns to the reader with `?tab=ask`, which opens the docked
  chat on arrival and is then dropped from the address. Both hand-offs keep
  the reader's `?page=`, and are disabled while a question is running (the
  open page's poll is what files the answer). A link to a conversation older
  than the newest 20 is looked up by id.
- Every question has a scope, shown as a chip: **Whole wiki** sends no page,
  **This page** sends the page's manifest key in `context_paths` (pinned to
  the open version), and **This page › Section** also sends the section's
  text as the first `extra_context` file (cut to the existing 6000-character
  limit). When the reader's own files already take all five slots, the
  section text is left out rather than one of theirs. A page or section
  scope falls back to **Whole wiki** once the reader opens another page or
  version.
- Entry points: **Ask** in the header (whole wiki), **Ask about this page**
  in the table of contents rail (from 1200 px, chat closed) with up to three
  questions from the page's H2 headings, and an **Ask about this section** button on every heading.
  The search palette's Ask row (#3988) goes through the same scope: asked
  from a page it opens the chat scoped to that page, instead of adding the
  page to the hand-picked attachments.
- A model picker: **Default** sends the toolkit's `llm_model` as before; any
  other choice sends that model as the tool-level `llm_model` (and
  `llm_settings.model_name`). elitea-main already checks a tool-level model
  against the project's catalogue before answering with it, and refuses one
  that is not there with 400, which the chat now explains ("choose another
  model, or use the toolkit default"). A remembered model the catalogue no
  longer lists is ignored, for Inventory Ask too, and the default answers.
- While an answer runs, the composer's send button is **Stop**, which
  cancels the invocation through the existing
  `DELETE /deepwiki/invocations/…` route (as Inventory Ask's Stop does).
- A resumed conversation now loads its newest 200 message groups rather than
  its oldest 200.

**Shared code.** The Inventory Ask panel and the DeepWiki chat now use the
same pieces: `shared/api/toolkitConversations` (list, read, delete a
toolkit's saved conversations), `shared/ui/ChatDock` (the docked panel
shell), and `useToolkitModelChoice` / `ToolkitModelPicker` in
`widgets/llm-model-selector`. Two i18n keys moved:
`inventory.ask.modelDefault` and `inventory.ask.modelDefaultNone` are now
`widgets.llmModelSelector.toolkitDefault` and
`widgets.llmModelSelector.toolkitDefaultNone` (same text). The Inventory
model choice keeps its stored key.

**Not changed.** No API, contract, configuration or migration change. Mobile
has no DeepWiki screen; the desktop app shows the same chat as the web app.

**Operators.** Nothing to do. The end-to-end seed
(`apps/elitea-web/scripts/e2e-stack.sh`) adds a model catalogue row,
`E2E-DEEPWIKI-MODEL`, to the DeepWiki project 90200 for journey DWIKI-031.
