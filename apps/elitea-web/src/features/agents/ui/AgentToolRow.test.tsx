import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import type { ComponentType } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { McpConnectionContext, type McpConnectionProps } from '@/entities/mcp';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import type { AgentToolAssociation } from '../lib/types';

import { renderWithRouterAndProject } from '../__tests__/testUtils';

import { AgentToolRow } from './AgentToolRow';

/**
 * #248, the withheld half. `ToolCard` still SUPPORTS a variables control —
 * `ToolCard.test.tsx` covers that path — so the only thing that can prove the
 * agent Tools panel does not offer it is a test of the composition that
 * decides: this row.
 *
 * The fixture tool deliberately CARRIES variables. A row that forwarded them
 * (as this one did until #248) renders a "Show variables" toggle and, behind
 * it, real editable inputs whose every keystroke went to in-memory state and
 * nowhere else — there is no column, no table and no `tools` branch in
 * `UpdateVersion` that could store them.
 */
const TOOL_WITH_VARIABLES: AgentToolAssociation = {
  id: '00000077-0000-4000-8001-000000000000',
  tool_id: '00000077-0000-4000-8001-000000000000',
  type: 'custom',
  name: 'Github',
  settings: {},
  variables: [{ name: 'TOKEN', value: 'abc' }],
};

function renderRow() {
  return renderWithRouterAndProject(
    <AgentToolRow
      tool={TOOL_WITH_VARIABLES}
      index={0}
      isDuplicate={false}
      disabled={false}
      viewMode="owner"
      entity={{ applicationId: '00000042-0000-4000-8001-000000000000', versionId: '00000100-0000-4000-8001-000000000000', projectId: 'proj-1' }}
      toolsState={{ tools: [TOOL_WITH_VARIABLES], initialTools: [TOOL_WITH_VARIABLES], dirty: false, onToolsChange: vi.fn(), onToolRemoved: vi.fn() }}
    />,
    'proj-1',
  );
}

describe('AgentToolRow', () => {
  it('offers NO per-tool variables control, even for a tool that carries variables', async () => {
    renderRow();

    // The card really did mount — otherwise every absence assertion below is
    // vacuously true, which is how a hollow panel passed once before.
    expect(await screen.findByTestId('agent-toolkit-card')).toBeVisible();

    expect(screen.queryByText('Show variables')).not.toBeInTheDocument();
    expect(screen.queryByText('Hide variables')).not.toBeInTheDocument();
    // The panel and its editable field, not merely the toggle: an assertion on
    // the toggle alone would pass against a card that still rendered inputs.
    expect(screen.queryByTestId('agent-variables')).not.toBeInTheDocument();
    expect(screen.queryByLabelText('TOKEN')).not.toBeInTheDocument();
  });
});


/**
 * The guardrails blocklist reaching the card.
 *
 * `ToolCard` has always been able to render the "blocked by your organization"
 * banner, and `ToolCard.test.tsx` covered it by passing `blockedToolkitTypes`
 * directly. What could not be covered was the COMPOSITION: no production caller
 * ever supplied that field, so `isBlockedToolkit` was structurally always false
 * and the banner was unreachable on every real screen. These two cases are the
 * regression guard for exactly that — they fail if the prop is dropped again,
 * which the ToolCard-level test cannot notice.
 */
const SETTINGS_URL = '/api/v2/elitea_core/platform_settings/prompt_lib';

const PLATFORM_SETTINGS = {
  chat_enabled: true,
  applications_enabled: true,
  skills_enabled: true,
  toolkits_enabled: true,
  datasources_enabled: true,
  pipelines_enabled: true,
  publishing_enabled: true,
  moderation_enabled: true,
  mcp_enabled: true,
  support_chat_enabled: true,
};

const GITHUB_TOOL: AgentToolAssociation = {
  id: '00000078-0000-4000-8001-000000000000',
  tool_id: '00000078-0000-4000-8001-000000000000',
  type: 'github',
  name: 'Team repo',
  settings: {},
};

function renderToolOfType(tool: AgentToolAssociation) {
  return renderWithRouterAndProject(
    <AgentToolRow
      tool={tool}
      index={0}
      isDuplicate={false}
      disabled={false}
      viewMode="owner"
      entity={{ applicationId: '00000042-0000-4000-8001-000000000000', versionId: '00000100-0000-4000-8001-000000000000', projectId: 'proj-1' }}
      toolsState={{ tools: [tool], initialTools: [tool], dirty: false, onToolsChange: vi.fn(), onToolRemoved: vi.fn() }}
    />,
    'proj-1',
  );
}

describe('the guardrails blocklist', () => {
  beforeEach(() => {
    configureGeneratedClient({ baseUrl: '/api/v2' });
  });

  afterEach(() => {
    resetGeneratedClient();
  });

  it('marks a toolkit whose type the admin blocked', async () => {
    // Published in a different naming style from the tool's own type, so this
    // fails if the row forwards the list without the canonical matcher.
    server.use(http.get(SETTINGS_URL, () => HttpResponse.json({ ...PLATFORM_SETTINGS, blocked_toolkits: ['Git-Hub'] })));

    renderToolOfType(GITHUB_TOOL);
    await waitFor(() => {
      expect(screen.getByText(/blocked by your organization/i)).toBeInTheDocument();
    });
  });

  it('leaves an unblocked toolkit alone', async () => {
    server.use(http.get(SETTINGS_URL, () => HttpResponse.json({ ...PLATFORM_SETTINGS, blocked_toolkits: ['shell'] })));

    renderToolOfType(GITHUB_TOOL);
    // Settled: the banner's absence has to outlive the query resolving, or this
    // would pass against a row that never reads the list at all.
    await waitFor(() => {
      expect(screen.getByText(/Team repo/i)).toBeInTheDocument();
    });
    expect(screen.queryByText(/blocked by your organization/i)).not.toBeInTheDocument();
  });
});

/**
 * Issue 3468: a tool the guardrails block. The server leaves it out of the
 * type catalogue's `args_schemas`, but the toolkit's own stored list (and the
 * attachment's `selected_tools`) still name it. The card compared against the
 * stored list, so the notice could never show.
 */
const TYPES_URL = '/api/v2/elitea_core/toolkits/prompt_lib/:projectId';

const GITLAB_TOOL: AgentToolAssociation = {
  id: '00000079-0000-4000-8001-000000000000',
  tool_id: '00000079-0000-4000-8001-000000000000',
  type: 'gitlab',
  name: 'QA5 gitlab',
  settings: {
    available_tools: ['delete_file', 'list_branches_in_repo'],
    selected_tools: ['delete_file', 'list_branches_in_repo'],
  },
};

/** Serves the gitlab type with `tools` as its catalogue, and reports when the catalogue has been served. */
function serveGitlabTypeWith(tools: readonly string[]): { served: boolean } {
  const state = { served: false };
  const argsSchemas = Object.fromEntries(tools.map((name) => [name, { type: 'object' }]));
  server.use(
    http.get(SETTINGS_URL, () => HttpResponse.json(PLATFORM_SETTINGS)),
    http.get(TYPES_URL, () => {
      state.served = true;
      return HttpResponse.json({ gitlab: { properties: { selected_tools: { args_schemas: argsSchemas } } } });
    }),
  );
  return state;
}

/** Opens the card's tools once the catalogue has been served, so an absence asserted after it means something. */
async function openCard(state: { served: boolean }): Promise<void> {
  const user = userEvent.setup();
  await waitFor(() => expect(state.served).toBe(true));
  await user.click(screen.getByTestId('base-card-body-toggle'));
  expect(await screen.findByText('List branches in repo')).toBeInTheDocument();
}

describe('issue 3468: a tool the guardrails block', () => {
  beforeEach(() => {
    configureGeneratedClient({ baseUrl: '/api/v2' });
  });

  afterEach(() => {
    resetGeneratedClient();
  });

  it('shows "Some tools are not available anymore." and marks the blocked chip unavailable', async () => {
    const state = serveGitlabTypeWith(['list_branches_in_repo']);

    renderToolOfType(GITLAB_TOOL);
    expect(await screen.findByText('Some tools are not available anymore.')).toBeInTheDocument();

    await openCard(state);
    // The unavailable chip carries the warning icon, never a checkmark (EnhancedCardToolActions).
    expect(screen.getByText('Delete file')).toBeInTheDocument();
    expect(screen.getAllByTestId('ErrorOutlineOutlinedIcon')).toHaveLength(1);
  });

  it("flags the chosen tools when the guardrails block every tool of the type", async () => {
    serveGitlabTypeWith([]);

    renderToolOfType(GITLAB_TOOL);
    expect(await screen.findByText('Some tools are not available anymore.')).toBeInTheDocument();
  });

  it('does not flag a chosen tool the toolkit does not list itself (a tool discovered per instance)', async () => {
    const state = serveGitlabTypeWith(['list_branches_in_repo']);
    const discovered: AgentToolAssociation = {
      ...GITLAB_TOOL,
      settings: { available_tools: ['list_branches_in_repo'], selected_tools: ['list_branches_in_repo', 'custom_discovered'] },
    };

    renderToolOfType(discovered);
    await openCard(state);
    expect(screen.queryByTestId('ErrorOutlineOutlinedIcon')).not.toBeInTheDocument();
    expect(screen.queryByText('Some tools are not available anymore.')).not.toBeInTheDocument();
  });

  it('shows no notice and no unavailable chip when every chosen tool is still offered', async () => {
    const state = serveGitlabTypeWith(['delete_file', 'list_branches_in_repo']);

    renderToolOfType(GITLAB_TOOL);
    // The open card renders from the served catalogue, so the absences below are checked after it applied.
    await openCard(state);
    expect(screen.getByText('Delete file')).toBeInTheDocument();
    expect(screen.queryByTestId('ErrorOutlineOutlinedIcon')).not.toBeInTheDocument();
    expect(screen.queryByText('Some tools are not available anymore.')).not.toBeInTheDocument();
  });
});

/**
 * Issue 3721: the toolkit card warns when the toolkit's credential fails.
 *
 * The version validator answers `toolkit_errors`, keyed by `loc[1]` = the
 * toolkit's `elitea_tools.id` (`tool_id` on the row). Before the fix nothing
 * read it, so a toolkit whose credential the provider rejected showed only its
 * name on the agent page.
 */
const VALIDATOR_URL = '/api/v2/elitea_core/version_validator/prompt_lib/:projectId/:applicationId/:versionId';
const AUTH_FAILED = 'Authentication failed. The provider rejected this credential.';

function serveValidator(answers: () => readonly { readonly loc: readonly (string | number)[]; readonly msg: string }[]): { calls: number } {
  const state = { calls: 0 };
  server.use(
    http.get(SETTINGS_URL, () => HttpResponse.json(PLATFORM_SETTINGS)),
    http.get(VALIDATOR_URL, () => {
      state.calls += 1;
      return HttpResponse.json({ valid: true, toolkit_errors: answers().map((entry) => ({ type: 'connection_error', reason: 'auth_failed', ...entry })) });
    }),
  );
  return state;
}

describe('issue 3721: a toolkit whose credential fails', () => {
  beforeEach(() => {
    configureGeneratedClient({ baseUrl: '/api/v2' });
  });

  afterEach(() => {
    resetGeneratedClient();
  });

  it('shows the attention icon and the server message on the card', async () => {
    serveValidator(() => [{ loc: ['tools', '00000078-0000-4000-8001-000000000000', '__root__'], msg: AUTH_FAILED }]);

    renderToolOfType(GITHUB_TOOL);

    expect(await screen.findByText(AUTH_FAILED)).toBeInTheDocument();
    expect(screen.getByTestId('agent-toolkit-refresh-button')).toBeInTheDocument();
  });

  it("leaves the card alone when the entry names another toolkit", async () => {
    const state = serveValidator(() => [{ loc: ['tools', '00000999-0000-4000-8001-000000000000', '__root__'], msg: AUTH_FAILED }]);

    renderToolOfType(GITHUB_TOOL);
    await waitFor(() => expect(state.calls).toBeGreaterThan(0));
    expect(await screen.findByText(/Team repo/i)).toBeInTheDocument();
    expect(screen.queryByText(AUTH_FAILED)).not.toBeInTheDocument();
    expect(screen.queryByTestId('agent-toolkit-refresh-button')).not.toBeInTheDocument();
  });

  it('clears the warning on refresh once the credential is fixed', async () => {
    let fixed = false;
    const state = serveValidator(() => (fixed ? [] : [{ loc: ['tools', '00000078-0000-4000-8001-000000000000', '__root__'], msg: AUTH_FAILED }]));
    const user = userEvent.setup();

    renderToolOfType(GITHUB_TOOL);
    expect(await screen.findByText(AUTH_FAILED)).toBeInTheDocument();

    fixed = true;
    await user.click(screen.getByTestId('agent-toolkit-refresh-button'));

    await waitFor(() => expect(screen.queryByText(AUTH_FAILED)).not.toBeInTheDocument());
    expect(state.calls).toBeGreaterThanOrEqual(2);
  });
});

/**
 * Issue 3959: an attached MCP showed only its name, an orange status icon and
 * the delete icon. `ToolCard` always had slots for the MCP's Log in and Log
 * out; this row never filled them. It now fills them from `entities/mcp`'s
 * connection slot (the app provides `features/mcps`' gate there).
 */
const MCP_TOOL: AgentToolAssociation = {
  id: '00000080-0000-4000-8001-000000000000',
  tool_id: '00000080-0000-4000-8001-000000000000',
  type: 'mcp',
  name: 'Context7',
  settings: { url: 'https://mcp.example.com/mcp' },
};

function gateSaying(isConnected: boolean | undefined, seen: { mcp?: McpConnectionProps['mcp']; projectId?: McpConnectionProps['projectId'] } = {}): ComponentType<McpConnectionProps> {
  return function FakeGate({ mcp, projectId, children }: McpConnectionProps) {
    seen.mcp = mcp;
    seen.projectId = projectId;
    return children({
      isConnected,
      loginAction: isConnected === false ? <button type="button">Fake log in</button> : null,
      logoutAction: isConnected === true ? <button type="button">Fake log out</button> : null,
    });
  };
}

function renderMcpRow(gate: ComponentType<McpConnectionProps> | null, tool: AgentToolAssociation = MCP_TOOL) {
  return renderWithRouterAndProject(
    <McpConnectionContext.Provider value={gate}>
      <AgentToolRow
        tool={tool}
        index={0}
        isDuplicate={false}
        disabled={false}
        viewMode="owner"
        entity={{ applicationId: '00000042-0000-4000-8001-000000000000', versionId: '00000100-0000-4000-8001-000000000000', projectId: 'proj-1' }}
        toolsState={{ tools: [tool], initialTools: [tool], dirty: false, onToolsChange: vi.fn(), onToolRemoved: vi.fn() }}
      />
    </McpConnectionContext.Provider>,
    'proj-1',
  );
}

describe('issue 3959: the MCP status and Log in on the agent Tools card', () => {
  it('shows Log in on the card of an MCP that is not connected, and asks about this MCP in this project', async () => {
    const seen: { mcp?: McpConnectionProps['mcp']; projectId?: McpConnectionProps['projectId'] } = {};
    renderMcpRow(gateSaying(false, seen));

    expect(await screen.findByRole('button', { name: 'Fake log in' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Fake log out' })).not.toBeInTheDocument();
    expect(seen.mcp?.settings?.url).toBe('https://mcp.example.com/mcp');
    // The toolkit's id (`tool_id`), which the OAuth exchange names.
    expect(seen.mcp?.id).toBe('00000080-0000-4000-8001-000000000000');
    expect(seen.projectId).toBe('proj-1');
  });

  it('shows Log out, and no Log in, on the card of a connected MCP', async () => {
    renderMcpRow(gateSaying(true));

    expect(await screen.findByRole('button', { name: 'Fake log out' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Fake log in' })).not.toBeInTheDocument();
  });

  it('asks the slot about a pre-built MCP too', async () => {
    renderMcpRow(gateSaying(false), { ...MCP_TOOL, id: '00000005-0000-4000-8001-000000000000', type: 'mcp_github', name: 'GitHub', settings: {} });

    expect(await screen.findByRole('button', { name: 'Fake log in' })).toBeInTheDocument();
  });

  it('does not ask the slot about a toolkit that is not an MCP', async () => {
    const seen: { mcp?: McpConnectionProps['mcp'] } = {};
    renderMcpRow(gateSaying(false, seen), GITHUB_TOOL);

    expect(await screen.findByTestId('agent-toolkit-card')).toBeVisible();
    expect(seen.mcp).toBeUndefined();
    expect(screen.queryByRole('button', { name: 'Fake log in' })).not.toBeInTheDocument();
  });
});
