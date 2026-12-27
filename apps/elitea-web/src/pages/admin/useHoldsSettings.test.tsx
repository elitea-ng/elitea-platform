/**
 * The pages that hold a setting ask for the section list only for a caller whose
 * console opens an item that can hold one (issue 4788); any other caller would
 * be refused.
 */
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { waitFor } from '@testing-library/react';
import { HttpResponse, http } from 'msw';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { useAdminConfigSections } from './api/adminConfigurationApi';
import { renderAdminRoute } from './__tests__/testRouter';
import { serveConsoleLevel } from './__tests__/viewOnly';
import { useHoldsSettings } from './useHoldsSettings';

let asked = 0;

function Probe() {
  useAdminConfigSections({ enabled: useHoldsSettings() });
  return <p>probe</p>;
}

beforeEach(() => {
  asked = 0;
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    http.get('*/admin/plugin_config_schemas/administration', () => {
      asked += 1;
      return HttpResponse.json({ sections: [] });
    }),
  );
});

afterEach(() => {
  resetGeneratedClient();
});

describe('who is asked for the section list', () => {
  it('does not ask a caller whose console opens no item that can hold a setting', async () => {
    serveConsoleLevel('read', 'projects');
    const view = renderAdminRoute(<Probe />);
    await view.findByText('probe');
    await new Promise((resolve) => setTimeout(resolve, 150));
    expect(asked).toBe(0);
  });

  it('asks a caller whose console opens one', async () => {
    serveConsoleLevel('read', 'configuration');
    renderAdminRoute(<Probe />);
    await waitFor(() => expect(asked).toBe(1));
  });
});
