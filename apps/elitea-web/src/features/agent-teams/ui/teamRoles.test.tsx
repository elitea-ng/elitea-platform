/**
 * Saved teams take their colours from the theme roles and their spacing from
 * the scale (ADR-0062 stage 4): a team card with its avatars and its menu,
 * the Edit team dialog, and the Save as team dialog.
 */
import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import type { AgentTeam } from '@/shared/api/generated/model';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { spacingStep } from '@/shared/ui/lib/testTheme';
import { guid } from '@/test/guid';
import { renderWithQueryAndTheme } from '@/test/renderWithQueryAndTheme';
import { rulesOf } from '@/test/rulesOf';
import { server } from '@/test/setup';

import { SaveAsTeamDialog } from './SaveAsTeamDialog';
import { TeamCard } from './TeamCard';
import { TeamEditDialog } from './TeamEditDialog';

const BASE = '/api/v2';
const PROJECT = guid(1);
const TEAM = guid(3);

const team: AgentTeam = {
  id: TEAM,
  project_id: PROJECT,
  name: 'Release crew',
  description: 'Writes the notes',
  floor_policy: 'lead',
  lead_position: 1,
  members: ['Mira', 'CI Doctor', 'Scribe', 'Tester', 'Editor', 'Translator', 'Planner'].map((name, index) => ({
    application_id: guid(30 + index),
    project_id: PROJECT,
    version_id: guid(40 + index),
    name,
  })),
  created_by: guid(7),
  created_at: '2026-11-09T10:00:00Z',
  updated_at: '2026-11-09T10:00:00Z',
};

const expectColour = (element: Element, role: string): void => expect(rulesOf(element)).toMatch(new RegExp(`[^-]color: var\\(--el-palette-role-${role}\\)`));

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  server.use(http.get(`${BASE}/elitea_core/applications/prompt_lib/:projectId`, () => HttpResponse.json({ rows: [], total: 0 })));
});
afterEach(() => resetGeneratedClient());

describe('a team card', () => {
  beforeEach(() => {
    renderWithQueryAndTheme(
      <TeamCard
        team={team}
        avatars={new Map()}
        starting={false}
        onStart={vi.fn()}
        onExport={vi.fn()}
        exporting={false}
        onDelete={vi.fn()}
      />,
    );
  });

  it('has the name in the text role, and the description and the time in the muted one', () => {
    expectColour(screen.getByTestId(`agent-team-name-${TEAM}`), 'text');
    expectColour(screen.getByTestId(`agent-team-description-${TEAM}`), 'textMuted');
    expectColour(screen.getByRole('time'), 'textMuted');
  });

  it('has the badge of the lead on the primary role, and its star in the role of a label on that fill', () => {
    const badge = screen.getByTestId('agent-team-lead-badge');
    expect(rulesOf(badge)).toContain('background: var(--el-palette-role-primary)');
    expectColour(badge, 'onPrimary');
  });

  it('has the count of the other agents in the muted role, with the border role around it', () => {
    const more = screen.getByTestId('agent-team-avatars-more');
    expect(more).toHaveTextContent('+2');
    expectColour(more, 'textMuted');
    expect(rulesOf(more)).toContain('border: 1px solid var(--el-palette-role-border)');
  });

  it('has the button that lists the agents, and the list, in the muted role', async () => {
    const toggle = screen.getByTestId(`agent-team-members-toggle-${TEAM}`);
    expectColour(toggle, 'textMuted');
    await userEvent.click(toggle);
    expectColour(screen.getByRole('list', { name: 'Members of Release crew' }), 'textMuted');
  });

  it('has Delete in the danger role', async () => {
    await userEvent.click(screen.getByTestId(`agent-team-menu-${TEAM}`));
    expectColour(await screen.findByTestId(`agent-team-delete-${TEAM}`), 'dangerFill');
  });
});

describe('the Edit team dialog', () => {
  it('has the title of the agents in the muted role, and their count and the hint in the text role', () => {
    renderWithQueryAndTheme(<TeamEditDialog projectId={PROJECT} open team={team} onClose={vi.fn()} />);
    expectColour(screen.getByRole('heading', { name: 'Agents' }), 'textMuted');
    expectColour(screen.getByTestId('agent-team-edit-count'), 'text');
    expectColour(screen.getByText('Agents join a conversation in this order.'), 'text');
  });
});

describe('the Save as team dialog', () => {
  it('has two steps between its parts', () => {
    renderWithQueryAndTheme(<SaveAsTeamDialog projectId={PROJECT} conversationId={guid(12)} defaultName="Release 1.62" open onClose={vi.fn()} />);
    const hint = screen.getByText(/^Saves this conversation/);
    expect(getComputedStyle(hint.parentElement as HTMLElement).gap).toBe(spacingStep(2));
  });
});
