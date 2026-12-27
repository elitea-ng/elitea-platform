/**
 * The settings a page draws for its subject (issue 4788): a page whose only
 * section is its subject shows no second title; a page with several names each.
 */
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { screen } from '@testing-library/react';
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
