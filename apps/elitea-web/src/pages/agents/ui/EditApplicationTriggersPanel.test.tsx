import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { screen } from '@testing-library/react';
import { HttpResponse, http } from 'msw';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { renderAgentsRoute } from '../__tests__/testRouter';
import { EditApplicationTriggersPanel } from './EditApplicationTriggersPanel';

/**
 * The agent editor's "Webhooks" section (ADR-0069). The behaviour of the
 * list and of every action is tested with the component itself
 * (`entities/inbound-webhook`); this file proves the agent editor shows that
 * component, on the webhook routes, and never the route that no longer makes
 * a trigger.
 */

interface Served {
  listReads: number;
  legacyCreates: number;
}

function serve(): Served {
  const served: Served = { listReads: 0, legacyCreates: 0 };
  server.use(
    http.get('*/projects/:projectId/application_versions/:versionId/inbound_webhooks', () => {
      served.listReads += 1;
      return HttpResponse.json({ items: [], truncated: false });
    }),
    http.get('*/pipeline_triggers/prompt_lib/:projectId/:versionId', () => HttpResponse.json({ configured: false })),
    http.post('*/pipeline_triggers/prompt_lib/:projectId/:versionId', () => {
      served.legacyCreates += 1;
      return HttpResponse.json({ error: 'no', code: 'webhook_legacy_create_refused' }, { status: 409 });
    }),
  );
  return served;
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
});

afterEach(() => {
  resetGeneratedClient();
});

describe('EditApplicationTriggersPanel', () => {
  it('renders nothing until the agent version is resolved', () => {
    serve();
    renderAgentsRoute(<EditApplicationTriggersPanel projectId="9" versionId={undefined} isReadOnly={false} />, '/agents/all/42', {
      projectId: '00000009-0000-4000-8001-000000000000',
    });
    expect(screen.queryByTestId('edit-application-triggers-panel')).not.toBeInTheDocument();
  });

  it('shows the webhooks of the version, read from the webhook list route', async () => {
    const served = serve();
    renderAgentsRoute(<EditApplicationTriggersPanel projectId="00000009-0000-4000-8001-000000000000" versionId="00000001-0000-4000-8001-000000000000" isReadOnly={false} />, '/agents/all/42', {
      projectId: '00000009-0000-4000-8001-000000000000',
    });
    expect(await screen.findByText('Webhooks')).toBeInTheDocument();
    expect(await screen.findByText('You have no webhooks on this version yet.')).toBeInTheDocument();
    expect(served.listReads).toBeGreaterThan(0);
    expect(served.legacyCreates).toBe(0);
  });

  it('offers no way to make a webhook to a person who may only read', async () => {
    serve();
    renderAgentsRoute(<EditApplicationTriggersPanel projectId="00000009-0000-4000-8001-000000000000" versionId="00000001-0000-4000-8001-000000000000" isReadOnly />, '/agents/all/42', { projectId: '00000009-0000-4000-8001-000000000000' });
    expect(await screen.findByTestId('inbound-webhook-create')).toBeDisabled();
  });
});
