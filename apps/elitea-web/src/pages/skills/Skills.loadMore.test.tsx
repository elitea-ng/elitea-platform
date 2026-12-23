import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { Skills } from './Skills';
import { renderSkillsRoute } from './__tests__/testRouter';

const BASE = '/api/v2';
const row = (n: number) => ({
  id: `skill-${n}`,
  project_id: 'project-1',
  name: `Skill ${n}`,
  description: `Skill number ${n}`,
  type: 'skill',
  is_default: false,
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
});
const pageOf = (page: number, size: number, total: number) => ({
  items: Array.from({ length: Math.min(size, total - (page - 1) * size) }, (_, i) => row((page - 1) * size + i + 1)),
  total,
  page,
  page_size: size,
  total_pages: Math.ceil(total / size),
});

beforeEach(() => configureGeneratedClient({ baseUrl: BASE }));
afterEach(() => resetGeneratedClient());

describe('Skills page Load more (issue 3778 class)', () => {
  it('adds the next page under the skills shown and hides the button after the last page', async () => {
    const user = userEvent.setup();
    const asked: string[] = [];
    server.use(
      http.get(`${BASE}/elitea_core/skills/prompt_lib/:projectId`, ({ request }) => {
        const page = Number(new URL(request.url).searchParams.get('page') ?? '1');
        asked.push(String(page));
        return HttpResponse.json(pageOf(page, 2, 3));
      }),
    );
    renderSkillsRoute(<Skills />);
    expect(await screen.findByText('Skill 1')).toBeInTheDocument();
    expect(screen.queryByText('Skill 3')).toBeNull();
    await user.click(screen.getByTestId('skills-load-more'));
    expect(await screen.findByText('Skill 3')).toBeInTheDocument();
    expect(screen.getByText('Skill 1')).toBeInTheDocument();
    expect(screen.getByText('Skill 2')).toBeInTheDocument();
    expect(screen.queryByTestId('skills-load-more')).toBeNull();
    expect(asked).toEqual(['1', '2']);
  });

  it('keeps the skills shown when a later page fails, and retries that page', async () => {
    const user = userEvent.setup();
    let failSecond = true;
    server.use(
      http.get(`${BASE}/elitea_core/skills/prompt_lib/:projectId`, ({ request }) => {
        const page = Number(new URL(request.url).searchParams.get('page') ?? '1');
        if (page === 2 && failSecond) return HttpResponse.json({ error: 'boom' }, { status: 500 });
        return HttpResponse.json(pageOf(page, 2, 3));
      }),
    );
    renderSkillsRoute(<Skills />);
    await screen.findByText('Skill 1');
    await user.click(screen.getByTestId('skills-load-more'));
    expect(await screen.findByRole('alert')).toHaveTextContent('The next skills could not be loaded');
    expect(screen.getByText('Skill 1')).toBeInTheDocument();
    failSecond = false;
    await user.click(screen.getByTestId('skills-load-more'));
    expect(await screen.findByText('Skill 3')).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByRole('alert')).toBeNull());
  });
});
