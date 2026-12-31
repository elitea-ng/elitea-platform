import { describe, expect, it } from 'vitest';

import { resolveForkSource, type ForkSourceContext } from './forkSource';

const MINE = '00000000-0000-4000-8000-000000000002';
const OTHER = '00000000-0000-4000-8000-000000000003';
const PUBLIC = '00000000-0000-4000-8000-000000000001';
const SOURCE = '00000000-0000-4000-8000-0000000000aa';
const LISTING = '00000000-0000-4000-8000-0000000000bb';

const context: ForkSourceContext = { currentProjectId: MINE, publicProjectId: PUBLIC, memberProjectIds: [MINE, OTHER] };

describe('resolveForkSource (#4972)', () => {
  it('opens a source of the same project as an agent there', () => {
    expect(resolveForkSource({ parent_entity_id: SOURCE, parent_project_id: MINE }, context)).toEqual({ kind: 'agent', projectId: MINE, agentId: SOURCE, sameProject: true });
  });

  it('opens a source of another project in that project, not in the current one', () => {
    expect(resolveForkSource({ parent_entity_id: SOURCE, parent_project_id: OTHER }, context)).toEqual({ kind: 'agent', projectId: OTHER, agentId: SOURCE, sameProject: false });
  });

  it('opens the listing of a fork from the Marketplace', () => {
    expect(resolveForkSource({ parent_entity_id: SOURCE, parent_project_id: PUBLIC, origin_listing_id: LISTING }, context)).toEqual({ kind: 'listing', listingId: LISTING });
  });

  it('looks the listing up by the published agent when the row names no listing', () => {
    expect(resolveForkSource({ parent_entity_id: SOURCE, parent_project_id: PUBLIC }, context)).toEqual({ kind: 'catalog', entityId: SOURCE });
  });

  it('shows no link to a project that the person is not a member of', () => {
    const outsider = { ...context, memberProjectIds: [MINE] };
    expect(resolveForkSource({ parent_entity_id: SOURCE, parent_project_id: OTHER }, outsider)).toEqual({ kind: 'unavailable', reason: 'no-access' });
  });

  it('keeps the link while the list of projects is not known', () => {
    const unknown = { ...context, memberProjectIds: undefined };
    expect(resolveForkSource({ parent_entity_id: SOURCE, parent_project_id: OTHER }, unknown)?.kind).toBe('agent');
  });

  it('is not a fork without a source id', () => {
    expect(resolveForkSource({ parent_project_id: OTHER }, context)).toBeUndefined();
    expect(resolveForkSource(null, context)).toBeUndefined();
  });
});
