/**
 * Screenshot manifest. One entry per `<Screenshot id>` used anywhere under
 * `src/content/docs/`; `route` is the app's route for that screen.
 *
 * The committed image for an id is `src/screenshots/<id>.webp`.
 * `scripts/content.test.mjs` checks the set: every `Screenshot` usage has an
 * entry here, every committed image is referenced and at most 250 KB, no
 * two live screenshots are the same image, and a referenced id with no file
 * is on the pending register.
 *
 * The pending register, `scripts/screenshot-pending.json`, names every
 * screenshot that does not show its subject, or does not exist yet. Those
 * ids render the pending placeholder. The list only shrinks: remove an id
 * in the same change that commits its retaken file.
 *
 * Capture and retake run through `apps/elitea-web/scripts/docs-shots.ts`
 * against a seeded stack; it writes the WebP files into `src/screenshots/`.
 */

export interface ShotAction {
  /** `'click' | 'hover' | 'fill' | 'type' | 'press' | 'wait-for'` kept as a
   * free string: the capture script (docs-shots.ts, a Playwright driver) is
   * the one place that interprets it, and adding an action kind should not
   * require touching this type. */
  readonly type: string;
  readonly selector: string;
  readonly value?: string;
  /** How long a `wait-for` may wait, in milliseconds (default 20 000). */
  readonly timeoutMs?: number;
}

/**
 * The three storageState personas `playwright.config.ts` maintains
 * (`STORAGE_STATE.member` / `.admin` / `.chat`). `docs-shots.ts` signs in as
 * whichever one a shot names, falling back to its own `--persona` flag
 * (default `member`) when a shot omits this field.
 */
export type ShotPersona = "member" | "admin" | "chat";

export interface Shot {
  readonly id: string;
  /** Root-relative path into the running app, e.g. `/app/agents-hub`. */
  readonly route: string;
  readonly viewport: { readonly width: number; readonly height: number };
  /** Element to screenshot; the full viewport when absent. */
  readonly selector?: string;
  readonly actions?: readonly ShotAction[];
  /** CSS selectors to blank out before capture (timestamps, avatars, …). */
  readonly mask?: readonly string[];
  /** Which signed-in persona to capture the route as. Default: `member`. */
  readonly persona?: ShotPersona;
  /** Colour scheme to switch to (through the real toggle) before navigating.
   * Default: `light` — the PREAMBLE's decision 4 requires every committed
   * screenshot to be light-theme. */
  readonly theme?: "light" | "dark";
  /** Free-text authoring note (why this shot, what it should show). Never
   * read by `docs-shots.ts`; carried through so a writer's staging JSON and
   * the merged manifest say the same thing. */
  readonly notes?: string;
  /** Free-text description of the fixture this shot needs beyond the base
   * e2e seed (e.g. `"autotest_docs_agent"`) — documentation only, matched
   * against `docs-seed.ts`'s actual output by eye, not read by any script. */
  readonly seed?: string;
  /**
   * Overrides which `docs-seed.json` key resolves a route placeholder, for
   * the one case a name-based default cannot express: several shots share
   * the `:toolkitId` placeholder but want DIFFERENT seeded toolkits (most
   * want the github one; `test-tools-pane-result` wants the openapi one).
   * `docs-shots.ts` resolves `:name` from `seedMap[name]` by default (so
   * `:agentId` -> `seedMap.agentId`, `:pipelineId` -> `seedMap.pipelineId`,
   * `:toolkitId` -> `seedMap.toolkitId`, the github toolkit); a key present
   * here for the same placeholder name is used instead, e.g.
   * `{ toolkitId: 'openapiToolkitId' }`.
   */
  readonly placeholders?: Readonly<Record<string, string>>;
}

const DEFAULT_VIEWPORT = { width: 1440, height: 900 };

export const shots: readonly Shot[] = [
  {
    id: "chat-quick-start-composer",
    route: "/app/chat",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes:
      "Empty-state composer with model selector visible; open the + menu for the shot.",
  },
  {
    id: "chat-quick-start-participants",
    route: "/app/chat/:conversationId",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes:
      "Seed autotest_docs_conversation with autotest_docs_agent attached as a participant.",
  },
  {
    id: "connect-toolkits-type-grid",
    route: "/app/toolkits/create",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes: "Type tile grid, no seed beyond base.",
  },
  {
    id: "configure-ai-provider-form",
    route: "/app/settings/create-configuration/open_ai",
    viewport: DEFAULT_VIEWPORT,
    mask: ["api-key-field"],
    persona: "member",
    notes: "Mask the API key input.",
  },
  {
    id: "create-personal-token-generate",
    route: "/app/settings/create-personal-token",
    viewport: DEFAULT_VIEWPORT,
    // "Generate" is disabled until Name is filled (CreatePersonalToken.tsx has
    // no data-testid, so this fills by the field's own aria-label).
    actions: [
      { type: "fill", selector: "[aria-label='Name']", value: "autotest_docs_token_shot" },
      { type: "click", selector: "text=Generate" },
    ],
    mask: ["[data-testid='generated-token-value']"],
    persona: "member",
    notes: "Capture the generated-token dialog; mask the token value.",
  },
  {
    id: "create-secret-dialog",
    // `?createSecret=1` opens the dialog directly by URL (Secrets.tsx,
    // per e2e/journeys/settings/settings.secrets.spec.ts's own J21d test) —
    // reused here instead of hunting for a click target.
    route: "/app/settings/secrets?createSecret=1",
    viewport: DEFAULT_VIEWPORT,
    mask: ["secret-value-field"],
    persona: "member",
    notes: "Open the create-secret dialog.",
  },
  {
    id: "create-credential-form",
    route: "/app/credentials/create-credential/jira",
    viewport: DEFAULT_VIEWPORT,
    // Unlike the TOOLKIT create route (see toolkit-new-generic etc.), the
    // credentials create page's parent component DOES read `:credentialType`
    // directly off the URL — confirmed live, the Jira form renders with no
    // click needed.
    mask: ["secret-fields"],
    persona: "member",
    notes: "Jira credential form as a representative example.",
  },
  {
    id: "create-artifact-bucket",
    route: "/app/artifacts/create-bucket",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes:
      "Create-bucket dialog; a second crop of /artifacts file list is acceptable if the manifest needs two shots split into one.",
  },
  {
    id: "chat-conversation-list-folders",
    route: "/app/chat",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes: "Seed one folder and one pinned conversation beyond base seed.",
  },
  {
    id: "chat-conversation-view",
    route: "/app/chat/:conversationId",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes:
      "autotest_docs_conversation with 2-3 real turns (unit W4c, project docs-shots/9, real vLLM " +
      "model) — no mask needed now that the real-model lane landed real, non-secret text.",
  },
  {
    id: "chat-plus-menu-open",
    route: "/app/chat/:conversationId",
    viewport: DEFAULT_VIEWPORT,
    actions: [{ type: "click", selector: "[data-testid='plus-menu-button']" }],
    persona: "member",
    notes:
      "Open the composer + menu so Modules/Agents/Pipelines/Toolkits/MCPs categories are visible.",
  },
  {
    id: "attach-files-composer",
    route: "/app/chat/:conversationId",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes:
      "Attach a small file via page.setInputFiles to show the attachment chip before sending — " +
      "no such action kind exists in docs-shots.ts yet (still true, unit W4c). Now shows the real " +
      "autotest_docs_conversation (project docs-shots/9) instead of an empty composer, but without " +
      "an attachment chip.",
  },
  {
    id: "chat-canvas-code",
    route: "/app/chat/:conversationId",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes:
      "autotest_docs_conversation now has a real fenced-Python-function turn (unit W4c, real " +
      "vLLM lane), so the code block itself is real — but the canvas-from-selection gesture " +
      "(SelectableAnswerText.tsx, testid answer-text-item/canvas-create-from-selection; " +
      "docs-shots.ts's new 'select-text' action was added for it) never appears on the LAST " +
      "message in a conversation: measured live, `ApplicationAnswer.tsx` renders that one row " +
      "with `data-testid=\"skill-test-last-response\"` and its Markdown reaches the DOM with " +
      "NO `answer-text-item`/`canvas-create-from-selection` anywhere on the page — a composition " +
      "gap in the live app, not a driver bug (0 matches for either testid, confirmed via a raw " +
      "DOM dump). Shows the real code block without the selection affordance until that's fixed.",
  },
  {
    id: "chat-agent-inline-editor",
    route: "/app/chat/:conversationId",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes:
      "autotest_docs_agent as an existing participant; open its inline editor panel from chat — " +
      "no click action wired for it yet (unit W4c: same gap, now against the real conversation).",
  },
  {
    id: "agent-tools-menu-mcp-toggle",
    route: "/app/agents/latest/:agentId",
    viewport: DEFAULT_VIEWPORT,
    selector: "[data-testid='agent-toolkits-section']",
    persona: "member",
    notes:
      "autotest_docs_agent Tools section (ApplicationTools.tsx), cropped to the " +
      "agent-toolkits-section accordion: attached toolkit card plus the INTERNAL " +
      "TOOLS grid, where the 'Elitea MCP Tools' switch lives. A live dropdown-menu " +
      "capture (the '+ Tool' picker actually open) was tried and dropped as too " +
      "fragile (MUI popper positioning); the static section reads the same fact.",
  },
  {
    id: "agent-keep-ready-switch",
    route: "/app/agents/latest/:agentId",
    viewport: DEFAULT_VIEWPORT,
    // The one toolkit card with its Keep ready row, so this picture is not the whole Tools section
    // that agent-tools-menu-mcp-toggle shows.
    selector: "[data-testid='agent-toolkit-card']:has([data-testid$='-tokens']) >> nth=0",
    actions: [{ type: "wait-for", selector: "[data-testid$='-tokens']" }],
    persona: "member",
    seed: "autotest_docs_agent with its github toolkit attached and Keep ready on",
    notes:
      "ADR-0073: the Tools section of autotest_docs_agent, cropped to the agent-toolkits-section " +
      "accordion. The github toolkit card shows its Keep ready switch ON with the estimate " +
      "('Adds about N tokens to every request.') beside it. docs-seed attaches the toolkit with keep_ready.",
  },
  {
    id: "model-tools-in-requests-field",
    route: "/app/settings/create-configuration/llm_model",
    viewport: DEFAULT_VIEWPORT,
    // The capture waits for the field and crops to the field itself (the browser scrolls to it; it is
    // the last field of the form, under Maximum Input Tokens): when the field is not on the page, the
    // capture fails instead of showing another part of the form.
    selector: ".index-config-field:has-text('Tools in requests') >> nth=-1",
    actions: [{ type: "wait-for", selector: "text=Tools in requests" }],
    persona: "member",
    notes:
      "ADR-0073: the project model form (create a model configuration), cropped to the Tools in requests " +
      "field, set to Automatic, with its help text. The field is the last one of the form, after Maximum Input Tokens. Nothing to seed; the form is empty. The member " +
      "persona creates configurations in the personal project (Settings > AI configuration).",
  },
  {
    id: "chat-add-participant-dialog",
    route: "/app/chat/:conversationId",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes:
      "Add-participant dialog with the admin persona available to add — no click action wired " +
      "for it yet (unit W4c: same gap, now against the real conversation).",
  },
  {
    id: "user-public-agents-list",
    route: "/app/user-public/agents",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes: "One published agent visible with a Public badge.",
  },
  {
    id: "chat-context-budget-widget",
    route: "/app/settings/memory",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes: "Context-window management settings; expanded view.",
  },
  {
    id: "chat-hitl-authorization-card",
    route: "/app/chat/:conversationId",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes:
      "Requires admin to set one github tool as sensitive first; scripted tool call or real-model " +
      "lane to trigger the confirm card. Unit W4c: the real-model lane now exists (project " +
      "docs-shots/9), but no turn was scripted to trigger a sensitive-tool confirm specifically — " +
      "still shows the plain real conversation, not the HITL card.",
  },
  {
    id: "indexes-tab-empty",
    route: "/app/toolkits/all/:toolkitId",
    viewport: DEFAULT_VIEWPORT,
    // Every "Indexes tab" shot below was landing on the default Configuration
    // tab (confirmed live: five of these plus `mcp-tool-selection` were
    // byte-identical) — none had an action to click the tab. EditToolkit.tsx's
    // second `BaseTab` is literally labelled "Indexes".
    actions: [{ type: "click", selector: "role=tab[name='Indexes']" }],
    persona: "member",
    notes:
      "autotest_docs_github toolkit, Indexes tab, no index created yet. Unit W4c: this (and its 4 " +
      "siblings below) previously FAILED outright (30s timeout on the tab click) — not a selector bug, " +
      "but the same project-pinning bug `--project-id`/`--project-name` fixes: captured against " +
      "\"Default Project\", whose toolkit id 1 is a different/nonexistent toolkit, so no \"Indexes\" " +
      "tab ever rendered. Fixed by capturing against project docs-shots/9. Tried live to actually " +
      "start an index (`POST test_toolkit_tool …tool_name=index_data`, unit W4c): the DEPLOYMENT then " +
      "had no public `elitea-pgvector` configuration (the per-project store, since removed by issue 1359; " +
      "indexes now live in Qdrant behind elitea-vector) — a stack-wide gap, not a per-project one, so " +
      "indexing stayed off regardless of which project was targeted. A capture stack needs elitea-vector " +
      "enabled and an embedding model to show a real index. Stays limited to this real empty state.",
  },
  {
    id: "index-create-form",
    route: "/app/toolkits/all/:toolkitId",
    viewport: DEFAULT_VIEWPORT,
    actions: [{ type: "click", selector: "role=tab[name='Indexes']" }],
    persona: "member",
    notes:
      "Indexes tab create-index dialog; needs elitea-vector enabled and an embedding model seeded — " +
      "this docs seed does not open the dialog itself (no confirmed 'Add index' selector), so " +
      "this currently shows the Indexes tab's own empty/list state, not the dialog. Unit W4c: now " +
      "captured for real (see indexes-tab-empty's note on the project-pinning fix and the " +
      "deployment-wide missing-vector-store root cause) instead of failing outright.",
  },
  {
    id: "index-details-panel",
    route: "/app/toolkits/all/:toolkitId",
    viewport: DEFAULT_VIEWPORT,
    actions: [{ type: "click", selector: "role=tab[name='Indexes']" }],
    persona: "member",
    notes:
      "Index detail view with configuration and reindex/delete actions — needs an actual " +
      "index run, which this stack cannot produce (see indexes-tab-empty's note: no vector store " +
      "on this deployment). Unit W4c: now captured for real (project " +
      "docs-shots/9) instead of failing outright; still shows the same empty Indexes tab.",
  },
  {
    id: "index-history-list",
    route: "/app/toolkits/all/:toolkitId",
    viewport: DEFAULT_VIEWPORT,
    actions: [{ type: "click", selector: "role=tab[name='Indexes']" }],
    persona: "member",
    notes:
      "Index history list; needs at least one prior indexing run, which this stack cannot " +
      "produce (see indexes-tab-empty's note). Unit W4c: now captured for real instead of failing " +
      "outright; still shows the same empty Indexes tab.",
  },
  {
    id: "toolkit-index-search-tools",
    route: "/app/toolkits/all/:toolkitId",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes:
      "Tools list showing index_data/search_data toggles — this is the CONFIGURATION tab " +
      "(not Indexes): the toggles are two entries in the toolkit's own selected_tools list, " +
      "which docs-seed.ts populates for github when this deployment's catalogue offers them.",
  },
  {
    id: "index-schedule-form",
    route: "/app/toolkits/all/:toolkitId",
    viewport: DEFAULT_VIEWPORT,
    actions: [{ type: "click", selector: "role=tab[name='Indexes']" }],
    persona: "member",
    notes:
      "Indexes tab schedule form with a cron expression — needs an actual index to attach a " +
      "schedule to, which this stack cannot produce (see indexes-tab-empty's note). Unit W4c: now " +
      "captured for real instead of failing outright; still shows the same empty Indexes tab.",
  },
  {
    id: "index-source-create-form",
    route: "/app/toolkits/create/confluence",
    viewport: DEFAULT_VIEWPORT,
    // `create.$toolkitType.tsx` is an empty child route — the URL segment is
    // never read; the type is selected by clicking its tile (confirmed live).
    actions: [{ type: "click", selector: "text=Confluence" }],
    persona: "member",
    notes:
      "Representative create form for one index-capable source; swap route per source if multiple shots are wanted.",
  },
  {
    id: "build-agent-with-ai-dialog",
    route: "/app/agents/create",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes:
      "Build with AI dialog before submit (real answer needs the real-model lane).",
  },
  {
    id: "agent-save-as-version-dialog",
    route: "/app/agents/latest/:agentId",
    viewport: DEFAULT_VIEWPORT,
    actions: [{ type: "click", selector: "text=Save As Version" }],
    persona: "member",
    notes:
      "autotest_docs_agent (createAgentWithVersion fixture), Save As Version dialog open.",
  },
  {
    id: "fork-agent-dialog",
    route: "/app/agents/latest/:agentId",
    viewport: DEFAULT_VIEWPORT,
    actions: [
      { type: "click", selector: "[data-testid='agent-lifecycle-menu-button']" },
      { type: "click", selector: "[data-testid='agent-fork-menuitem']" },
    ],
    persona: "member",
    notes:
      "Fork action from the agent's lifecycle menu (EntityLifecycleMenu.tsx), target-project selector visible.",
  },
  {
    id: "entity-export-menu",
    route: "/app/agents/latest/:agentId",
    viewport: DEFAULT_VIEWPORT,
    actions: [{ type: "click", selector: "[data-testid='agent-lifecycle-menu-button']" }],
    persona: "member",
    notes: "Export option in the lifecycle menu (EntityLifecycleMenu.tsx).",
  },
  {
    id: "entity-import-dialog",
    route: "/app/agents/latest",
    viewport: DEFAULT_VIEWPORT,
    actions: [{ type: "click", selector: "[data-testid='agents-import-button']" }],
    persona: "member",
    notes:
      "Import dialog with an entity summary from a sample export file — docs-shots.ts's action " +
      "vocabulary has no file-upload step, so this shows the empty import dialog only, not a " +
      "parsed file summary.",
  },
  {
    id: "agent-publish-dialog",
    route: "/app/agents/latest/:agentId",
    viewport: DEFAULT_VIEWPORT,
    actions: [
      { type: "click", selector: "[data-testid='agent-lifecycle-menu-button']" },
      { type: "click", selector: "[data-testid='agent-publish-menuitem']" },
    ],
    persona: "member",
    notes: "Publish version dialog; publishing_enabled is on by default (confirmed live).",
  },
  {
    id: "pipeline-flow-overview",
    route: "/app/pipelines/latest/:pipelineId",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes:
      "autotest_docs_pipeline (llm -> decision -> printer), entry point marked.",
  },
  {
    id: "pipeline-add-node-menu",
    route: "/app/pipelines/latest/:pipelineId",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes: "Add-node menu open, showing only the nine runtime-admitted types.",
  },
  {
    id: "pipeline-yaml-editor",
    route: "/app/pipelines/latest/:pipelineId",
    viewport: DEFAULT_VIEWPORT,
    // EditorPanel.tsx's mode toggle is generated from `Object.entries(PipelineEditorMode)`
    // so its labels are the enum's own keys — "Flow" and "Yaml".
    actions: [{ type: "click", selector: "text=Yaml" }],
    persona: "member",
    notes: "YAML/editor panel tab.",
  },
  {
    id: "pipeline-run-state-dialog",
    route: "/app/pipelines/latest/:pipelineId",
    viewport: DEFAULT_VIEWPORT,
    mask: ["run-output-text"],
    persona: "member",
    notes:
      "Run state dialog; needs a run from the real-model lane or a scripted trigger.",
  },
  {
    id: "pipeline-structure-states-sidebar",
    route: "/app/pipelines/latest/:pipelineId",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes: "Flow editor States sidebar open, input/messages toggles visible.",
  },
  {
    id: "pipeline-nodes-add-menu",
    route: "/app/pipelines/latest/:pipelineId",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes:
      "Same Add-node menu shot as pipeline-add-node-menu; kept separate id per its own page.",
  },
  {
    id: "pipeline-hitl-node",
    route: "/app/pipelines/latest/:pipelineId",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes:
      "Pipeline containing a HITL node with Approve/Edit/Reject routes configured; select the node to show its config panel.",
  },
  {
    id: "pipeline-toolkit-node",
    route: "/app/pipelines/latest/:pipelineId",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes:
      "Pipeline containing a Toolkit node; select it to show input-mapping fields.",
  },
  {
    id: "pipeline-decision-node",
    route: "/app/pipelines/latest/:pipelineId",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes:
      "Pipeline containing a Decision node; select it to show the description and named outputs.",
  },
  {
    id: "pipeline-trigger-schedule-panel",
    route: "/app/pipelines/latest/:pipelineId",
    viewport: DEFAULT_VIEWPORT,
    mask: ["trigger-url"],
    persona: "member",
    notes: "Triggers & schedules panel; mask the secret webhook URL.",
  },
  {
    id: "webhooks-settings-table",
    // #876's second half: the outbound webhook registry's Settings page,
    // with its "Recent deliveries" expandable row.
    route: "/app/settings/webhooks",
    viewport: DEFAULT_VIEWPORT,
    mask: ["webhook-secret"],
    persona: "member",
    notes: "Webhooks settings table; mask the live secret column.",
  },
  {
    id: "credential-select-dropdown",
    route: "/app/toolkits/create/jira",
    viewport: DEFAULT_VIEWPORT,
    // `create.$toolkitType.tsx` is an empty child route (no component reads
    // the URL segment) — select the type by clicking its tile first, then
    // open its credential select.
    actions: [
      { type: "click", selector: "text=Jira" },
      { type: "click", selector: "text=Jira Configuration" },
    ],
    persona: "member",
    notes: "Credential select dropdown in the toolkit creation form.",
  },
  {
    id: "jira-toolkit-create-form",
    route: "/app/toolkits/create/jira",
    viewport: DEFAULT_VIEWPORT,
    actions: [{ type: "click", selector: "text=Jira" }],
    persona: "member",
    notes: "Jira create-toolkit form, first screen.",
  },
  {
    id: "test-tools-pane-result",
    route: "/app/toolkits/all/:toolkitId",
    viewport: DEFAULT_VIEWPORT,
    mask: ["error-body"],
    persona: "member",
    placeholders: { toolkitId: "openapiToolkitId" },
    notes:
      "autotest_docs_openapi Test tools pane; an unroutable target gives an acceptable error result, mask the error body.",
  },
  {
    id: "chat-sidebar-folder",
    route: "/app/chat",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes:
      "Sidebar folder containing conversations, from the organizing-entities seed.",
  },
  {
    id: "entities-pin-action",
    route: "/app/agents/latest",
    viewport: DEFAULT_VIEWPORT,
    actions: [{ type: "hover", selector: "text=autotest_docs_agent" }],
    persona: "member",
    notes: "Entity list row with the pin action highlighted (hover reveals the row's actions).",
  },
  {
    id: "entities-search-and-tags",
    route: "/app/agents/latest",
    viewport: DEFAULT_VIEWPORT,
    actions: [{ type: "click", selector: "[data-testid='agent-search-input']" }],
    persona: "member",
    notes:
      "Search box focused; tag chips from the docs seed's two tags render as their numeric " +
      "ids on the card (a real product display gap — the card shows tag ids, not tag names), " +
      "not names.",
  },
  {
    id: "overview-sidebar",
    route: "/app/chat",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes:
      "Sidebar with main menu items and project selector visible; no extra seed needed.",
  },
  {
    id: "chat-conversation",
    route: "/app/chat/:conversationId",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes:
      "Real-model E2E lane landed (unit W4c, project docs-shots/9) — no mask needed.",
    seed: "autotest_docs_conversation",
  },
  {
    id: "agents-list",
    route: "/app/agents/latest",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    seed: "autotest_docs_agent",
  },
  {
    id: "pipelines-flow-editor",
    route: "/app/pipelines/latest/:pipelineId",
    viewport: DEFAULT_VIEWPORT,
    // `[data-testid='flow-editor']` does not exist anywhere in
    // features/pipelines — the flow canvas is `@xyflow/react`'s own
    // `<ReactFlow>`, whose root always carries the library's OWN `.react-flow`
    // class (confirmed live: the invented testid timed out, `.react-flow` did
    // not).
    selector: ".react-flow",
    persona: "member",
    seed: "autotest_docs_pipeline",
  },
  {
    id: "skills-list",
    route: "/app/skills/all",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes:
      "Use a team or personal project.",
    seed: "autotest_docs_skill",
  },
  {
    id: "toolkits-list",
    route: "/app/toolkits/all",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    seed: "autotest_docs_github",
  },
  {
    id: "mcps-list",
    route: "/app/mcps/all",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes:
      "Requires admin flag mcp_in_menu_enabled turned on for the seeded project.",
  },
  {
    id: "apps-catalog",
    route: "/app/apps/catalog",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes:
      "Needs one catalogue app with the request-access button (centry.moderation_state flow enabled).",
  },
  {
    id: "credentials-list",
    route: "/app/credentials/all",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    seed: "autotest_docs_github_cred",
  },
  {
    id: "artifacts-buckets",
    route: "/app/artifacts",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes: "Requires ELITEA_ARTIFACTS_ENABLED.",
    seed: "autotest_docs_bucket + 2 files",
  },
  {
    id: "landing-workspace",
    route: "/app/chat",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes:
      "Landing hero. Needs a seeded demo project with business data: a support " +
      "agent conversation that summarises escalations, and team chats in the " +
      "sidebar. No autotest or e2e names in frame. The committed file was " +
      "captured from the real web UI with seeded demo data.",
  },
  {
    id: "landing-console",
    route: "/console",
    viewport: { width: 1440, height: 800 },
    persona: "admin",
    notes:
      "Landing, identity and security section: the Console home. The committed file is the top 800 " +
      "pixels of admin-overview-nav, without the account name of the test stack at the bottom.",
  },
  {
    id: "catalog-agents",
    route: "/app/marketplace",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes: "Needs one published agent (publish route router.go:3048).",
  },
  {
    id: "deepwiki-workspace",
    route: "/app/deepwiki/:toolkitId",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    placeholders: { toolkitId: "wikiToolkitId" },
    notes:
      "docs-seed.ts's createWikiToolkit seeds a real `wikis`-type toolkit over elitea-ng/elitea-platform " +
      "in project docs-shots/9. Unit W4c captured this correctly for the first time (project pinning " +
      "fixed): the real, un-generated \"No wiki yet\" empty state with the Generate-wiki control — " +
      "replacing an earlier committed webp that was an outright error (\"The wikis for this project " +
      "could not be loaded\", captured against the wrong project). Generation itself was NOT retried " +
      "this unit (per the coordinator's note: known-broken, do not retry) — unit W4b already reproduced " +
      "the DeepWiki host container's callback-CA bind mount failure (`/certs/ca.crt`, pointing at a " +
      "since-removed worktree), and fixing it needs a container recreate, out of scope for a docs-shots " +
      "unit. Recapture with the generated wiki once that mount is fixed.",
  },
  {
    id: "inventory-workspace",
    route: "/app/inventory/:toolkitId",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes:
      "Needs an inventory toolkit with at least one ingested source, AND the Inventory service " +
      "composed at all. Confirmed absent on `elitea-standalone` (unit W4c): `podman ps` has no " +
      "inventory container, elitea-main's own logs show a continuous provider-registration probe " +
      "failure (`dial tcp: lookup elitea-inventory on … no such host`), and the route itself now " +
      "answers the app's global 404 rather than any inventory UI. Webp intentionally not committed " +
      "(a placeholder renders instead) — the previously committed one was a stale, wrong-project " +
      "\"Reading the source status…\" spinner, less accurate than no image at all. Recapture on a " +
      "stack that actually composes Inventory.",
  },
  {
    id: "help-center",
    route: "/app/help-center",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes: "Needs admin Configuration › Resources with 2+ links configured.",
  },
  {
    id: "support-assistant",
    route: "/app/chat",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes:
      "Needs support_assistant section enabled with a support_project_id; open the widget before capturing.",
  },
  {
    id: "settings-drawer",
    route: "/app/settings/project-general",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
  },
  {
    id: "settings-general",
    route: "/app/settings/project-general",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
  },
  {
    id: "settings-secrets",
    route: "/app/settings/secrets",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    seed: "autotest_docs_secret",
  },
  {
    id: "settings-ai-providers",
    route: "/app/settings/model-configuration",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    seed: "ai_credentials fixture (.invalid base)",
  },
  {
    id: "settings-analytics",
    route: "/app/settings/analytics",
    viewport: DEFAULT_VIEWPORT,
    persona: "admin",
    notes:
      "Requires admin flag analytics_enabled and some llm_usage_events rows (real-model lane or " +
      "gateway mock). Unit W4c: tried against project docs-shots/9 (which now has 3 real chat turns " +
      "AND analytics_enabled written by docs-seed.ts) and got WORSE, not better — \"Failed to load " +
      "analytics data.\" `--project-id`/`--project-name` only pins the client's OWN believed project " +
      "(localStorage/sessionStorage); it does not make the ADMIN persona an actual member of a project " +
      "docs-seed.ts created with `project_admin_email: e2e-member@autotest.local` as its admin — the " +
      "sidebar's own project switcher (a real API read) showed \"No projects\" for this admin identity, " +
      "so the analytics read 500s. Also: this deployment's `gateway.llm_usage_events` table has 0 rows " +
      "project-wide even after 3 real vLLM turns — those turns did not go through whatever code path " +
      "populates it. Reverted to the prior (still-limited, non-error) capture rather than commit an " +
      "error page. Fixing this for real needs either adding the admin persona to the project or an " +
      "admin-scoped analytics read that does not require project membership.",
  },
  {
    id: "settings-usage",
    route: "/app/settings/analytics?tab=spend",
    viewport: DEFAULT_VIEWPORT,
    persona: "admin",
    notes:
      "Requires admin flag cost_budgets_enabled (compile-time only, see docs-seed.ts's own notes). " +
      "Unit W4c: same admin-persona-not-a-project-member finding as settings-analytics (\"Failed to " +
      "load usage for this project.\") — reverted, not committed.",
  },
  {
    id: "settings-profile",
    route: "/app/settings/preferences#account",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
  },
  {
    id: "settings-preferences",
    route: "/app/settings/preferences",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
  },
  {
    id: "settings-ai-personality",
    route: "/app/settings/ai-personality",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
  },
  {
    id: "settings-memory",
    route: "/app/settings/memory",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
  },
  {
    id: "settings-tokens",
    route: "/app/settings/tokens",
    viewport: DEFAULT_VIEWPORT,
    mask: ["[data-testid='generated-token-value']"],
    persona: "member",
    seed: "one token created by the docs seed",
  },
  {
    id: "notifications-page",
    route: "/app/notifications",
    viewport: DEFAULT_VIEWPORT,
    persona: "admin",
    notes:
      "Trigger one app-request decision as admin first, and let one security signal repeat, so the page shows a grouped row and a single row.",
  },
  {
    id: "notifications-bell",
    route: "/app/chat",
    viewport: DEFAULT_VIEWPORT,
    persona: "admin",
    actions: [{ type: "click", selector: "[data-testid='sidebar-notification-button']" }],
    selector: "[data-testid='sidebar-notification-scroll-area']",
    notes: "Same seed as notifications-page; the panel opens on Unread.",
  },
  {
    id: "internal-tools-menu",
    route: "/app/agents/latest/:agentId",
    viewport: DEFAULT_VIEWPORT,
    selector: "[data-testid='agent-toolkits-section']",
    persona: "member",
    notes:
      "Open the Tools › Modules list; never shoot a module actually running unless the deployment's worker is Python. Same real container as agent-tools-menu-mcp-toggle (ApplicationTools.tsx's agent-toolkits-section accordion) — ToolMenu.tsx itself has no testid.",
    seed: "autotest_docs_agent",
  },
  {
    id: "toolkit-new-generic",
    route: "/app/toolkits/create/confluence",
    viewport: DEFAULT_VIEWPORT,
    // `create.$toolkitType.tsx` is an empty child route — select the type by
    // clicking its tile (confirmed live; the URL segment alone is a no-op).
    actions: [{ type: "click", selector: "text=Confluence" }],
    persona: "member",
    notes:
      "Generic saved-credential toolkit create form, captured once against Confluence and reused across every toolkit page whose form is just a category/label/credential-select (ado_boards, ado_plans, ado_repos, ado_wiki, aha, bitbucket, confluence, figma, github, gitlab, gitlab_org, google_places, jira, openapi, postman, powerpoint (pptx), qtest, rally, reportportal (report_portal), salesforce, servicenow (service_now), sharepoint, slack, sonar, sql, testIO (testio), testrail, xray (xray_cloud), zephyr_enterprise, zephyr_scale). Only the type label in the header differs between these; do not create a per-type capture for any of them.",
  },
  {
    id: "toolkit-new-artifact",
    route: "/app/toolkits/create/artifact",
    viewport: DEFAULT_VIEWPORT,
    actions: [{ type: "click", selector: "role=button[name='Artifact']" }],
    persona: "member",
    notes:
      "Built-in Artifact toolkit form differs from the generic saved-credential form (bucket picker, no vendor credential) — distinct capture from toolkit-new-generic.",
  },
  {
    id: "toolkit-new-memory",
    route: "/app/toolkits/create/memory",
    viewport: DEFAULT_VIEWPORT,
    actions: [{ type: "click", selector: "text=Memory" }],
    persona: "member",
    notes:
      "Built-in Memory toolkit form (no credential, no vendor auth) — distinct capture from toolkit-new-generic.",
  },
  {
    id: "toolkit-new-other-toolkits",
    route: "/app/toolkits/create",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes:
      "Type picker tile grid, for the other-toolkits reference page. The batch-C staging entry named a 'filter category: cloud' action with no selector and no defined mechanism (not a valid ShotAction) — its own fallback clause applies: the unfiltered grid is captured instead, per its note.",
  },
  {
    id: "mcp-server-token",
    route: "/app/settings/tokens",
    viewport: DEFAULT_VIEWPORT,
    mask: ["token value cells"],
    persona: "member",
    notes:
      "Personal access tokens list/create page. Shared between integrations/mcp/mcp-server and integrations/third-party-integrations/api-usage — capture once.",
  },
  {
    id: "mcp-tool-selection",
    route: "/app/toolkits/all/:toolkitId",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes:
      "There is no separate 'Tools tab' — EditToolkit.tsx has only Configuration " +
      "and Indexes tabs (confirmed live: the invented testid timed out); tool " +
      "selection and 'Make tools available by MCP' live on the default " +
      "Configuration tab, captured full-page here. On the autotest_docs_github " +
      "toolkit (or the docs-seed equivalent).",
  },
  {
    id: "mcp-remote-create",
    route: "/app/mcps/create",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes:
      "Create Remote MCP toolkit form, first screen (server URL field). No OAuth mock exists in the seed, so do not attempt to capture the authorization dialog.",
  },
  {
    id: "mcp-prebuilt-admin",
    route: "/console/toolkits/settings",
    viewport: DEFAULT_VIEWPORT,
    // The MCP Servers section is a setting of the Toolkits page (#4788): the
    // Settings tab shows it under its title, with no click needed.
    mask: ["client secret cells"],
    persona: "admin",
    notes:
      "Console Toolkits page, Settings tab, MCP Servers section. Seed one " +
      "prebuilt entry first via PUT /console/mcp_prebuilt_servers/console/{key}.",
  },
  {
    id: "deepwiki-browser",
    route: "/app/deepwiki/:toolkitId",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    placeholders: { toolkitId: "wikiToolkitId" },
    notes:
      "Same autotest_docs_wiki toolkit, same route, and (currently) the same real empty state as " +
      "deepwiki-workspace — the two ids ask for different DeepWiki views (an entity browser vs. a " +
      "workspace overview) that only diverge once a wiki has actually been generated. Recapture " +
      "distinctly once generation can complete on this stack (cert-mount blocker, see " +
      "deepwiki-workspace's own note).",
  },
  {
    id: "inventory-browser",
    route: "/app/inventory/:toolkitId",
    viewport: DEFAULT_VIEWPORT,
    persona: "member",
    notes:
      "Inventory entity browser with graph filters, on the seeded Inventory toolkit in project 90300 " +
      "(E2E Inventory id 9101), ingestion completed. Same absent-service blocker as inventory-workspace " +
      "on `elitea-standalone` (unit W4c) — webp intentionally not committed; see that id's own note.",
  },
  {
    id: "admin-overview-nav",
    route: "/console",
    viewport: DEFAULT_VIEWPORT,
    persona: "admin",
    notes:
      "Console landing on Home (area cards and queues) with the sidebar's six labelled areas visible.",
  },
  {
    id: "admin-users-table",
    route: "/console/users",
    viewport: DEFAULT_VIEWPORT,
    persona: "admin",
    notes: "Fixture users 90001/90002 visible with row-action menu open.",
  },
  {
    id: "admin-roles-matrix",
    route: "/console/roles",
    viewport: DEFAULT_VIEWPORT,
    persona: "admin",
    notes: "Central scope tab; permission matrix visible.",
  },
  {
    id: "admin-projects-table",
    route: "/console/projects",
    viewport: DEFAULT_VIEWPORT,
    persona: "admin",
    notes: "Fixture projects 90001 (active) and 90002 (suspended).",
  },
  {
    id: "admin-auth-provider",
    // People and access › Identity providers, a page of its own since
    // ADR-0059 R3.6 (issue 2537); it used to be a Configuration section.
    route: "/console/identity-providers",
    viewport: DEFAULT_VIEWPORT,
    mask: ["client-secret-field", "certificate-field"],
    persona: "admin",
    notes:
      "Identity providers page; add one oidc provider row (the oidc-mock) and " +
      "one placeholder SAML row; mask secrets.",
  },
  {
    id: "admin-llm-proxy-models",
    route: "/console/models/providers",
    viewport: DEFAULT_VIEWPORT,
    persona: "admin",
    notes:
      "Providers and models page (the former LLM Proxy section), Models sub-tab; needs a global provider " +
      "(public project shared=true) and gateway_models rows.",
  },
  {
    id: "admin-budgets-table",
    route: "/console/budgets",
    viewport: DEFAULT_VIEWPORT,
    persona: "admin",
    notes: "One budget for project 1, dialog open.",
  },
  {
    id: "admin-governance-table",
    route: "/console/governance",
    viewport: DEFAULT_VIEWPORT,
    persona: "admin",
    notes: "One governance rule seeded.",
  },
  {
    id: "admin-configuration-banner",
    route: "/console/configuration",
    viewport: DEFAULT_VIEWPORT,
    actions: [{ type: "click", selector: "[data-testid='admin-configuration-section-dedicated_banner']" }],
    persona: "admin",
    notes:
      "Banner section, opened from the list of sections of Configuration. The banner " +
      "is enabled with a message set. Do not " +
      "enable maintenance while shooting other admin pages.",
  },
  {
    id: "admin-branding-preview",
    route: "/console/branding",
    viewport: DEFAULT_VIEWPORT,
    persona: "admin",
    notes: "Default brand pack; preview panel visible.",
  },
  {
    id: "admin-secrets-table",
    route: "/console/secrets",
    viewport: DEFAULT_VIEWPORT,
    mask: ["secret-value-column"],
    persona: "admin",
    notes: "One global secret; mask its value.",
  },
  {
    id: "admin-schedules-table",
    route: "/console/schedules",
    viewport: DEFAULT_VIEWPORT,
    persona: "admin",
    notes: "The routines table on the Schedules page; mask the Last run and Next run cells (wall-clock times).",
  },
  {
    id: "admin-tasks-table",
    route: "/console/tasks",
    viewport: DEFAULT_VIEWPORT,
    persona: "admin",
    notes:
      "May be empty if no task is in flight at capture time; still shows the kind filter and columns.",
  },
  {
    id: "admin-app-requests-queue",
    route: "/console/app-requests",
    viewport: DEFAULT_VIEWPORT,
    persona: "admin",
    notes: "One pending app request from the member persona.",
  },
  {
    id: "admin-toolkit-types-table",
    route: "/console/toolkits",
    viewport: DEFAULT_VIEWPORT,
    persona: "admin",
    notes:
      "One restricted toolkit type visible with its reason and worker column.",
  },
  {
    id: "admin-audit-heatmap",
    route: "/console/audit",
    viewport: DEFAULT_VIEWPORT,
    persona: "admin",
    notes:
      "Heatmap plus filtered table; the actions from other admin shots produce rows — capture this shot last.",
  },
  {
    id: "settings-backup-list",
    route: "/app/settings/backup",
    viewport: DEFAULT_VIEWPORT,
    persona: "admin",
    notes:
      "Settings > Backup and restore as the whole page, with the finished backup docs-seed.ts makes through the API (ensureBackup).",
  },
  {
    id: "settings-backup-create",
    route: "/app/settings/backup",
    viewport: DEFAULT_VIEWPORT,
    persona: "admin",
    selector: '[data-testid="backup-create-dialog"]',
    actions: [
      { type: "click", selector: '[data-testid="backup-create-button"]' },
      { type: "wait-for", selector: '[data-testid="backup-passphrase"]' },
    ],
    notes:
      "The Back up dialog: definitions fixed on, agent memory on, the closed categories shown with their reason, the passphrase fields and the warning.",
  },
  {
    id: "settings-backup-restore-preview",
    route: "/app/settings/backup",
    viewport: DEFAULT_VIEWPORT,
    persona: "admin",
    selector: '[data-testid="restore-dialog"]',
    actions: [
      { type: "click", selector: '[data-testid="backup-action-restore"]' },
      { type: "click", selector: '[data-testid="restore-preview-button"]' },
      { type: "wait-for", selector: '[data-testid="restore-preview"]' },
    ],
    notes:
      "The restore preview of the finished backup docs-seed.ts makes: what is created and renamed, the categories to restore, what must be connected again, and the target.",
  },
  {
    id: "settings-backup-restore-result",
    route: "/app/settings/backup",
    viewport: DEFAULT_VIEWPORT,
    persona: "admin",
    selector: '[data-testid="restore-dialog"]',
    actions: [
      { type: "click", selector: '[data-testid="backup-action-restore"]' },
      { type: "click", selector: '[data-testid="restore-preview-button"]' },
      { type: "wait-for", selector: '[data-testid="restore-preview"]' },
      { type: "click", selector: '[data-testid="restore-target"] input[value="new_project"]' },
      { type: "fill", selector: '[data-testid="restore-target-name"]', value: "autotest_docs_restored" },
      { type: "click", selector: '[data-testid="restore-start"]' },
      { type: "wait-for", selector: '[data-testid="restore-result"]', timeoutMs: 120000 },
    ],
    notes:
      "A real restore of the finished backup into a NEW project (autotest_docs_restored), so no restored copy lands in the seeded project's lists, ending on the result with the reconnect list. It is the LAST entry on purpose: the new project shows in the switcher and the admin project lists only after every other shot is taken. A second run on the same stack needs that project deleted first (the name is taken).",
  },
];
