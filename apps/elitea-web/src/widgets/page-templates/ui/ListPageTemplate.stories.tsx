import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import IconButton from '@mui/material/IconButton';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, waitFor, within } from 'storybook/test';

import { BaseBtn } from '@/shared/ui/BaseBtn';
import { EmptyState } from '@/shared/ui/empty-state';
import { EntityCardList, entityTypeIcon, type EntityListItem } from '@/shared/ui/EntityCardList';
import { RailTagsPanelView } from '@/shared/ui/EntityRail';
import { DeleteIcon } from '@/shared/ui/icons/delete-icon';
import { PlusIcon } from '@/shared/ui/icons/plus-icon';
import { ListRow, ListRows } from '@/shared/ui/list-row';
import { usePageCrumbs } from '@/shared/ui/page-chrome';
import { SidePanelTab } from '@/shared/ui/side-panel';
import { STORY_VARIANTS, expectVariant } from '@/test/storyVariants';
import { StoryShell, type StoryShellProps } from '@/test/StoryShell';
import { EntityListSidebar } from '@/widgets/page-header';

import { ListPageTemplate, type ListPageTemplateProps } from '..';

/*
 * The data is props: no mocked server. The visible copy is the one of today's
 * pages (`src/shared/i18n/en.json`): the credentials list with its toolbar
 * (`pages/credentials/CredentialsList.tsx`), the archived chats, which are
 * rows (`pages/chat-archived/ArchivedChatsPage.tsx`), and the agents, whose
 * controls are in the side panel (`pages/agents/AgentsWorkshop.tsx`).
 */
const noop = (): void => undefined;

function credential(id: string, name: string, type: string): EntityListItem {
  return { id, name, icon: entityTypeIcon('credential'), tags: [{ id: type, name: type }], onClick: noop };
}

const CREDENTIALS: readonly EntityListItem[] = [
  credential('00000001-0000-4000-8001-000000000000', 'Release notes storage', 'S3'),
  credential('00000002-0000-4000-8001-000000000000', 'Support mailbox', 'Email'),
  credential('00000003-0000-4000-8001-000000000000', 'Design system repository', 'GitHub'),
  credential('00000004-0000-4000-8001-000000000000', 'Delivery board', 'Jira'),
  credential('00000005-0000-4000-8001-000000000000', 'Team handbook', 'Confluence'),
];

/** More cards than the page is high. */
const MANY = Array.from({ length: 60 }, (_, index) => credential(String(index), `Credential ${index + 1}`, 'S3'));

const AGENTS: readonly EntityListItem[] = [
  { id: '00000001-0000-4000-8001-000000000000', name: 'Release notes writer', icon: entityTypeIcon('agent'), authors: [{ name: 'Aisha Rahman' }], badge: 'Published', onClick: noop },
  { id: '00000002-0000-4000-8001-000000000000', name: 'Interview summary', icon: entityTypeIcon('agent'), authors: [{ name: 'Mei Lin' }], badge: 'Draft', onClick: noop },
  { id: '00000003-0000-4000-8001-000000000000', name: 'Contract reviewer', icon: entityTypeIcon('agent'), authors: [{ name: 'Tomás Herrera' }], badge: 'Published', onClick: noop },
];

const CHATS = [
  { id: '00000001-0000-4000-8001-000000000000', name: 'Quarterly report outline', archived: 'Archived by Aisha Rahman · 3 hours ago' },
  { id: '00000002-0000-4000-8001-000000000000', name: 'Onboarding questions', archived: 'Archived by Mei Lin · 2 days ago' },
  { id: '00000003-0000-4000-8001-000000000000', name: 'Supplier comparison', archived: 'Archived by Tomás Herrera · 5 days ago' },
] as const;

const TYPES = CREDENTIALS.map((item) => ({ id: item.id, name: `${item.tags?.[0]?.name ?? ''} (1)` }));

/** The Filters tab of the credentials list (`CredentialsTypesPanel.tsx`): the toolbar's button opens it. */
const typesPanel = (
  <SidePanelTab id="filters" title="Filters" subject="Credentials">
    <Box sx={{ padding: 2 }}>
      <RailTagsPanelView
        title="Types"
        emptyText="No types to display."
        tags={TYPES}
        selectedTags={[]}
        onToggleTag={noop}
        onClearTags={noop}
        isLoading={false}
        isError={false}
      />
    </Box>
  </SidePanelTab>
);

const credentialsPage = {
  toolbar: {
    summary: '5 credentials',
    search: { placeholder: 'Search credentials' },
    filters: { activeCount: 0 },
    primaryAction: { label: 'New credential', onClick: noop },
  },
  sidePanel: typesPanel,
} satisfies Partial<ListPageTemplateProps>;

/** The count is not known while the list loads or after it failed; an empty line keeps the search on the right. */
const noCount = { ...credentialsPage, toolbar: { ...credentialsPage.toolbar, summary: '' } };

/** The archived chats name themselves after the section, and pad their rows up to a readable width. */
function ChatRows(): ReactNode {
  usePageCrumbs([{ label: 'Archived' }]);
  return (
    <Box sx={{ padding: 3, maxWidth: '48rem' }}>
      <ListRows aria-label="Archived chats">
        {CHATS.map((chat) => (
          <ListRow
            key={chat.id}
            primary={chat.name}
            secondary={chat.archived}
            onClick={noop}
            actions={
              <IconButton size="small" aria-label={`Delete ${chat.name}`}>
                <DeleteIcon width={16} height={16} />
              </IconButton>
            }
          />
        ))}
      </ListRows>
    </Box>
  );
}

const agentsSidebar = (
  <EntityListSidebar
    subject="Agents"
    testIdPrefix="agent"
    pageKey="agents"
    searchPlaceholder="Search agents"
    newAction={{ label: 'New agent', onClick: noop }}
    secondaryActions={<BaseBtn variant="secondary">Import</BaseBtn>}
    facets={[
      {
        param: 'statuses',
        array: true,
        label: 'Status',
        chipLabel: 'Status',
        options: [
          { value: 'published', label: 'Published', count: 2 },
          { value: 'draft', label: 'Draft', count: 1 },
        ],
      },
    ]}
    sortFields={{
      items: [
        { value: 'createdAt', label: 'Created' },
        { value: 'name', label: 'Name' },
      ],
      defaultField: 'createdAt',
    }}
  />
);

interface PageState {
  readonly page: ListPageTemplateProps;
  readonly shell: Omit<StoryShellProps, 'children'>;
  readonly heading: string;
}

const CREDENTIALS_SHELL = { shell: { path: '/credentials/all' }, heading: 'Credentials' } as const;

/** What the page gives each zone, per state. */
const STATES = {
  data: { ...CREDENTIALS_SHELL, page: { ...credentialsPage, children: <EntityCardList items={CREDENTIALS} view="cards" /> } },
  rows: {
    shell: { path: '/chat/archived' },
    heading: 'Archived',
    page: {
      toolbar: { summary: '3 archived chats', search: { placeholder: 'Filter archived chats…' } },
      children: <ChatRows />,
    },
  },
  controlsInPanel: {
    shell: { path: '/agents/all', sidePanelOpen: true },
    heading: 'Agents',
    page: { sidePanel: agentsSidebar, children: <EntityCardList items={AGENTS} view="cards" /> },
  },
  long: { ...CREDENTIALS_SHELL, page: { ...noCount, children: <EntityCardList items={MANY} view="cards" /> } },
  loading: { ...CREDENTIALS_SHELL, page: { ...noCount, children: <EntityCardList items={[]} isLoading /> } },
  empty: {
    ...CREDENTIALS_SHELL,
    page: {
      ...credentialsPage,
      toolbar: { ...credentialsPage.toolbar, summary: '0 credentials' },
      children: (
        <EmptyState
          size="page"
          art="credentials"
          title="No credentials yet"
          description="Create your first credential to get started. Credentials hold the provider keys your agents, toolkits and models authenticate with."
          actions={
            <BaseBtn variant="special" startIcon={<PlusIcon />}>
              New credential
            </BaseBtn>
          }
        />
      ),
    },
  },
  error: {
    ...CREDENTIALS_SHELL,
    page: { ...noCount, children: <EntityCardList items={[]} isError errorMessage="The credentials could not be loaded." /> },
  },
  noAccess: {
    ...CREDENTIALS_SHELL,
    page: {
      children: (
        <EntityCardList items={[]} isError errorMessage="You do not have permission to read the credentials of this project." />
      ),
    },
  },
} satisfies Record<string, PageState>;

type StateName = keyof typeof STATES;
type VariantName = keyof typeof STORY_VARIANTS;

/** The toolbar's controls are on one row, and the button is the last of them, at the toolbar's end. */
async function expectToolbarRow(canvasElement: HTMLElement): Promise<void> {
  const canvas = within(canvasElement);
  const row = canvas.getByTestId('page-toolbar').getBoundingClientRect();
  const add = canvas.getByRole('button', { name: 'New credential' }).getBoundingClientRect();
  const middle = (add.top + add.bottom) / 2;
  const rtl = getComputedStyle(canvasElement).direction === 'rtl';
  for (const control of [
    canvas.getByRole('textbox', { name: 'Search credentials' }),
    canvas.getByRole('button', { name: 'Filters' }),
  ]) {
    const box = control.getBoundingClientRect();
    // Two pixels of tolerance: the controls have different heights.
    await expect(Math.abs((box.top + box.bottom) / 2 - middle)).toBeLessThanOrEqual(2);
    if (rtl) await expect(box.left).toBeGreaterThanOrEqual(add.right);
    else await expect(box.right).toBeLessThanOrEqual(add.left);
  }
  // The toolbar's own space at its end is 1.5rem.
  await expect(rtl ? add.left - row.left : row.right - add.right).toBeLessThanOrEqual(25);
}

/** What each state shows, so a story fails when its zone is lost. */
const SHOWN: Record<StateName, (canvasElement: HTMLElement) => Promise<void>> = {
  data: async (canvasElement) => {
    const canvas = within(canvasElement);
    await expect(canvas.getAllByTestId('entity-card')).toHaveLength(CREDENTIALS.length);
    await expect(canvas.getByText('5 credentials')).toBeInTheDocument();
    await expectToolbarRow(canvasElement);
    // The page offers its Filters tab, so the shell shows the button that opens the panel.
    await expect(canvas.getByRole('button', { name: 'Show side panel' })).toBeInTheDocument();
  },
  rows: async (canvasElement) => {
    const canvas = within(canvasElement);
    await expect(within(canvas.getByRole('list', { name: 'Archived chats' })).getAllByRole('listitem')).toHaveLength(3);
    await expect(canvas.getByRole('button', { name: 'Delete Supplier comparison' })).toBeInTheDocument();
  },
  controlsInPanel: async (canvasElement) => {
    const canvas = within(canvasElement);
    const panel = within(await canvas.findByRole('complementary', { name: 'Side panel' }));
    await expect(panel.getByRole('textbox', { name: 'Search agents' })).toBeInTheDocument();
    await expect(panel.getByRole('button', { name: 'New agent' })).toBeInTheDocument();
    await expect(canvas.queryByTestId('page-toolbar')).toBeNull();
    await waitFor(() => expect(canvas.queryByTestId('agent-summary-bar')).toBeNull());
  },
  long: async (canvasElement) => {
    const canvas = within(canvasElement);
    const last = canvas.getByRole('button', { name: 'Credential 60' });
    await expect(last.getBoundingClientRect().top).toBeGreaterThan(window.innerHeight);
    last.scrollIntoView({ block: 'end' });
    // A pixel of tolerance: the scroll position is rounded.
    await expect(last.getBoundingClientRect().bottom).toBeLessThanOrEqual(window.innerHeight + 1);
    // The body scrolled under the toolbar: the toolbar is still under the shell's title row.
    const titleRow = canvas.getByTestId('shell-top-bar').getBoundingClientRect();
    await expect(canvas.getByTestId('page-toolbar').getBoundingClientRect().top).toBe(titleRow.bottom);
  },
  loading: async (canvasElement) => {
    const canvas = within(canvasElement);
    await expect(canvas.getAllByTestId('entity-card-skeleton').length).toBeGreaterThan(0);
    await expectToolbarRow(canvasElement);
  },
  empty: async (canvasElement) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByText('No credentials yet')).toBeInTheDocument();
    await expect(canvas.getAllByRole('button', { name: 'New credential' })).toHaveLength(2);
  },
  error: async (canvasElement) => {
    await expect(within(canvasElement).getByRole('alert')).toHaveTextContent('The credentials could not be loaded.');
    await expectToolbarRow(canvasElement);
  },
  noAccess: async (canvasElement) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByRole('alert')).toHaveTextContent('You do not have permission');
    await expect(canvas.queryByTestId('page-toolbar')).toBeNull();
  },
};

const meta = {
  title: 'widgets/page-templates/ListPageTemplate',
  component: ListPageTemplate,
  parameters: { a11y: { test: 'error' }, layout: 'fullscreen' },
} satisfies Meta<typeof ListPageTemplate>;

export default meta;
type Story = StoryObj<typeof meta>;

function story(state: StateName, variant: VariantName): Story {
  const { page, shell, heading }: PageState = STATES[state];
  return {
    args: page,
    decorators: [
      (Page) => (
        <StoryShell {...shell}>
          <Page />
        </StoryShell>
      ),
    ],
    globals: { ...STORY_VARIANTS[variant] },
    play: async ({ canvasElement }) => {
      const canvas = within(canvasElement);
      // The shell names the page; the template draws no heading of its own.
      await expect(await canvas.findByRole('heading', { level: 1 })).toHaveTextContent(new RegExp(`^${heading}$`));
      await SHOWN[state](canvasElement);
      await expectVariant(canvasElement, STORY_VARIANTS[variant]);
    },
  };
}

export const DataDark = story('data', 'dark');
export const DataLight = story('data', 'light');
export const DataForeignBrand = story('data', 'foreign');
export const DataRightToLeft = story('data', 'rtl');
export const DataCompact = story('data', 'compact');

export const RowsDark = story('rows', 'dark');
export const RowsLight = story('rows', 'light');
export const RowsForeignBrand = story('rows', 'foreign');
export const RowsRightToLeft = story('rows', 'rtl');
export const RowsCompact = story('rows', 'compact');

export const ControlsInPanelDark = story('controlsInPanel', 'dark');
export const ControlsInPanelLight = story('controlsInPanel', 'light');
export const ControlsInPanelForeignBrand = story('controlsInPanel', 'foreign');
export const ControlsInPanelRightToLeft = story('controlsInPanel', 'rtl');
export const ControlsInPanelCompact = story('controlsInPanel', 'compact');

export const LoadingDark = story('loading', 'dark');
export const LoadingLight = story('loading', 'light');
export const LoadingForeignBrand = story('loading', 'foreign');
export const LoadingRightToLeft = story('loading', 'rtl');
export const LoadingCompact = story('loading', 'compact');

export const EmptyDark = story('empty', 'dark');
export const EmptyLight = story('empty', 'light');
export const EmptyForeignBrand = story('empty', 'foreign');
export const EmptyRightToLeft = story('empty', 'rtl');
export const EmptyCompact = story('empty', 'compact');

export const ErrorDark = story('error', 'dark');
export const ErrorLight = story('error', 'light');
export const ErrorForeignBrand = story('error', 'foreign');
export const ErrorRightToLeft = story('error', 'rtl');
export const ErrorCompact = story('error', 'compact');

export const NoAccessDark = story('noAccess', 'dark');
export const NoAccessLight = story('noAccess', 'light');
export const NoAccessForeignBrand = story('noAccess', 'foreign');
export const NoAccessRightToLeft = story('noAccess', 'rtl');
export const NoAccessCompact = story('noAccess', 'compact');

export const LongDark = story('long', 'dark');
