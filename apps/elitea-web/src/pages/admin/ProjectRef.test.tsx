import { screen } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { renderAdminRoute } from './__tests__/testRouter';
import { ProjectRef } from './ProjectRef';

const ID = '254d24d7-d582-43db-8eba-218657890e39';
const OTHER = 'd5397d9d-f2cd-4809-9f6a-aae5a39dfb61';

function listing(): void {
  server.use(
    http.get('*/admin/projects/administration', () =>
      HttpResponse.json({
        rows: [{ id: ID, name: 'Default Project', owner_id: '00000001-0000-4000-8001-000000000000', owner_name: 'Ada', admin_names: [], status: 'active', suspended: false, create_success: true, is_personal: false }],
        total: 1,
        counts: { team: 1, personal: 0 },
      }),
    ),
  );
}

beforeEach(() => configureGeneratedClient({ baseUrl: '/api/v2' }));
afterEach(() => resetGeneratedClient());

describe('ProjectRef', () => {
  it('shows the name when the project list knows it, the id stays the tooltip', async () => {
    listing();
    renderAdminRoute(<ProjectRef projectId={ID} />);
    expect(await screen.findByText('Default Project')).toHaveAttribute('aria-label', `Default Project (${ID})`);
  });

  it('shows the short id for a project the list does not hold', async () => {
    listing();
    renderAdminRoute(<ProjectRef projectId={OTHER} />);
    expect(await screen.findByText('d5397d9d…')).toHaveAttribute('aria-label', OTHER);
  });

  it('falls back to the short id when the list is refused', async () => {
    server.use(http.get('*/admin/projects/administration', () => HttpResponse.json({ error: 'forbidden' }, { status: 403 })));
    renderAdminRoute(<ProjectRef projectId={ID} />);
    expect(await screen.findByText('254d24d7…')).toBeInTheDocument();
  });

  it('reads no admin route when it is not to name', async () => {
    const paths: string[] = [];
    server.events.on('request:start', ({ request }) => paths.push(new URL(request.url).pathname));
    renderAdminRoute(<ProjectRef projectId={ID} named={false} />);
    expect(await screen.findByText('254d24d7…')).toBeInTheDocument();
    expect(paths.filter((path) => path.includes('/admin/projects'))).toEqual([]);
    server.events.removeAllListeners();
  });

  it('calls a missing project the platform', () => {
    renderAdminRoute(<ProjectRef projectId={null} />);
    expect(screen.getByText('Platform')).toBeInTheDocument();
  });
});
