/**
 * ADR-0058 E6.5: a local turn the gateway refused asks the notices route once it ends, with the host's execution id
 * (its `model_gateway.*` code is no chat failure code: the notice the code means is what qualifies it), and the
 * route's typed notice of the same kind replaces the code's, adding the control's name.
 */
import { render, screen, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { blockedNoticeExampleValues } from '@/test/blockedNoticeExamples';
import { server } from '@/test/setup';

import { WithRouteNotices } from './turnNotices';

const REFERENCE = '3f2a9c4e8b1d6a7f0e5c2b9d4a8f1e6c';
let asked: string[] = [];

function Probe({ executionId }: { executionId: string }): React.JSX.Element {
  const view = {
    phase: 'error' as const, items: [], approvals: [],
    error: { code: 'model_gateway.guardrail_blocked', message: 'neutral', stage: 'input', reference: REFERENCE, execution_id: executionId },
  };
  return (
    <WithRouteNotices view={view} projectId={'00000042-0000-4000-8001-000000000000'}>
      {(shown) => <output data-testid="notices">{JSON.stringify(shown.error?.notices ?? null)}</output>}
    </WithRouteNotices>
  );
}

describe('WithRouteNotices on a local turn', () => {
  beforeEach(() => {
    asked = [];
    configureGeneratedClient({ baseUrl: '/api/v2' });
    server.use(http.get('/api/v2/elitea_core/guardrail_notices/prompt_lib/00000042-0000-4000-8001-000000000000/:runId', ({ params }) => {
      asked.push(String(params.runId));
      const notice = { ...blockedNoticeExampleValues().BlockedNoticeGuardrailInput, policy: 'Customer data' };
      return HttpResponse.json({ run_id: params.runId, notices: [], blocked_notices: [notice] });
    }));
  });
  afterEach(() => { resetGeneratedClient(); });

  it('asks the route with the execution id once the turn ended, and takes its notice with the control name', async () => {
    render(<Probe executionId="local-exec-1" />);
    await waitFor(() => expect(screen.getByTestId('notices').textContent).toContain('Customer data'), { timeout: 5000 });
    expect(asked).toEqual(['local-exec-1']);
  });

});
