/**
 * The settings a page draws for its subject (issue 4788): a page whose only
 * section is its subject shows no second title; a page with several names each.
 */
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { ConfigSectionsOnPage } from './ConfigSectionsOnPage';
import { renderAdminRoute } from './__tests__/testRouter';
import { serveConsoleLevel } from './__tests__/viewOnly';

const section = (id: string, title: string) => ({
  id,
  title,
  level: 'write',
  fields: [{ key: `${id}_on`, type: 'boolean', title: `${title} on` }],
});

function serve(...sections: readonly unknown[]): void {
  server.use(
    http.get('*/admin/plugin_config_schemas/administration', () => HttpResponse.json({ sections })),
    http.get('*/admin/plugin_config_values/administration/:section', () => HttpResponse.json({ values: {} })),
  );
}

beforeEach(() => {
  serveConsoleLevel('write', 'security-signals');
  configureGeneratedClient({ baseUrl: '/api/v2' });
});
afterEach(() => {
  resetGeneratedClient();
});

describe('the settings of a page', () => {
  it('show no title of their own when the page has one section', async () => {
    serve(section('security_signals', 'Security signals'));
    renderAdminRoute(<ConfigSectionsOnPage home="security-signals" />);

    expect(await screen.findByRole('region', { name: 'Security signals' })).toBeInTheDocument();
    expect(screen.queryByRole('heading')).toBeNull();
  });

  it('name each section when the page has several', async () => {
    serve(section('entitlement_export', 'Entitlement export'), section('session_policy', 'Session policy'));
    renderAdminRoute(<ConfigSectionsOnPage home="access" />);

    expect(await screen.findByRole('heading', { name: 'Session policy' })).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'Entitlement export' })).toBeInTheDocument();
  });
});

describe('the web search form next to the providers table', () => {
  const WEB_SEARCH = {
    id: 'web_search',
    title: 'Search and fetch limits',
    level: 'write',
    fields: [
      { key: 'enabled_providers', type: 'array', title: 'Enabled providers' },
      { key: 'default_search_provider', type: 'string', title: 'Default provider' },
      { key: 'max_results_cap', type: 'integer', title: 'Search results', minimum: 1, maximum: 50 },
    ],
  };

  it('leaves out the two fields the table owns, and a save never sends them', async () => {
    const puts: unknown[] = [];
    serve(WEB_SEARCH);
    server.use(
      http.get('*/admin/plugin_config_values/administration/web_search', () =>
        HttpResponse.json({
          values: { enabled_providers: ['brave'], default_search_provider: 'brave', max_results_cap: 5 },
        }),
      ),
      http.put('*/admin/plugin_config_values/administration/web_search', async ({ request }) => {
        puts.push(await request.json());
        return HttpResponse.json({ values: {} });
      }),
    );
    const user = userEvent.setup();
    renderAdminRoute(<ConfigSectionsOnPage home="providers-web" />);

    const results = await screen.findByRole('spinbutton', { name: 'Search results' });
    expect(screen.queryByText('Enabled providers')).toBeNull();
    expect(screen.queryByText('Default provider')).toBeNull();
    await waitFor(() => expect(results).toBeEnabled());
    await user.clear(results);
    await user.type(results, '8');
    await user.click(screen.getByRole('button', { name: /^Save/ }));
    await waitFor(() => expect(puts).toHaveLength(1));
    expect(puts[0]).toMatchObject({ values: { max_results_cap: 8 } });
    expect(JSON.stringify(puts[0])).not.toMatch(/enabled_providers|default_search_provider/u);
  });

  it('names a single form that stands below other content, and leaves a form alone on its page to the page title', async () => {
    serve(WEB_SEARCH);
    const view = renderAdminRoute(<ConfigSectionsOnPage home="providers-web" belowOtherContent />);
    expect(await screen.findByRole('heading', { level: 2, name: 'Search and fetch limits' })).toBeVisible();
    view.unmount();
    renderAdminRoute(<ConfigSectionsOnPage home="providers-web" />);
    await screen.findByTestId('admin-section-web_search');
    expect(screen.queryByRole('heading', { level: 2 })).toBeNull();
  });
});
