/**
 * Choosing another section of the Configuration list with edits that are not
 * saved asks first (issue 4788); "stay" keeps the section and the draft.
 */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { AdminConfigurationOf } from './Configuration';
import { ALL_HOMES } from './configurationPlacement';
import { renderAdminRoute } from './__tests__/testRouter';

const SECTIONS = [
  { id: 'dedicated_banner', title: 'Banner', fields: [{ key: 'banner_message', type: 'string', title: 'Message', default: '' }] },
  { id: 'voice_features', title: 'Voice', fields: [{ key: 'voice_on', type: 'boolean', title: 'Turned on', default: true }] },
];

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    http.get('*/admin/plugin_config_schemas/administration', () => HttpResponse.json({ sections: SECTIONS })),
    http.get('*/admin/plugin_config_values/administration/:section', () => HttpResponse.json({ values: {} })),
  );
});

afterEach(() => {
  resetGeneratedClient();
  vi.restoreAllMocks();
});

async function typeInBanner(): Promise<void> {
  const field = await screen.findByRole('textbox', { name: 'Message' });
  await userEvent.type(field, 'Back soon');
}

describe('another section with edits that are not saved', () => {
  it('asks, and stays on the section with the draft when the answer is no', async () => {
    const ask = vi.spyOn(window, 'confirm').mockReturnValue(false);
    renderAdminRoute(<AdminConfigurationOf homes={ALL_HOMES} />);
    await typeInBanner();
    await userEvent.click(screen.getByRole('button', { name: /Voice/ }));
    expect(ask).toHaveBeenCalledTimes(1);
    expect(screen.getByRole('textbox', { name: 'Message' })).toHaveValue('Back soon');
  });

  it('opens the other section when the answer is yes', async () => {
    const ask = vi.spyOn(window, 'confirm').mockReturnValue(true);
    renderAdminRoute(<AdminConfigurationOf homes={ALL_HOMES} />);
    await typeInBanner();
    await userEvent.click(screen.getByRole('button', { name: /Voice/ }));
    expect(ask).toHaveBeenCalledTimes(1);
    expect(await screen.findByRole('switch', { name: 'Turned on' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: /Voice/ })).toHaveAttribute('aria-current', 'true');
    expect(screen.getByRole('button', { name: /Banner/ })).not.toHaveAttribute('aria-current');
  });

  it('does not ask when nothing was changed', async () => {
    const ask = vi.spyOn(window, 'confirm').mockReturnValue(false);
    renderAdminRoute(<AdminConfigurationOf homes={ALL_HOMES} />);
    await screen.findByRole('textbox', { name: 'Message' });
    await userEvent.click(screen.getByRole('button', { name: /Voice/ }));
    expect(ask).not.toHaveBeenCalled();
    expect(await screen.findByRole('switch', { name: 'Turned on' })).toBeInTheDocument();
  });
});
