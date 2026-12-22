import { RouterProvider, createMemoryHistory, createRootRoute, createRouter } from '@tanstack/react-router';
import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import {
  selectPermissions,
  selectProjectId,
  useCurrentUserPermissions,
  useSelectedProjectId,
} from './useRouterAuth';

describe('selectProjectId (pure)', () => {
  it('reads auth.getSelectedProjectId() when present', () => {
    expect(selectProjectId({ auth: { getSelectedProjectId: () => 'proj-1' } })).toBe('proj-1');
  });

  it('returns undefined for a not-yet-wired context', () => {
    expect(selectProjectId({})).toBeUndefined();
    expect(selectProjectId(undefined)).toBeUndefined();
    expect(selectProjectId(null)).toBeUndefined();
    expect(selectProjectId('nope')).toBeUndefined();
  });
});

describe('selectPermissions (pure)', () => {
  it('reads auth.getUser().permissions when present', () => {
    expect(selectPermissions({ auth: { getUser: () => ({ permissions: ['a', 'b'] }) } })).toEqual(['a', 'b']);
  });

  it('defaults to an empty array when the user or permissions are absent', () => {
    expect(selectPermissions({ auth: { getUser: () => undefined } })).toEqual([]);
    expect(selectPermissions({ auth: {} })).toEqual([]);
    expect(selectPermissions({})).toEqual([]);
    expect(selectPermissions(undefined)).toEqual([]);
  });
});

function ProbeComponent() {
  const projectId = useSelectedProjectId();
  const permissions = useCurrentUserPermissions();
  return (
    <output>
      {projectId ?? 'none'}|{permissions.join(',')}
    </output>
  );
}

function renderWithRouterContext(auth: {
  getSelectedProjectId: () => string | undefined;
  getUser: () => { permissions?: readonly string[] } | undefined;
}) {
  const rootRoute = createRootRoute({ component: ProbeComponent });
  const router = createRouter({
    routeTree: rootRoute,
    history: createMemoryHistory({ initialEntries: ['/'] }),
    context: { auth },
  });
  return render(<RouterProvider router={router} />);
}

describe('useSelectedProjectId / useCurrentUserPermissions (wiring)', () => {
  it('resolves the id and permissions supplied through the real router root context', async () => {
    renderWithRouterContext({
      getSelectedProjectId: () => 'proj-42',
      getUser: () => ({ permissions: ['models.applications.applications.list'] }),
    });
    expect(await screen.findByText('proj-42|models.applications.applications.list')).toBeInTheDocument();
  });

  it('resolves to "none" / empty against the stub-shaped context', async () => {
    renderWithRouterContext({ getSelectedProjectId: () => undefined, getUser: () => undefined });
    expect(await screen.findByText('none|')).toBeInTheDocument();
  });
});
