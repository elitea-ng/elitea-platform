/**
 * The SKILLS section at scale: a search box once more than eight skills are
 * attached (#3712), and a reason on the disabled + Skill at the cap (#3713).
 */
import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { ATTACHED_SKILLS_SEARCH_THRESHOLD, AttachedSkillList, filterAttachedSkills } from '../ui/AttachedSkillList';
import { AgentSkillsPanel } from '../ui/AgentSkillsPanel';
import { renderWithProviders } from './testUtils';

const BASE = '/api/v2';

const sid = (n: number): string => `${String(n).padStart(8, '0')}-0000-4000-8001-000000000000`;

let attached: { id: string; name: string; description?: string }[] = [];

function skills(count: number): typeof attached {
  return Array.from({ length: count }, (_, index) => ({ id: sid(index + 1), name: `skill-${String(index + 1).padStart(2, '0')}` }));
}

beforeEach(() => {
  attached = [];
  configureGeneratedClient({ baseUrl: BASE });
  server.use(
    http.get(`${BASE}/elitea_core/application_skills/prompt_lib/:projectId/:appVersionId`, () =>
      HttpResponse.json({ items: attached, total: attached.length }),
    ),
    http.get(`${BASE}/elitea_core/skills/prompt_lib/:projectId`, () => HttpResponse.json({ items: [], total: 0 })),
  );
});

afterEach(() => {
  resetGeneratedClient();
});

function renderPanel(): void {
  renderWithProviders(
    <AgentSkillsPanel
      projectId={'00000002-0000-4000-8001-000000000000'}
      appVersionId={'00000011-0000-4000-8001-000000000000'}
    />,
  );
}

describe('filterAttachedSkills', () => {
  const list = [
    { id: sid(1), name: 'Ledger-Sync', description: 'books entries' },
    { id: sid(2), name: 'Migrator', description: 'Moves PostgreSQL schemas' },
    { id: sid(3), name: 'Echo' },
  ];

  it('matches the name or the description, case ignored', () => {
    expect(filterAttachedSkills(list, 'ledger').map((skill) => skill.id)).toEqual([sid(1)]);
    expect(filterAttachedSkills(list, 'postgresql').map((skill) => skill.id)).toEqual([sid(2)]);
    expect(filterAttachedSkills(list, '  ECHO ').map((skill) => skill.id)).toEqual([sid(3)]);
    expect(filterAttachedSkills(list, 'nothing-here')).toEqual([]);
    expect(filterAttachedSkills(list, '   ')).toBe(list);
  });
});

describe('AgentSkillsPanel search (#3712)', () => {
  it('shows no search box at eight attached skills', async () => {
    attached = skills(ATTACHED_SKILLS_SEARCH_THRESHOLD);
    renderPanel();
    await waitFor(() => expect(screen.getByTestId('agent-skills-counter')).toHaveTextContent('8/50'));
    expect(screen.queryByTestId('agent-attached-skill-search')).not.toBeInTheDocument();
  });

  it('filters past eight skills and keeps the counter at the total', async () => {
    const user = userEvent.setup();
    attached = [...skills(8), { id: sid(99), name: 'migrator', description: 'Moves PostgreSQL schemas' }];
    renderPanel();
    await waitFor(() => expect(screen.getByTestId('agent-skills-counter')).toHaveTextContent('9/50'));

    const search = screen.getByTestId('agent-attached-skill-search');
    await user.type(search, 'postgresql');
    expect(screen.getByText('migrator')).toBeInTheDocument();
    expect(screen.queryByText('skill-01')).not.toBeInTheDocument();
    expect(screen.getByTestId('agent-skills-counter')).toHaveTextContent('9/50');

    await user.clear(search);
    await user.type(search, 'no-such-skill');
    expect(screen.getByTestId('agent-attached-skill-no-match')).toHaveTextContent('No attached skills match your search.');
    expect(screen.getByTestId('agent-skills-counter')).toHaveTextContent('9/50');
  });
});

describe('AttachedSkillList query reset', () => {
  it('drops the search text when the list falls to the threshold', async () => {
    const user = userEvent.setup();
    const props = { readOnly: true, isDetaching: false, onDetach: () => undefined };
    const { rerender } = renderWithProviders(<AttachedSkillList skills={skills(9)} {...props} />);
    await user.type(screen.getByTestId('agent-attached-skill-search'), 'skill-09');
    expect(screen.queryByText('skill-01')).not.toBeInTheDocument();

    rerender(<AttachedSkillList skills={skills(8)} {...props} />);
    rerender(<AttachedSkillList skills={skills(10)} {...props} />);
    expect(screen.getByTestId('agent-attached-skill-search')).toHaveValue('');
    expect(screen.getByText('skill-01')).toBeInTheDocument();
  });
});

describe('AgentSkillsPanel + Skill at the cap (#3713)', () => {
  it('says why + Skill is disabled', async () => {
    const user = userEvent.setup();
    attached = skills(50);
    renderPanel();
    await waitFor(() => expect(screen.getByTestId('agent-skills-counter')).toHaveTextContent('50/50'));
    expect(screen.getByTestId('agent-add-skill-button')).toBeDisabled();

    await user.hover(screen.getByTestId('agent-add-skill-wrap'));
    expect(await screen.findByRole('tooltip')).toHaveTextContent('Maximum number of skills reached');
    // Keyboard and screen readers: the wrapper takes focus and names the reason.
    expect(screen.getByTestId('agent-add-skill-wrap')).toHaveAttribute('tabindex', '0');
    expect(screen.getByTestId('agent-add-skill-wrap')).toHaveAccessibleName('Maximum number of skills reached');
  });

  it('shows no tooltip while there is room', async () => {
    const user = userEvent.setup();
    attached = skills(3);
    renderPanel();
    await waitFor(() => expect(screen.getByTestId('agent-skills-counter')).toHaveTextContent('3/50'));
    await user.hover(screen.getByTestId('agent-add-skill-wrap'));
    expect(screen.queryByRole('tooltip')).not.toBeInTheDocument();
    expect(screen.getByTestId('agent-add-skill-wrap')).not.toHaveAttribute('tabindex');
  });
});
