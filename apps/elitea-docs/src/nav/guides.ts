import type { NavTab } from '../nav-types';

/** The Guides tab — see `../nav.ts` for how this is assembled and enforced. */
export const guidesTab: NavTab = {
  kind: 'tab',
  title: 'Guides',
  groups: [
    {
      kind: 'group',
      title: 'Chat and conversations',
      pages: [
        { kind: 'page', slug: 'how-tos/chat-conversations/how-to-use-chat-functionality', title: 'Use chat' },
        { kind: 'page', slug: 'how-tos/chat-conversations/attach-files', title: 'Attach files to a conversation' },
        { kind: 'page', slug: 'how-tos/chat-conversations/how-to-canvas', title: 'Use canvas' },
        { kind: 'page', slug: 'how-tos/chat-conversations/create-entities-from-chat', title: 'Edit agents, pipelines, toolkits and MCPs from chat' },
        { kind: 'page', slug: 'how-tos/chat-conversations/elitea-mcp-tools', title: 'Agent & Pipeline Builder (internal tool)' },
        { kind: 'page', slug: 'how-tos/chat-conversations/add-teammates-to-conversation', title: 'Add teammates to a conversation' },
        { kind: 'page', slug: 'how-tos/chat-conversations/use-public-items-from-chat', title: 'Use public items from chat' },
        { kind: 'page', slug: 'how-tos/chat-conversations/context-management', title: 'Manage conversation context' },
        { kind: 'page', slug: 'how-tos/chat-conversations/reasoning-effort', title: 'Set the reasoning effort' },
        { kind: 'page', slug: 'how-tos/chat-conversations/desktop-browser-pane', title: 'Browse the web in a thread (desktop)' },
        { kind: 'page', slug: 'how-tos/chat-conversations/desktop-computer-use', title: 'Let the agent use your other apps (desktop)' },
        { kind: 'page', slug: 'how-tos/chat-conversations/desktop-multi-agent', title: 'Use several agents in a thread (desktop)' },
        { kind: 'page', slug: 'how-tos/chat-conversations/desktop-approval-rules', title: 'Decide which commands run without asking (desktop)' },
        { kind: 'page', slug: 'how-tos/chat-conversations/desktop-folders-without-git', title: 'Working with documents and folders without git (desktop)' },
        { kind: 'page', slug: 'how-tos/chat-conversations/desktop-trusted-folders', title: "Run a folder's commands without a sandbox (desktop)" },
        { kind: 'page', slug: 'how-tos/chat-conversations/desktop-additional-folders', title: 'Let an agent read additional folders (desktop)' },
        { kind: 'page', slug: 'how-tos/chat-conversations/desktop-full-auto', title: 'Let a long run answer its own approvals: Full auto (desktop)' },
      ],
    },
    {
      kind: 'group',
      title: 'Guardrails',
      pages: [
        { kind: 'page', slug: 'how-tos/chat-conversations/sensitive-action-authorization-guardrail', title: 'Authorize sensitive actions' },
      ],
    },
    {
      kind: 'group',
      title: 'Indexing',
      pages: [
        { kind: 'page', slug: 'how-tos/indexing/indexing-overview', title: 'Index external data' },
        { kind: 'page', slug: 'how-tos/indexing/using-indexes-tab-interface', title: 'Use the Indexes tab' },
        { kind: 'page', slug: 'how-tos/indexing/indexing-tools', title: 'Index and search data with tools' },
        { kind: 'page', slug: 'how-tos/indexing/schedule-indexing', title: 'Schedule re-indexing' },
        { kind: 'page', slug: 'how-tos/indexing/index-sources', title: 'Index data from a source' },
        { kind: 'page', slug: 'how-tos/indexing/desktop-local-index', title: 'Search a local folder (desktop)' },
      ],
    },
    {
      kind: 'group',
      title: 'Agents, pipelines and skills',
      pages: [
        { kind: 'page', slug: 'how-tos/agents-pipelines/blueprints', title: 'Start from a blueprint' },
        { kind: 'page', slug: 'how-tos/agents-pipelines/build-agent-with-ai', title: 'Build an agent with AI' },
        { kind: 'page', slug: 'how-tos/agents-pipelines/build-pipeline-with-ai', title: 'Build and edit a pipeline with AI' },
        { kind: 'page', slug: 'how-tos/agents-pipelines/entity-versioning', title: 'Version agents and pipelines' },
        { kind: 'page', slug: 'how-tos/agents-pipelines/import-export', title: 'Import and export entities' },
        { kind: 'page', slug: 'how-tos/agents-pipelines/agents-in-git', title: 'Agents and pipelines in Git' },
        { kind: 'page', slug: 'how-tos/agents-pipelines/forking', title: 'Fork an agent or toolkit' },
        { kind: 'page', slug: 'how-tos/agents-pipelines/agent-memory', title: 'Agent memory' },
        { kind: 'page', slug: 'how-tos/agents-pipelines/agent-heartbeat', title: 'Proactive agents (heartbeat)' },
        { kind: 'page', slug: 'how-tos/agents-pipelines/agent-context-view', title: 'What an agent sees of a conversation' },
        { kind: 'page', slug: 'how-tos/agents-pipelines/agent-tool-envelope', title: "Limit an agent's tools" },
        { kind: 'page', slug: 'how-tos/agents-pipelines/factory-agents', title: 'Factory agents' },
        { kind: 'page', slug: 'how-tos/agents-pipelines/agent-teams', title: 'Saved teams of agents' },
        { kind: 'page', slug: 'how-tos/agents-pipelines/attach-a-specialist-agent', title: 'Attach a specialist agent' },
        { kind: 'page', slug: 'how-tos/agents-pipelines/sub-agent-profiles', title: 'Sub-agent profiles, briefs and lanes' },
        { kind: 'page', slug: 'how-tos/agents-pipelines/agent-proposals', title: 'Agent proposals and Copy to project' },
        { kind: 'page', slug: 'how-tos/agents-pipelines/agent-workforce', title: 'Agent workforce and the dismissal ladder' },
        { kind: 'page', slug: 'how-tos/agents-pipelines/publishing', title: 'Publish agents and skills' },
      ],
    },
    {
      kind: 'group',
      title: 'Pipelines',
      pages: [
        { kind: 'page', slug: 'how-tos/pipelines/overview', title: 'Pipelines overview' },
        { kind: 'page', slug: 'how-tos/pipelines/flow-editor', title: 'Use the flow editor' },
        { kind: 'page', slug: 'how-tos/pipelines/yaml', title: 'Edit a pipeline as YAML' },
        { kind: 'page', slug: 'how-tos/pipelines/pipeline-runs', title: 'View pipeline runs' },
        { kind: 'page', slug: 'how-tos/pipelines/structure', title: 'Pipeline structure: state, entry point and connections' },
      ],
      groups: [
        {
          kind: 'group',
          title: 'Nodes',
          pages: [
            { kind: 'page', slug: 'how-tos/pipelines/nodes/overview', title: 'Pipeline node types' },
            { kind: 'page', slug: 'how-tos/pipelines/nodes/interaction-nodes', title: 'Interaction nodes: human-in-the-loop and printer' },
            { kind: 'page', slug: 'how-tos/pipelines/nodes/execution-nodes', title: 'Execution nodes: LLM, agent, toolkit and MCP' },
            { kind: 'page', slug: 'how-tos/pipelines/nodes/control-flow-nodes', title: 'Control-flow nodes: decision, router and state' },
          ],
        },
      ],
    },
    {
      kind: 'group',
      title: 'Credentials and toolkits',
      pages: [
        { kind: 'page', slug: 'how-tos/credentials-toolkits/how-to-use-credentials', title: 'Use credentials in a toolkit' },
        { kind: 'page', slug: 'how-tos/credentials-toolkits/user-specific-credentials', title: 'Project vs. private credentials' },
        { kind: 'page', slug: 'how-tos/credentials-toolkits/test-toolkit-tools', title: 'Test toolkit tools' },
        { kind: 'page', slug: 'how-tos/credentials-toolkits/limit-a-toolkit-to-some-targets', title: 'Limit a toolkit to some targets' },
        { kind: 'page', slug: 'how-tos/credentials-toolkits/jira-automation-with-elitea', title: 'Automate Jira with Elitea' },
        { kind: 'page', slug: 'how-tos/credentials-toolkits/webhooks-and-triggers', title: 'Webhooks and pipeline triggers' },
        { kind: 'page', slug: 'how-tos/credentials-toolkits/inbound-webhooks-page', title: 'The Inbound webhooks page' },
        { kind: 'page', slug: 'how-tos/credentials-toolkits/run-without-asking', title: 'Run without asking' },
        { kind: 'page', slug: 'how-tos/credentials-toolkits/move-a-sender-to-a-webhook', title: 'Move a sender to a webhook' },
      ],
    },
    {
      kind: 'group',
      title: 'Organising',
      pages: [
        { kind: 'page', slug: 'how-tos/entity-management/organizing-entities', title: 'Organize agents, pipelines and toolkits' },
      ],
    },
    {
      kind: 'group',
      title: 'Administration playbooks',
      pages: [
        { kind: 'page', slug: 'how-tos/administration/set-up-single-sign-on', title: 'Set up single sign-on' },
        { kind: 'page', slug: 'how-tos/administration/add-an-llm-provider', title: 'Add an LLM provider' },
        { kind: 'page', slug: 'how-tos/administration/onboard-a-team', title: 'Onboard a team' },
      ],
    },
  ],
};
