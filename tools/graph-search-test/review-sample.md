# Review sample

A seeded random sample (seed `graph-search-test-review-1`) of 30 questions: 20 multi, 10 simple.
For each: is the answer right, does it follow from the quotes, and (multi) does it really need every listed document?
Reviewed on 2026-12-26: a model checked every question against its whole source documents, and the project owner read the questions, the answers and those findings and agreed. Two questions were changed; the text below is the corrected one.
Write the verdict after `Verdict:` (ok, or the problem). A question that fails is fixed or removed in `questions.jsonl` (the check keeps the minimums).

## pd-multi-0118 (multi, bridge, platform-docs, final)

**Question:** Which security signal is recorded when someone changes the endpoint of a global LLM provider, and what does the admin console ask the person making that change for?

**Reference answer:** The change raises the signal `platform.llm_route_changed`, and because it is a critical action the console asks for a recent sign-in and a reason.

- `apps/elitea-docs/src/content/docs/reference/security-signal-types.mdx`, section "Administration types": says a global provider endpoint change raises a signal type
  > A global provider created or deleted, or its endpoint, credential or keyless identity changed
- `apps/elitea-docs/src/content/docs/admin/roles/llm-manager.mdx`, section "What it can do": says the console asks for a recent sign-in and a reason
  > Changing a global provider's endpoint, credential or type is a critical action: the console asks for a recent sign-in and a reason

Verdict: ok

## pd-multi-0048 (multi, bridge, platform-docs, final)

**Question:** A Context Budget panel does not show up in my conversation's participants panel. What do I have to turn on, and what is the default ceiling for conversation history it then works with?

**Reference answer:** Turn on context management for the project in Settings Memory. The panel then appears after your first message. The default Max Context Tokens ceiling is 64,000.

- `apps/elitea-docs/src/content/docs/menus/chat.mdx`, section "Context budget": The panel appears only when context management is on (Settings Memory).
  > a **Context Budget** panel appears at the foot of the participants panel (the only place it is shown) after your first message
- `apps/elitea-docs/src/content/docs/menus/settings/memory.mdx`, section "Context management": The default token ceiling of context management.
  > **Max Context Tokens** (default 64,000) — the ceiling for conversation history sent per request.

Verdict: fixed: the answer now says that the panel appears after the first message.

## pd-multi-0154 (multi, comparison, platform-docs, final)

**Question:** Which can have the longer name: a skill, or an agent that Build with AI drafts?

**Reference answer:** A skill: its name may have up to 128 characters, while the name of an AI agent draft is up to 32 characters.

- `apps/elitea-docs/src/content/docs/menus/skills.mdx`, section "Create a skill": A skill name is up to 128 characters.
  > Give it a **Name** (up to 128 characters;
- `apps/elitea-docs/src/content/docs/how-tos/agents-pipelines/build-agent-with-ai.mdx`, section "Generate a draft": The AI draft name is up to 32 characters.
  > Elitea returns a draft with **Name** (up to 32 characters), **Description**, **Instructions**, **Welcome message** (up to 768 characters)

Verdict: fixed: the question now says that it compares a skill with an agent draft.

## bm-multi-0044 (multi, bridge, benchmark, final)

**Question:** By how many votes did the person the organizers wanted to arrest survive impeachment?

**Reference answer:** 72

- `musique:mq-cabdd2127146`, section "Dissolution of the Soviet Union"
  > Thousands of Muscovites came out to defend the White House (the Russian Federation's parliament and Yeltsin's office), the symbolic seat of Russian sovereignty at the time.
- `musique:mq-81e79bd93e9d`, section "1993 Russian constitutional crisis"
  > Yeltsin narrowly survived an impeachment vote on March 28, votes for impeachment falling 72 short of the 689 votes needed for a 2/3 majority.

Verdict: ok

## pd-multi-0005 (multi, bridge, platform-docs, final)

**Question:** An old agent has its reasoning effort stored as none. Which value of the agent file's reasoning_effort key corresponds to it?

**Reference answer:** The older value none means Off, and the agent file's reasoning_effort key accepts `off` (alongside `auto`, `low`, `medium` and `high`).

- `apps/elitea-docs/src/content/docs/how-tos/chat-conversations/reasoning-effort.mdx`, section "The values": Says the older value none means Off
  > The older value `none` means Off.
- `apps/elitea-docs/src/content/docs/reference/agent-file-format.mdx`, section "Agent file (elitea.agent/v1)": Lists the values the agent file's reasoning_effort key accepts
  > `auto`, `off`, `low`, `medium` or `high`.

Verdict: ok

## pd-multi-0013 (multi, bridge, platform-docs, final)

**Question:** In a Local work thread run by a saved team, where does an agent that a team member calls as a nested agent run, and what limits what it may use?

**Reference answer:** It runs in the cloud and does not get the thread's folder, as a cloud turn bounded by what its owner and the person running it may use.

- `apps/elitea-docs/src/content/docs/how-tos/chat-conversations/desktop-multi-agent.mdx`, section "Run a thread as a team": Says a nested agent of a team in a Local work thread runs in the cloud without the folder
  > An agent that a team member calls as a tool (a nested agent) runs in the cloud and does **not** get the folder.
- `apps/elitea-docs/src/content/docs/how-tos/agents-pipelines/attach-a-specialist-agent.mdx`, section "The desktop and mobile apps": Says what bounds a nested agent running as a cloud turn
  > A nested agent runs as a cloud turn, so it is bounded by what its owner and the person running it may use.

Verdict: ok

## bm-multi-0050 (multi, bridge, benchmark, final)

**Question:** Who is the mascot of the university related to Randy Conrads?

**Reference answer:** Benny Beaver

- `musique:mq-2f00e480d4bb`, section "Randy Conrads"
  > Randy Conrads attended Oregon State University, graduating in 1972 with a bachelor's degree in industrial engineering.
- `musique:mq-a0c716f3b284`, section "Benny Beaver"
  > Benny Beaver is the official mascot of Oregon State University and winner of the 2011 Capital One Mascot of the Year write - in campaign.

Verdict: ok

## pd-multi-0010 (multi, bridge, platform-docs, final)

**Question:** When I copy a personal agent to a team project, are its toolkit credentials copied too?

**Reference answer:** No: Copy to project is the same as forking plus the memory, and a fork never copies toolkit credentials, so they must be reconfigured in the target project.

- `apps/elitea-docs/src/content/docs/how-tos/agents-pipelines/agent-proposals.mdx`, section "Copy a personal agent to a project": Says Copy to project equals forking plus the memory
  > Copy to project is the same as [forking](/how-tos/agents-pipelines/forking), plus the memory.
- `apps/elitea-docs/src/content/docs/how-tos/agents-pipelines/forking.mdx`, section "When to fork instead of exporting": Says a fork never copies toolkit credentials
  > Toolkit credentials are never copied — reconfigure them manually in the target project after forking.

Verdict: ok

## pd-multi-0147 (multi, comparison, platform-docs, final)

**Question:** Which size limit is bigger: the largest file that the desktop app indexes locally, or the largest file it copies for undo in a folder without git?

**Reference answer:** Local indexing skips files larger than 16 MB, while the copy for undo leaves out only files over 64 MiB, so the undo copy limit is bigger.

- `apps/elitea-docs/src/content/docs/how-tos/indexing/desktop-local-index.mdx`, section "How documents are read": Files larger than 16 MB are not indexed.
  > Files larger than 16 MB are not indexed.
- `apps/elitea-docs/src/content/docs/how-tos/chat-conversations/desktop-folders-without-git.mdx`, section "Undo without git": Files over 64 MiB are left out of the undo copy.
  > Files over 64 MiB are left out of the copy and named too: a change to one of them cannot be undone.

Verdict: ok

## bm-multi-0034 (multi, bridge, benchmark, final)

**Question:** In what region of the country that contains Phu Luong, is the city that has the Zone 5 Military Museum located?

**Reference answer:** South Central Coast

- `musique:mq-9f1764d12d13`, section "Phú Lương (mountain)"
  > Phu Luong is a mountain in Vietnam.
- `musique:mq-7b01925e99cc`, section "Zone 5 Military Museum, Danang"
  > The Zone 5 Military Museum (Bao Tang Khu 5) is a military museum located at 3 Duy Tân, Da Nang, Vietnam.
- `musique:mq-832be2e09f95`, section "South Central Coast"
  > South Central Coast (Vietnamese: Duyên hải Nam Trung Bộ) is one of the regions of Vietnam.

Verdict: ok

## bm-multi-0002 (multi, bridge, benchmark, final)

**Question:** What was Nintendo's limit on games per developer per year on the abbreviation of the platform of Star Voyager?

**Reference answer:** five

- `musique:mq-53404e4a4eab`, section "Star Voyager"
  > Star Voyager is an outer space shooter for the Nintendo Entertainment System.
- `musique:mq-6f03dca82a75`, section "Nintendo Entertainment System"
  > The Nintendo Entertainment System (also abbreviated as NES) is an 8-bit home video game console that was developed and manufactured by Nintendo.
- `musique:mq-12b37018dddd`, section "Super Nintendo Entertainment System"
  > tles released for the system—the company had to approve every game, each third-party developer could only release up to five games per year (but some third parties got around this by using different names, for example Konami's "Ultra Games" bra

Verdict: ok

## bm-multi-0052 (multi, bridge, benchmark, final)

**Question:** What's the largest med school in what was the nobilities commonwealth?

**Reference answer:** Medical University of Warsaw

- `musique:mq-ae55766903e8`, section "Szlachta"
  > Despite having a king, Poland was called the nobility's Commonwealth because the king was elected by all interested members of hereditary nobility and Poland was considered to be the property of this class, not of the king or the ruling dynasty.
- `musique:mq-a2aee92e8c00`, section "Warsaw"
  > Other institutions for higher education include the Medical University of Warsaw, the largest medical school in Poland and one of the most prestigious, the National Defence University, highest militar

Verdict: ok

## bm-multi-0013 (multi, bridge, benchmark, tune)

**Question:** What happened to the Curonians who lived in the area where Erich Zakowski was born?

**Reference answer:** expelled by the Soviet Union

- `musique:mq-ac4bda1fe114`, section "Erich Zakowski"
  > Erich Zakowski (born 25 November 1934 in East Prussia) is a German master mechanic, and the founder and longtime head of the Zakspeed racing team.
- `musique:mq-907754af39b0`, section "East Prussia"
  > While many fled from the Red Army during the evacuation of East Prussia, Curonians that remained behind were subsequently expelled by the Soviet Union.

Verdict: ok

## pd-multi-0044 (multi, condition, platform-docs, tune)

**Question:** Does an agent that a saved team's member calls as a nested agent in a desktop Local work thread get the computer-use tools?

**Reference answer:** No: a nested agent runs in the cloud, and a cloud run never has the computer tools.

- `apps/elitea-docs/src/content/docs/how-tos/chat-conversations/desktop-multi-agent.mdx`, section "Run a thread as a team": Says a nested agent of a team runs in the cloud
  > An agent that a team member calls as a tool (a nested agent) runs in the cloud and does **not** get the folder.
- `apps/elitea-docs/src/content/docs/how-tos/chat-conversations/desktop-computer-use.mdx`, section "Turn it on": Says a cloud run never has the computer tools
  > The next turn of a thread has the tools. Sub-agents never get them, and a cloud run never has them.

Verdict: ok

## pd-multi-0007 (multi, condition, platform-docs, final)

**Question:** A chat notice says an agent ran without a toolkit that was added after its delegation was approved. Who must approve it again, and what does the attached agent keep using meanwhile?

**Reference answer:** An editor of the calling agent approves the delegation again; meanwhile the attached agent keeps using only what was approved, and anything new is left out until the delegation is approved again.

- `apps/elitea-docs/src/content/docs/support/troubleshooting.mdx`, section "An agent could not use a toolkit of the agent it called": Says who approves again after a toolkit was added
  > Agent1 gained a toolkit after the delegation was approved. The run went on without it. An editor of the calling agent approves it again.
- `apps/elitea-docs/src/content/docs/how-tos/agents-pipelines/attach-a-specialist-agent.mdx`, section "The row says where the delegation stands": Says what the attached agent keeps using until it is approved again
  > The specialist changed after it was approved. It keeps using only what was approved, and anything new is left out until the delegation is approved again.

Verdict: ok

## bm-multi-0020 (multi, bridge, benchmark, final)

**Question:** What was the 1900 population of the city located within the county that also contains Helvetia?

**Reference answer:** 7,531

- `musique:mq-835c361a353d`, section "Helvetia, Arizona"
  > Helvetia is a populated place in Pima County, Arizona, that was settled in 1891 and abandoned in the early 1920s.
- `musique:mq-839517897c4d`, section "Pima County Natural Resources, Parks and Recreation"
  > Pima County Natural Resources, Parks and Recreation is the agency within Pima County, Arizona that manages the natural resources, parks, and recreation offerings within Pima County including Tucson, AZ.
- `musique:mq-1c62e523420f`, section "Tucson, Arizona"
  > By 1900, 7,531 people lived in the city.

Verdict: ok: the county has more than one city, the listed passages lead to Tucson.

## pd-multi-0067 (multi, comparison, platform-docs, tune)

**Question:** Which gives a stronger delivery guarantee: the syslog CEF path of Microsoft Sentinel, or the Splunk Cloud Platform HEC sink?

**Reference answer:** The Sentinel syslog CEF path is best effort. The Splunk Cloud Platform sink delivers at least once to the HEC endpoint, so it gives the stronger guarantee.

- `apps/elitea-docs/src/content/docs/integrations/siem/microsoft-sentinel.mdx`, section "(intro)": Syslog CEF in Sentinel is best effort.
  > **Syslog CEF through the Azure Monitor Agent (best effort).**
- `apps/elitea-docs/src/content/docs/integrations/siem/splunk.mdx`, section "Splunk Cloud Platform": Splunk Cloud delivery is at least once.
  > The position moves when HEC answered 200. Delivery is at least once to the HEC endpoint.

Verdict: ok

## pd-multi-0066 (multi, comparison, platform-docs, final)

**Question:** Where do I set a default personality for all my new conversations, and where is the persona of a single agent defined?

**Reference answer:** The default personality and standing instructions are set in Settings AI Personality and apply to every new conversation you start. An agent version's persona is set on the agent's Persona tab.

- `apps/elitea-docs/src/content/docs/menus/settings/personal-settings.mdx`, section "AI Personality": The personal default personality setting.
  > Settings › AI Personality sets the default communication style and any standing instructions applied to every new conversation you start.
- `apps/elitea-docs/src/content/docs/menus/agents.mdx`, section "Persona": The per-agent-version persona.
  > The **Persona** tab holds the version's persona: how the agent speaks and behaves.

Verdict: ok

## pd-multi-0119 (multi, bridge, platform-docs, final)

**Question:** Which container engine does CI use to run the kind test stack, and in which CI tier does the kind smoke test run?

**Reference answer:** CI runs the kind stack with Docker (`KIND_ENGINE=docker`) on a GitHub-hosted runner, and the Helm and kind smoke test belongs to the heavy tier, which starts once the pull request is not a draft and the fast tier passed.

- `apps/elitea-docs/src/content/docs/development/kind.mdx`, section "Prerequisites": says CI runs the kind stack with Docker
  > set `KIND_ENGINE=docker` to use Docker instead, which also switches every build, save, and exec step and is how CI runs this same stack on a GitHub-hosted runner.
- `apps/elitea-docs/src/content/docs/development/overview.mdx`, section "How CI runs your pull request": says the kind smoke test is part of the heavy tier
  > the desktop host, and the Helm and kind smoke test

Verdict: ok

## pd-multi-0137 (multi, list, platform-docs, final)

**Question:** Which of the SIEM export recipes can send events as OpenTelemetry log records over OTLP, and which downstream receivers do they target?

**Reference answer:** The Elastic recipe sends OTLP log records to an OTLP intake of the Elastic deployment, and the Datadog recipe sends them to the OTLP receiver of a Datadog Agent or an OpenTelemetry Collector with the Datadog exporter.

- `apps/elitea-docs/src/content/docs/integrations/siem/elastic.mdx`, section "(intro)": Elastic: OTLP intake of the Elastic deployment (APM Server, managed endpoint or collector).
  > **OTLP.** An OTLP sink sends each event as an OpenTelemetry log record to an OTLP intake of your Elastic deployment (an Elastic APM Server, the managed OTLP endpoint of Elastic Cloud, or an OpenTelemetry Collector in front of Elasticsearch).
- `apps/elitea-docs/src/content/docs/integrations/siem/datadog.mdx`, section "(intro)": Datadog: OTLP receiver of a Datadog Agent or a collector with the Datadog exporter.
  > **OTLP through the Datadog Agent.** An OTLP sink sends log records to the OTLP receiver of a Datadog Agent (or an OpenTelemetry Collector with the Datadog exporter) that you run.

Verdict: ok

## pd-simple-0190 (simple, lookup, platform-docs, final)

**Question:** What does a cloud browser session Pod lack for safety, and how does it resolve names?

**Reference answer:** It has no service-account token and no DNS; the egress proxy resolves names.

- `apps/elitea-docs/src/content/docs/deployment/cloud-browser-kubernetes.mdx`, section "What the supervisor enforces"
  > A session Pod has no service-account token, no DNS (the proxy resolves names), a read-only root

Verdict: ok

## pd-simple-0160 (simple, condition, platform-docs, final)

**Question:** What does rejecting a project request require, and what does it create?

**Reference answer:** Reject requires a reason and creates nothing.

- `apps/elitea-docs/src/content/docs/admin/projects.mdx`, section "Approving a member's project request"
  > **Reject** requires a reason, exactly like any other app request, and creates nothing.

Verdict: ok

## pd-simple-0032 (simple, lookup, platform-docs, final)

**Question:** Which credential does indexing a Confluence space need?

**Reference answer:** A Confluence credential, which is an API token.

- `apps/elitea-docs/src/content/docs/how-tos/indexing/index-sources.mdx`, section "Source-specific setup"
  > Toolkit type: `confluence`. Needs a Confluence credential (API token). Scope fields include the space key and optional label/CQL filters.

Verdict: ok

## pd-simple-0042 (simple, condition, platform-docs, tune)

**Question:** Can one Decision node connect directly to another Decision node?

**Reference answer:** No: put a Router, LLM or Toolkit node between two decisions.

- `apps/elitea-docs/src/content/docs/how-tos/pipelines/nodes/control-flow-nodes.mdx`, section "Decision"
  > Decision nodes are slower than Router (they make a model call) and cannot connect directly to another Decision node

Verdict: ok

## pd-simple-0105 (simple, lookup, platform-docs, final)

**Question:** How do I close the Settings window in the desktop app?

**Reference answer:** With the × button, Escape or a click outside it.

- `apps/elitea-docs/src/content/docs/menus/settings/desktop-account-menu.mdx`, section "What the menu holds"
  > Opens Settings in a window over the app. Close it with the × button, Escape or a click outside it to return to the page you were on.

Verdict: ok

## pd-simple-0180 (simple, definition, platform-docs, final)

**Question:** What runs in the heavy CI tier, and when does it start?

**Reference answer:** The heavy tier runs only when the pull request is not a draft and the fast tier passed: browser E2E lanes, web coverage, Rust test chains, the desktop host, and the Helm and kind smoke test.

- `apps/elitea-docs/src/content/docs/development/overview.mdx`, section "How CI runs your pull request"
  > The **heavy tier** runs only when the pull request is not a draft and the fast tier passed

Verdict: ok

## pd-simple-0037 (simple, condition, platform-docs, tune)

**Question:** Do I need to give an initial value to the input and messages state variables of a pipeline?

**Reference answer:** No: they are built in, the editor seeds them automatically and they need no initial value.

- `apps/elitea-docs/src/content/docs/how-tos/pipelines/yaml.mdx`, section "Schema"
  > `input` and `messages` are built in — the editor seeds them automatically and they don't need an initial value.

Verdict: ok

## pd-simple-0130 (simple, condition, platform-docs, final)

**Question:** Is an Inventory source refreshed automatically when its branch moves?

**Reference answer:** Not unless you switch on Keep the graph up to date with the branch in the source's Scope dialog; it is off for every source.

- `apps/elitea-docs/src/content/docs/integrations/apps/inventory.mdx`, section "Keep a source up to date"
  > A source follows its branch only when you switch on **Keep the graph up to date with the branch** in its Scope dialog. It is off for every source, and nothing switches it on for you.

Verdict: ok

## pd-simple-0123 (simple, definition, platform-docs, final)

**Question:** Which model calls does the Analytics page count as completed?

**Reference answer:** A call the gateway answered with a status below 400.

- `apps/elitea-docs/src/content/docs/menus/settings/analytics-and-usage.mdx`, section "Analytics"
  > A completed call is one the gateway answered with a status below 400.

Verdict: ok

## pd-simple-0181 (simple, lookup, platform-docs, final)

**Question:** How does `vite.config.ts` choose between the main app, admin console, maintenance page and brand preview builds?

**Reference answer:** It branches on `mode` to choose the entry root, base path and build output directory (`dist/app`, `dist/admin`, `dist/maintenance`, `dist/brand-preview`).

- `apps/elitea-docs/src/content/docs/development/frontend.mdx`, section "Dev server modes"
  > `vite.config.ts` branches on `mode` to choose the entry root, the base path, and the build output directory

Verdict: ok

