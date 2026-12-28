/**
 * Rendering and behaviour tests for `pages/admin/Configuration.tsx` (unit A14).
 *
 * The bar is not "the page renders". Almost every section of this page is one
 * this deployment cannot serve, and the failure this unit exists to remove is a
 * form that looks live and saves into a void — so each test asserts one of:
 *
 *  - the REQUEST a control produced (a save that sends the whole section, or the
 *    wrong section's keys, looks identical on screen to one that does not);
 *  - that a section with no backend states a REASON instead of rendering a form;
 *  - that the reason shown is the SERVER's, not one the page invented.
 */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { AdminConfiguration, AdminConfigurationOf } from './Configuration';
import { isFieldVisible, widgetFor } from './ConfigurationSectionForm';
import { listItemTypeFor } from './configurationFields';
import { linkUrlError, toConfigLinks, withoutBlankLinks } from './ConfigurationLinksEditor';
import { confirmDangerousAction } from './__tests__/dangerousDialog';
import { renderAdminRoute } from './__tests__/testRouter';
import { enabledWriteControls, findViewOnlyNotice, serveConsoleLevel } from './__tests__/viewOnly';

interface RecordedRequest {
  readonly method: string;
  readonly url: string;
  readonly body: unknown;
}

let recorded: RecordedRequest[] = [];

const WITHHELD_REASON =
  'these settings have no equivalent on this platform: the reference page collected them from plugin heartbeats';

const SECTIONS = [
  {
    id: 'voice_features',
    title: 'Voice Features',
    unavailable_reason: WITHHELD_REASON,
    fields: [{ key: 'blocked_toolkits', type: 'array', title: 'Blocked Toolkits' }],
  },
  {
    id: 'resources',
    title: 'Resources',
    description: 'Configure resource cards displayed on the Help Center.',
    fields: [
      {
        key: 'resources_documentation_enabled',
        type: 'boolean',
        title: 'Documentation Card Enabled',
        default: true,
      },
      {
        key: 'resources_documentation_title',
        type: 'string',
        title: 'Documentation Card Title',
        default: 'Documentation',
      },
      {
        key: 'resources_documentation_links',
        type: 'array',
        title: 'Documentation Links',
        default: [],
      },
    ],
  },
  {
    // A section that is STILL unavailable. It used to be `advanced`, which is
    // no longer declared at all: its subject is plugin loading, which the
    // target architecture removes on purpose, so the row was removed rather
    // than left saying "not available here" forever. `runtime` followed
    // `advanced` out the door for the same reason — see config_schemas.go's
    // "Observability, Runtime and Admin Panel are GONE too" note — so this
    // fixture now stands in with `support_assistant`, a section that genuinely stays
    // withheld (its data is three unrelated shapes a flat form cannot express).
    id: 'support_assistant',
    title: 'Support Assistant',
    unavailable_reason: 'these settings have no equivalent on this platform',
    fields: [],
  },
];

const STORED_VALUES: Record<string, unknown> = {
  resources_documentation_enabled: true,
  resources_documentation_title: 'Handbook',
  resources_documentation_links: [{ title: 'Start here', url: 'https://docs.example.com/start' }],
};

let saveResponse: () => Response = () => HttpResponse.json({ saved: true, values: STORED_VALUES });

function useConfigHandlers(): void {
  server.use(
    http.get('*/console/plugin_config_schemas/console', ({ request }) => {
      recorded.push({ method: 'GET-schemas', url: request.url, body: null });
      return HttpResponse.json({ sections: SECTIONS });
    }),
    http.get('*/console/plugin_config_values/console/:section', ({ request, params }) => {
      recorded.push({ method: 'GET-values', url: request.url, body: null });
      // Mirrors the server: an unavailable section answers 501 with its reason,
      // never 200 with defaults.
      const section = SECTIONS.find((entry) => entry.id === params.section);
      if (section?.unavailable_reason !== undefined) {
        return HttpResponse.json({ error: section.unavailable_reason }, { status: 501 });
      }
      return HttpResponse.json({ values: STORED_VALUES });
    }),
    http.put('*/console/plugin_config_values/console/:section', async ({ request }) => {
      recorded.push({ method: 'PUT', url: request.url, body: await request.json() });
      return saveResponse();
    }),
  );
}

function writes(): RecordedRequest[] {
  return recorded.filter((entry) => entry.method === 'PUT');
}

async function waitForResources(): Promise<void> {
  await screen.findByRole('textbox', { name: 'Documentation Card Title' });
}

beforeEach(() => {
  recorded = [];
  saveResponse = () => HttpResponse.json({ saved: true, values: STORED_VALUES });
  configureGeneratedClient({ baseUrl: '/api/v2' });
  useConfigHandlers();
});

afterEach(() => {
  vi.restoreAllMocks();
  resetGeneratedClient();
});

describe('AdminConfiguration — which section opens', () => {
  it('opens on the first AVAILABLE section, not the first one in schema order', async () => {
    renderAdminRoute(<AdminConfiguration />);
    await waitForResources();

    // `voice_features` is first in the list and unavailable. Opening on it would
    // show a refusal notice as the page's front door.
    expect(screen.queryByTestId('admin-configuration-unavailable')).not.toBeInTheDocument();
    expect(screen.getByText('Configure resource cards displayed on the Help Center.')).toBeInTheDocument();
  });

  it('never fetches values for a section the server declared unavailable', async () => {
    renderAdminRoute(<AdminConfiguration />);
    await waitForResources();
    await userEvent.click(screen.getByRole('button', { name: /Voice Features/ }));

    await screen.findByTestId('admin-configuration-unavailable');
    // Asking for values it has already been told it cannot have would put a
    // load error on top of an explanation.
    const guardrailReads = recorded.filter(
      (entry) => entry.method === 'GET-values' && entry.url.includes('/voice_features'),
    );
    expect(guardrailReads).toHaveLength(0);
  });

  it('marks unavailable sections in the sidebar before they are opened', async () => {
    renderAdminRoute(<AdminConfiguration />);
    await waitForResources();
    expect(screen.getAllByText('Not available here')).toHaveLength(2);
  });
});

describe('AdminConfiguration — the unavailable sections', () => {
  it("shows the SERVER's reason rather than a form or an empty pane", async () => {
    renderAdminRoute(<AdminConfiguration />);
    await waitForResources();
    await userEvent.click(screen.getByRole('button', { name: /Voice Features/ }));

    const notice = await screen.findByTestId('admin-configuration-unavailable');
    expect(notice).toHaveTextContent('no equivalent on this platform');
    // No control from that section is drawn — a disabled field would still read
    // as "this is configurable, just not right now".
    expect(screen.queryByRole('textbox', { name: 'Blocked Toolkits' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /^Save/ })).not.toBeInTheDocument();
  });

  it('offers no save control at all on an unavailable section', async () => {
    renderAdminRoute(<AdminConfiguration />);
    await waitForResources();
    await userEvent.click(screen.getByRole('button', { name: /Support Assistant/ }));

    await screen.findByTestId('admin-configuration-unavailable');
    expect(screen.queryByRole('button', { name: /^Save/ })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /^Discard/ })).not.toBeInTheDocument();
  });
});

describe('AdminConfiguration — the server notice', () => {
  it("shows the section's notice above the form, as the server states it", async () => {
    const notice = 'Storage encryption at rest: attested by operator.';
    server.use(
      http.get('*/console/plugin_config_schemas/console', () =>
        HttpResponse.json({
          sections: SECTIONS.map((section) => (section.id === 'resources' ? { ...section, notice } : section)),
        }),
      ),
    );
    renderAdminRoute(<AdminConfiguration />);
    await waitForResources();
    expect(screen.getByTestId('admin-configuration-notice')).toHaveTextContent(notice);
  });

  it('shows no notice when the server states none', async () => {
    renderAdminRoute(<AdminConfiguration />);
    await waitForResources();
    expect(screen.queryByTestId('admin-configuration-notice')).toBeNull();
  });
});

describe('AdminConfiguration — the save', () => {
  it('sends ONLY the fields the operator changed', async () => {
    renderAdminRoute(<AdminConfiguration />);
    await waitForResources();

    const title = screen.getByRole('textbox', { name: 'Documentation Card Title' });
    await userEvent.clear(title);
    await userEvent.type(title, 'Platform Handbook');
    await userEvent.click(screen.getByRole('button', { name: /^Save/ }));

    await waitFor(() => {
      expect(writes()).toHaveLength(1);
    });
    const body = writes()[0]?.body as { values: Record<string, unknown> };
    expect(body.values).toEqual({ resources_documentation_title: 'Platform Handbook' });
    // Re-asserting untouched fields is how a save of one card makes an unrelated
    // stored value the server would now refuse fail the whole request.
    expect(Object.keys(body.values)).toHaveLength(1);
    expect(writes()[0]?.url).toContain('/console/resources');
  });

  it('shows no Save until something changes, and none again after a successful save', async () => {
    renderAdminRoute(<AdminConfiguration />);
    await waitForResources();

    expect(screen.queryByRole('button', { name: /^Save/ })).toBeNull();

    await userEvent.type(
      screen.getByRole('textbox', { name: 'Documentation Card Title' }),
      '!',
    );
    expect(screen.getByRole('button', { name: /^Save/ })).toBeEnabled();

    await userEvent.click(screen.getByRole('button', { name: /^Save/ }));
    await screen.findByTestId('admin-configuration-saved');
    await waitFor(() => {
      expect(screen.queryByRole('button', { name: /^Save/ })).toBeNull();
    });
  });

  it('drops blank link rows rather than sending them', async () => {
    renderAdminRoute(<AdminConfiguration />);
    await waitForResources();

    await userEvent.click(screen.getByRole('button', { name: /Add link/ }));
    await userEvent.click(screen.getByRole('button', { name: /^Save/ }));

    await waitFor(() => {
      expect(writes()).toHaveLength(1);
    });
    const body = writes()[0]?.body as { values: Record<string, unknown> };
    // The row the operator added and left empty is not a link, and the server
    // would have to decide what an untitled, URL-less entry means.
    expect(body.values.resources_documentation_links).toEqual([
      { title: 'Start here', url: 'https://docs.example.com/start' },
    ]);
  });

  it("renders the server's refusal sentence, not a generic failure", async () => {
    saveResponse = () =>
      HttpResponse.json(
        {
          error:
            '"resources_documentation_links"[0] url must use http or https; "javascript" links are refused',
        },
        { status: 400 },
      );

    renderAdminRoute(<AdminConfiguration />);
    await waitForResources();
    await userEvent.type(screen.getByRole('textbox', { name: 'Documentation Card Title' }), '!');
    await userEvent.click(screen.getByRole('button', { name: /^Save/ }));

    const alert = await screen.findByTestId('admin-configuration-error');
    // Every refusal from this endpoint names an input the operator can act on.
    // Collapsing them into "Failed to save" throws that away.
    expect(alert).toHaveTextContent('must use http or https');
    expect(alert).not.toHaveTextContent('Failed to save this section.');
  });

  it('discards edits when the operator switches section, rather than carrying them across', async () => {
    // The person agrees to lose the edits (declining keeps them: ConfigurationUnsaved.test.tsx).
    vi.spyOn(window, 'confirm').mockReturnValue(true);
    renderAdminRoute(<AdminConfiguration />);
    await waitForResources();

    await userEvent.type(screen.getByRole('textbox', { name: 'Documentation Card Title' }), 'XYZ');
    await userEvent.click(screen.getByRole('button', { name: /Voice Features/ }));
    await screen.findByTestId('admin-configuration-unavailable');
    await userEvent.click(screen.getByRole('button', { name: /Resources/ }));
    await waitForResources();

    // Carrying them would post another section's keys, which the server refuses
    // as unknown — an accurate refusal for a request nobody meant to make.
    expect(screen.getByRole('textbox', { name: 'Documentation Card Title' })).toHaveValue('Handbook');
    expect(screen.queryByRole('button', { name: /^Save/ })).toBeNull();
  });

  it('restores the server value on Discard', async () => {
    renderAdminRoute(<AdminConfiguration />);
    await waitForResources();

    await userEvent.clear(screen.getByRole('textbox', { name: 'Documentation Card Title' }));
    await userEvent.type(screen.getByRole('textbox', { name: 'Documentation Card Title' }), 'Draft');
    await userEvent.click(screen.getByRole('button', { name: /^Discard/ }));

    expect(screen.getByRole('textbox', { name: 'Documentation Card Title' })).toHaveValue('Handbook');
    expect(writes()).toHaveLength(0);
  });
});

describe('AdminConfiguration — the links editor', () => {
  it('shows the stored links and warns on a scheme the server will refuse', async () => {
    renderAdminRoute(<AdminConfiguration />);
    await waitForResources();

    const url = screen.getByRole('textbox', { name: 'URL' });
    expect(url).toHaveValue('https://docs.example.com/start');

    await userEvent.clear(url);
    await userEvent.type(url, 'javascript:alert(1)');
    // The client warning is a courtesy; the server refuses it regardless (see
    // J34c). It is asserted because a page that accepted it silently would send
    // the operator round a save round-trip to find out.
    expect(await screen.findByText(/Only http:\/\/ and https:\/\/ links/)).toBeInTheDocument();
  });
});

describe('link helpers', () => {
  it('accepts http and https and nothing else', () => {
    expect(linkUrlError('https://example.com')).toBeUndefined();
    expect(linkUrlError('http://wiki.internal.corp')).toBeUndefined();
    // The scheme is compared case-INSENSITIVELY, and that cuts both ways: a
    // pasted `HTTPS://` must not be flagged, and `JAVASCRIPT:` must still be.
    expect(linkUrlError('HTTPS://example.com')).toBeUndefined();
    expect(linkUrlError('  https://example.com  ')).toBeUndefined();
    expect(linkUrlError('')).toBeUndefined();
    expect(linkUrlError('javascript:alert(1)')).toBeDefined();
    expect(linkUrlError('JAVASCRIPT:alert(1)')).toBeDefined();
    expect(linkUrlError('data:text/html,<script>')).toBeDefined();
    expect(linkUrlError('file:///etc/passwd')).toBeDefined();
  });

  it('treats a schemeless value as incomplete rather than valid', () => {
    expect(linkUrlError('docs.example.com')).toBeDefined();
  });

  it('drops only entirely blank rows', () => {
    expect(
      withoutBlankLinks([
        { title: '', url: '' },
        { title: 'Title only', url: '' },
        { title: '', url: 'https://example.com' },
      ]),
    ).toEqual([
      { title: 'Title only', url: '' },
      { title: '', url: 'https://example.com' },
    ]);
  });

  it('reads anything the store might hold without throwing', () => {
    expect(toConfigLinks(undefined)).toEqual([]);
    expect(toConfigLinks('nope')).toEqual([]);
    expect(toConfigLinks([null, { title: 1, url: 2 }, { title: 'a', url: 'b' }])).toEqual([
      { title: '', url: '' },
      { title: '', url: '' },
      { title: 'a', url: 'b' },
    ]);
  });
});

describe('field widgets', () => {
  it('routes a *_links field to the links editor whatever its declared type', () => {
    expect(widgetFor({ key: 'resources_x_links', type: 'array', title: 'L' })).toBe('links');
  });

  it('routes an enum string to a select and a textarea format to multiline', () => {
    expect(widgetFor({ key: 'k', type: 'string', title: 'T', enum: ['a', 'b'] })).toBe('select');
    // A list of GUIDs (the scoped projects of a governance entry) is an editable list whose rows are checked as GUIDs.
    expect(widgetFor({ key: 'scope_project_ids', type: 'array', items: { type: 'string', format: 'guid' }, title: 'T' })).toBe('list');
    expect(listItemTypeFor({ key: 'scope_project_ids', type: 'array', items: { type: 'string', format: 'guid' }, title: 'T' })).toBe('guid');
    expect(widgetFor({ key: 'k', type: 'string', title: 'T', format: 'textarea' })).toBe('multiline');
    expect(widgetFor({ key: 'k', type: 'string', title: 'T' })).toBe('text');
  });

  it('has NO widget for a shape it cannot edit honestly', () => {
    // The reference falls back to a raw JSON editor here, so a field whose
    // editor was never written still looks editable.
    expect(widgetFor({ key: 'blocked_tools', type: 'object', title: 'T' })).toBe('none');
    expect(widgetFor({ key: 'form_users', type: 'array', title: 'T' })).toBe('none');
  });

  it('A1 (ELITEA-0016): routes BOTH publish-guardrail whitelist fields to the project picker, matched on suffix like `_links` is', () => {
    expect(
      widgetFor({ key: 'publish_whitelist_project_ids', type: 'array', items: { type: 'string', format: 'guid' }, title: 'T' }),
    ).toBe('projectList');
    expect(
      widgetFor({ key: 'skill_publish_whitelist_project_ids', type: 'array', items: { type: 'string', format: 'guid' }, title: 'T' }),
    ).toBe('projectList');
    expect(
      widgetFor({ key: 'trusted_skill_publisher_project_ids', type: 'array', items: { type: 'string', format: 'guid' }, title: 'T' }),
    ).toBe('projectList');
    // A field that merely CONTAINS the phrase, or an unrelated list, is unaffected.
    expect(widgetFor({ key: 'agent_categories', type: 'array', items: { type: 'string' }, title: 'T' })).toBe('list');
  });

  it('honours visible_when, including the all-of array form', () => {
    const field = { key: 'k', type: 'string', title: 'T' };
    expect(isFieldVisible(field, {})).toBe(true);
    expect(isFieldVisible({ ...field, visible_when: { field: 'a', value: true } }, { a: true })).toBe(true);
    expect(isFieldVisible({ ...field, visible_when: { field: 'a', value: true } }, { a: false })).toBe(false);
    expect(
      isFieldVisible(
        { ...field, visible_when: [{ field: 'a', value: true }, { field: 'b', value: 'x' }] },
        { a: true, b: 'x' },
      ),
    ).toBe(true);
    expect(
      isFieldVisible(
        { ...field, visible_when: [{ field: 'a', value: true }, { field: 'b', value: 'x' }] },
        { a: true, b: 'y' },
      ),
    ).toBe(false);
  });
});

// Read-only mode (R3.4b, issue 2613): at the read level of `configuration`
// the generic form and its Save are disabled; the section list still opens
// sections.
describe('AdminConfiguration — view only', () => {
  it('disables the form and Save at the read level', async () => {
    serveConsoleLevel('read', 'configuration');
    renderAdminRoute(<AdminConfiguration />);
    await waitForResources();
    await findViewOnlyNotice();
    await waitFor(() =>
      expect(screen.getByRole('textbox', { name: 'Documentation Card Title' })).toBeDisabled(),
    );
    expect(screen.queryByRole('button', { name: /^Save/ })).toBeNull();
    expect(enabledWriteControls()).toEqual([]);
    expect(writes()).toEqual([]);
  });
});

/*
 * R3.7 (issue 2538): the sections the server lists, grouped under their
 * console area, each at its own level, and a search over titles and field
 * labels.
 */

const AREA_SECTIONS = [
  {
    id: 'guardrails',
    title: 'Guardrails',
    access: { area: 'models_spend' },
    level: 'read',
    fields: [{ key: 'blocked_toolkits', type: 'array', title: 'Blocked Toolkits' }],
  },
  {
    id: 'resources',
    title: 'Resources',
    access: { area: 'platform' },
    level: 'write',
    fields: [{ key: 'resources_documentation_title', type: 'string', title: 'Documentation Card Title' }],
  },
  {
    id: 'delegation',
    title: 'Delegation',
    access: { area: 'agents_governance' },
    level: 'write',
    fields: [{ key: 'delegation_mode', type: 'string', title: 'Enforcement mode' }],
  },
  { id: 'future', title: 'Future section', access: { area: 'not_an_area' }, level: 'write', fields: [] },
];

function serveSections(sections: readonly Record<string, unknown>[]): void {
  server.use(http.get('*/console/plugin_config_schemas/console', () => HttpResponse.json({ sections })));
}

function sectionNav(): HTMLElement {
  return screen.getByRole('navigation', { name: 'Configuration sections' });
}

describe('AdminConfiguration — the list of names (#4788)', () => {
  it('lists only the sections that stay on Configuration, as one plain list with no groups', async () => {
    serveSections([
      ...AREA_SECTIONS,
      { id: 'maintenance', title: 'Maintenance', access: { area: 'platform' }, level: 'write', fields: [] },
    ]);
    renderAdminRoute(<AdminConfiguration />);
    await screen.findByRole('button', { name: /Maintenance/ });
    // Guardrails and Delegation are Agent rules, so they are not listed here.
    expect(within(sectionNav()).getAllByRole('button').map((row) => row.textContent)).toEqual([
      'Resources',
      'Future section',
      'Maintenance',
    ]);
    expect(screen.queryByRole('heading', { name: 'Models and spend' })).not.toBeInTheDocument();
    expect(screen.queryByTestId('admin-configuration-search')).not.toBeInTheDocument();
  });

  it('has no row that opens another page, and no line that links to one', async () => {
    serveSections([
      { id: 'email', title: 'E-mail', access: { area: 'platform' }, level: 'write', managed_surface: 'email', fields: [] },
      { id: 'branding', title: 'Branding', access: { area: 'platform' }, level: 'write', fields: [] },
      { id: 'auth', title: 'Authentication', access: { area: 'people_access' }, level: 'write', managed_surface: 'identity_providers', fields: [] },
      { id: 'break_glass', title: 'Break-glass', access: { area: 'security' }, level: 'write', fields: [] },
      AREA_SECTIONS[1]!,
    ]);
    renderAdminRoute(<AdminConfiguration />);
    await waitForResources();
    expect(within(sectionNav()).getAllByRole('button')).toHaveLength(1);
    expect(screen.queryAllByRole('link')).toHaveLength(0);
    expect(screen.queryByTestId('admin-configuration-agent-rules-note')).not.toBeInTheDocument();
  });

  it('gives a section at read no enabled save, on a page the caller may write', async () => {
    serveConsoleLevel('write', 'configuration');
    serveSections([
      {
        ...AREA_SECTIONS[1],
        level: 'read',
        fields: [
          { key: 'resources_documentation_title', type: 'string', title: 'Documentation Card Title', default: 'Documentation' },
        ],
      },
    ]);
    renderAdminRoute(<AdminConfiguration />);
    await waitForResources();
    expect(await screen.findByTestId('admin-configuration-section-view-only')).toBeInTheDocument();
    await waitFor(() => expect(screen.getByRole('textbox', { name: 'Documentation Card Title' })).toBeDisabled());
    expect(screen.queryByRole('button', { name: /^Save/ })).toBeNull();
    expect(screen.queryByTestId('admin-view-only')).not.toBeInTheDocument();
    expect(writes()).toEqual([]);
  });

  it('keeps the save of a section at write', async () => {
    serveConsoleLevel('write', 'configuration');
    serveSections([{ ...AREA_SECTIONS[1], fields: SECTIONS[1]!.fields }]);
    renderAdminRoute(<AdminConfiguration />);
    await waitForResources();
    await userEvent.type(screen.getByRole('textbox', { name: 'Documentation Card Title' }), ' v2');
    expect(screen.getByRole('button', { name: /^Save/ })).toBeEnabled();
    expect(screen.queryByTestId('admin-configuration-section-view-only')).not.toBeInTheDocument();
  });
});

/*
 * Turning maintenance mode on is a dangerous action (ADR-0059 R3.8b, issue
 * 2614). The server cannot tell it from another save of the section by the
 * request alone, so every save of the section asks for a reason in the one
 * dialog and sends it; another section's save does not ask.
 */
describe('AdminConfiguration — turning maintenance on', () => {
  const MAINTENANCE = {
    id: 'maintenance',
    title: 'Maintenance',
    access: { area: 'platform' },
    level: 'write',
    fields: [
      { key: 'maintenance_enabled', type: 'boolean', title: 'Maintenance Mode' },
      { key: 'maintenance_title', type: 'string', title: 'Splash Title' },
    ],
  };

  beforeEach(() => {
    serveConsoleLevel('write', 'configuration');
    serveSections([MAINTENANCE]);
    server.use(
      http.get('*/console/plugin_config_values/console/maintenance', () =>
        HttpResponse.json({ values: { maintenance_enabled: false, maintenance_title: 'Back soon' } }),
      ),
    );
  });

  it('asks for a reason and sends it with the save', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminConfiguration />);
    const toggle = await screen.findByLabelText('Maintenance Mode');
    await waitFor(() => expect(toggle).toBeEnabled());
    await user.click(toggle);
    await user.click(screen.getByRole('button', { name: /^Save/ }));
    expect(writes()).toEqual([]);
    await confirmDangerousAction(user, 'maintenance', { code: 'maintenance', text: 'upgrade window' });
    await waitFor(() => expect(writes()).toHaveLength(1));
    expect(writes()[0]!.body).toEqual({
      values: { maintenance_enabled: true },
      reason_code: 'maintenance',
      reason: 'upgrade window',
    });
  });

  it('saves the text of the section, or turns the mode off, at once with no reason', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminConfiguration />);
    const title = await screen.findByRole('textbox', { name: 'Splash Title' });
    await waitFor(() => expect(title).toBeEnabled());
    await user.type(title, '!');
    await user.click(screen.getByRole('button', { name: /^Save/ }));
    await waitFor(() => expect(writes()).toHaveLength(1));
    expect(screen.queryByTestId('admin-dangerous-dialog')).not.toBeInTheDocument();
    expect(writes()[0]!.body).toEqual({ values: { maintenance_title: 'Back soon!' } });
  });

  it('saves another section at once, with no reason', async () => {
    const user = userEvent.setup();
    serveSections([{ ...AREA_SECTIONS[1], fields: SECTIONS[1]!.fields }]);
    renderAdminRoute(<AdminConfiguration />);
    await waitForResources();
    await user.type(screen.getByRole('textbox', { name: 'Documentation Card Title' }), '!');
    await user.click(screen.getByRole('button', { name: /^Save/ }));
    await waitFor(() => expect(writes()).toHaveLength(1));
    expect(screen.queryByTestId('admin-dangerous-dialog')).not.toBeInTheDocument();
    expect(writes()[0]!.body).not.toHaveProperty('reason_code');
  });
});

/*
 * Saving the Agentic Administration section asks for a reason only when the
 * save widens it (ADR-0064 section 9, ADR-0059 decision 6): a switch turned
 * on or a limit raised. The form knows the stored and the edited value, so a
 * save that only narrows goes at once with no reason.
 */
describe('AdminConfiguration — widening agentic administration', () => {
  const AGENTIC = {
    id: 'agentic_administration',
    title: 'Agentic Administration',
    access: { area: 'platform' },
    level: 'write',
    fields: [
      { key: 'enabled', type: 'boolean', title: 'Enable agentic administration' },
      { key: 'writes_enabled', type: 'boolean', title: 'Allow plans (writes)' },
      { key: 'rate_limit_reads_per_hour', type: 'integer', title: 'Reads per hour', minimum: 1, maximum: 2400 },
    ],
  };

  beforeEach(() => {
    serveConsoleLevel('write', 'configuration');
    serveSections([AGENTIC]);
    server.use(
      http.get('*/console/plugin_config_values/console/agentic_administration', () =>
        HttpResponse.json({
          values: { enabled: true, writes_enabled: false, rate_limit_reads_per_hour: 600 },
        }),
      ),
    );
  });

  it('asks for a reason and sends it when a switch is turned on', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminConfiguration />);
    const toggle = await screen.findByLabelText('Allow plans (writes)');
    await waitFor(() => expect(toggle).toBeEnabled());
    await user.click(toggle);
    await user.click(screen.getByRole('button', { name: /^Save/ }));
    expect(writes()).toEqual([]);
    await confirmDangerousAction(user, 'agentic_administration', { code: 'request', text: 'pilot' });
    await waitFor(() => expect(writes()).toHaveLength(1));
    expect(writes()[0]!.body).toEqual({
      values: { writes_enabled: true },
      reason_code: 'request',
      reason: 'pilot',
    });
  });

  it('asks for a reason when a limit is raised, and not when it is lowered', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminConfiguration />);
    const reads = await screen.findByRole('spinbutton', { name: 'Reads per hour' });
    await waitFor(() => expect(reads).toBeEnabled());
    await user.clear(reads);
    await user.type(reads, '900');
    await user.click(screen.getByRole('button', { name: /^Save/ }));
    expect(await screen.findByRole('heading', { name: 'Widen agentic administration' })).toBeInTheDocument();
    expect(writes()).toEqual([]);
  });

  it('saves a narrowing change at once, with no reason', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminConfiguration />);
    const toggle = await screen.findByLabelText('Enable agentic administration');
    await waitFor(() => expect(toggle).toBeEnabled());
    await user.click(toggle);
    await user.click(screen.getByRole('button', { name: /^Save/ }));
    await waitFor(() => expect(writes()).toHaveLength(1));
    expect(screen.queryByTestId('admin-dangerous-dialog')).not.toBeInTheDocument();
    expect(writes()[0]!.body).toEqual({ values: { enabled: false } });
  });

  it('saves a lowered limit at once, with no reason', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminConfiguration />);
    const reads = await screen.findByRole('spinbutton', { name: 'Reads per hour' });
    await waitFor(() => expect(reads).toBeEnabled());
    await user.clear(reads);
    await user.type(reads, '100');
    await user.click(screen.getByRole('button', { name: /^Save/ }));
    await waitFor(() => expect(writes()).toHaveLength(1));
    expect(writes()[0]!.body).not.toHaveProperty('reason_code');
  });
});

/*
 * Saving the Coding clients section asks for a reason only when the save
 * widens it (ADR-0064 amendment 2, ADR-0059 decision 6): an endpoint switched
 * on, the issuer changed, a lifetime or the consent window raised. A save that
 * only narrows goes at once with no reason, and the reason is sent under the
 * section's own action.
 */
describe('AdminConfiguration — widening coding clients', () => {
  const CODING = {
    id: 'coding_clients',
    title: 'Coding clients',
    access: { area: 'platform' },
    level: 'write',
    fields: [
      { key: 'project_mcp_enabled', type: 'boolean', title: 'Project MCP server sign-in' },
      { key: 'llm_enabled', type: 'boolean', title: 'Model endpoint sign-in' },
      { key: 'dynamic_registration', type: 'boolean', title: 'Dynamic client registration' },
      { key: 'llm_session_days', type: 'integer', title: 'Model endpoint sign-in lifetime', minimum: 1, maximum: 90 },
    ],
  };

  beforeEach(() => {
    serveConsoleLevel('write', 'configuration');
    serveSections([CODING]);
    server.use(
      http.get('*/console/plugin_config_values/console/coding_clients', () =>
        HttpResponse.json({
          values: { project_mcp_enabled: false, llm_enabled: true, dynamic_registration: false, llm_session_days: 30 },
        }),
      ),
    );
  });

  it('asks for a reason and sends it when an endpoint is switched on', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminConfiguration />);
    const toggle = await screen.findByLabelText('Project MCP server sign-in');
    await waitFor(() => expect(toggle).toBeEnabled());
    await user.click(toggle);
    await user.click(screen.getByRole('button', { name: /^Save/ }));
    expect(writes()).toEqual([]);
    expect(await screen.findByRole('heading', { name: 'Widen coding clients' })).toBeInTheDocument();
    await confirmDangerousAction(user, 'coding_clients', { code: 'request', text: 'pilot' });
    await waitFor(() => expect(writes()).toHaveLength(1));
    expect(writes()[0]!.body).toEqual({
      values: { project_mcp_enabled: true },
      reason_code: 'request',
      reason: 'pilot',
    });
  });

  it('asks for a reason when a lifetime is raised', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminConfiguration />);
    const days = await screen.findByRole('spinbutton', { name: 'Model endpoint sign-in lifetime' });
    await waitFor(() => expect(days).toBeEnabled());
    await user.clear(days);
    await user.type(days, '60');
    await user.click(screen.getByRole('button', { name: /^Save/ }));
    expect(await screen.findByRole('heading', { name: 'Widen coding clients' })).toBeInTheDocument();
    expect(writes()).toEqual([]);
  });

  it('saves switching an endpoint off at once, with no reason', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminConfiguration />);
    const toggle = await screen.findByLabelText('Model endpoint sign-in');
    await waitFor(() => expect(toggle).toBeEnabled());
    await user.click(toggle);
    await user.click(screen.getByRole('button', { name: /^Save/ }));
    await waitFor(() => expect(writes()).toHaveLength(1));
    expect(screen.queryByTestId('admin-dangerous-dialog')).not.toBeInTheDocument();
    expect(writes()[0]!.body).toEqual({ values: { llm_enabled: false } });
  });

  it('saves a lowered lifetime at once, with no reason', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminConfiguration />);
    const days = await screen.findByRole('spinbutton', { name: 'Model endpoint sign-in lifetime' });
    await waitFor(() => expect(days).toBeEnabled());
    await user.clear(days);
    await user.type(days, '7');
    await user.click(screen.getByRole('button', { name: /^Save/ }));
    await waitFor(() => expect(writes()).toHaveLength(1));
    expect(writes()[0]!.body).not.toHaveProperty('reason_code');
  });
});

/*
 * Saving the Project backups section asks for a reason only when a switch goes
 * on (issue 3920): "may contain passwords and keys" and "may contain the chats
 * of other members" both start off. Turning one off, or saving with both off,
 * needs none. The reason is sent under the section's own action.
 */
describe('AdminConfiguration — widening project backups', () => {
  const BACKUPS = {
    id: 'project_backups',
    title: 'Project backups',
    access: { area: 'platform' },
    level: 'write',
    fields: [
      { key: 'allow_secrets', type: 'boolean', title: 'Project backups may contain passwords and keys' },
      { key: 'allow_chats_of_others', type: 'boolean', title: 'Project backups may contain the chats of other members' },
    ],
  };

  beforeEach(() => {
    serveConsoleLevel('write', 'configuration');
    serveSections([BACKUPS]);
    server.use(
      http.get('*/console/plugin_config_values/console/project_backups', () =>
        HttpResponse.json({ values: { allow_secrets: false, allow_chats_of_others: true } }),
      ),
    );
  });

  it('asks for a reason and sends it when a switch is turned on', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminConfigurationOf homes={['access']} />);
    const toggle = await screen.findByLabelText('Project backups may contain passwords and keys');
    await waitFor(() => expect(toggle).toBeEnabled());
    await user.click(toggle);
    await user.click(screen.getByRole('button', { name: /^Save/ }));
    expect(writes()).toEqual([]);
    expect(await screen.findByRole('heading', { name: 'Widen project backups' })).toBeInTheDocument();
    await confirmDangerousAction(user, 'project_backups', { code: 'request', text: 'audit export' });
    await waitFor(() => expect(writes()).toHaveLength(1));
    expect(writes()[0]!.body).toEqual({ values: { allow_secrets: true }, reason_code: 'request', reason: 'audit export' });
  });

  it('saves turning a switch off at once, with no reason', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminConfigurationOf homes={['access']} />);
    const toggle = await screen.findByLabelText('Project backups may contain the chats of other members');
    await waitFor(() => expect(toggle).toBeEnabled());
    await user.click(toggle);
    await user.click(screen.getByRole('button', { name: /^Save/ }));
    await waitFor(() => expect(writes()).toHaveLength(1));
    expect(screen.queryByTestId('admin-dangerous-dialog')).not.toBeInTheDocument();
    expect(writes()[0]!.body).toEqual({ values: { allow_chats_of_others: false } });
  });
});
