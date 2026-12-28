import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import IconButton from '@mui/material/IconButton';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, within } from 'storybook/test';

import { BaseBtn } from '@/shared/ui/BaseBtn';
import { EmptyState } from '@/shared/ui/empty-state';
import { FormSection } from '@/shared/ui/form-section';
import { GridTable, GridTableBody, GridTableHeader, GridTableRow, type GridTableColumn } from '@/shared/ui/grid-table';
import { DeleteIcon } from '@/shared/ui/icons/delete-icon';
import { RadioButtonGroup } from '@/shared/ui/RadioButtonGroup';
import { STORY_VARIANTS, expectVariant } from '@/test/storyVariants';
import { StoryShell } from '@/test/StoryShell';

import { SettingsLayoutTemplate, SettingsPageTemplate, type SettingsLayoutTemplateProps, type SettingsPageTemplateProps } from '..';

/*
 * A section in its frame, as a person sees it: the settings menu
 * (`SettingsLayoutTemplate`) and the open section (`SettingsPageTemplate`).
 * The data is props: no mocked server. The visible copy is the one of today's
 * pages (`src/shared/i18n/en.json`): personal tokens
 * (`routes/-pages/PersonalTokens.tsx`), privacy (`pages/settings/Privacy.tsx`)
 * and, for no access, secrets (`pages/settings/Secrets.tsx`).
 */
const noop = (): void => undefined;

const SECTIONS: SettingsLayoutTemplateProps['sections'] = [
  {
    section: 'PROJECT',
    tabs: [
      { id: 'project-general', label: 'General' },
      { id: 'model-configuration', label: 'AI Providers' },
      { id: 'secrets', label: 'Secrets' },
      { id: 'users', label: 'Users' },
    ],
  },
  {
    section: 'PERSONAL',
    tabs: [
      { id: 'profile', label: 'Profile' },
      { id: 'preferences', label: 'Preferences' },
      { id: 'tokens', label: 'Personal Tokens' },
      { id: 'notifications', label: 'Notifications' },
      { id: 'privacy', label: 'Privacy' },
    ],
  },
];

interface Token {
  readonly id: string;
  readonly name: string;
  readonly masked: string;
  readonly project: string;
  readonly expires: string;
}

const TOKENS: readonly Token[] = [
  { id: '00000001-0000-4000-8001-000000000000', name: 'Build server', masked: '••••4f2a', project: 'Delivery', expires: '14 Mar 2027' },
  { id: '00000002-0000-4000-8001-000000000000', name: 'Laptop', masked: '••••91c7', project: 'Delivery', expires: 'Never' },
  { id: '00000003-0000-4000-8001-000000000000', name: 'Report script', masked: '••••0b3e', project: 'Research', expires: '2 Feb 2027' },
];

const COLUMNS: readonly GridTableColumn<Token>[] = [
  { field: 'name', label: 'Token name', width: '1.5fr' },
  { field: 'masked', label: 'Token value' },
  { field: 'project', label: 'Project' },
  { field: 'expires', label: 'Expiration' },
  {
    field: 'actions',
    label: 'Actions',
    width: '6rem',
    render: (token) => (
      <IconButton size="small" aria-label={`Delete ${token.name}`}>
        <DeleteIcon width={16} height={16} />
      </IconButton>
    ),
  },
];

const GRID = '1.5fr 1fr 1fr 1fr 6rem';

/** More rows than the page is high. */
const MANY = Array.from({ length: 60 }, (_, index): Token => ({
  id: String(index),
  name: `Token ${index + 1}`,
  masked: '••••4f2a',
  project: 'Delivery',
  expires: 'Never',
}));

function TokensTable({
  tokens = TOKENS,
  isLoading = false,
}: {
  readonly tokens?: readonly Token[];
  readonly isLoading?: boolean;
}): ReactNode {
  return (
    <GridTable isLoading={isLoading}>
      <GridTableHeader columns={COLUMNS} gridTemplateColumns={GRID} />
      <GridTableBody>
        {tokens.map((token) => (
          <GridTableRow key={token.id} row={token} columns={COLUMNS} gridTemplateColumns={GRID} />
        ))}
      </GridTableBody>
    </GridTable>
  );
}

const tokensPage = {
  title: 'Personal Tokens',
  search: { search: '', onChangeSearch: noop, placeholder: 'Search tokens...' },
  addButton: { onAdd: noop, tooltip: 'Generate new token' },
} satisfies Partial<SettingsPageTemplateProps>;

const LEVELS = [
  { value: 'off', label: 'Off' },
  { value: 'errors', label: 'Errors' },
  { value: 'performance', label: 'Errors and performance' },
];

/** More sections than the page is high. */
const REPORTS = Array.from({ length: 12 }, (_, index) => `Reports ${index + 1}`);

interface PageState {
  readonly tab: string;
  readonly page: SettingsPageTemplateProps;
}

/** What the section gives each zone, per state. */
const STATES = {
  data: { tab: 'tokens', page: { ...tokensPage, children: <TokensTable /> } },
  form: {
    tab: 'privacy',
    page: {
      title: 'Privacy',
      children: (
        <FormSection
          title="Error reports"
          description="Error reports go to your organization’s server, and nowhere else."
          headingLevel={2}
        >
          <RadioButtonGroup aria-label="Send error reports" value="errors" onChange={noop} items={LEVELS} />
        </FormSection>
      ),
    },
  },
  long: { tab: 'tokens', page: { ...tokensPage, children: <TokensTable tokens={MANY} /> } },
  blocks: {
    tab: 'tokens',
    page: {
      ...tokensPage,
      children: (
        <>
          <TokensTable />
          {REPORTS.map((title) => (
            <FormSection key={title} title={title} headingLevel={2}>
              <RadioButtonGroup aria-label={title} value="errors" onChange={noop} items={LEVELS} />
            </FormSection>
          ))}
        </>
      ),
    },
  },
  loading: { tab: 'tokens', page: { ...tokensPage, children: <TokensTable isLoading /> } },
  empty: {
    tab: 'tokens',
    page: {
      ...tokensPage,
      children: (
        <EmptyState
          title="No tokens yet"
          description="Create your first API token."
          actions={<BaseBtn variant="contained">Create token</BaseBtn>}
        />
      ),
    },
  },
  error: {
    tab: 'tokens',
    page: { ...tokensPage, children: <Alert severity="error">Your tokens did not load. This list is not complete.</Alert> },
  },
  noAccess: {
    tab: 'secrets',
    page: { title: 'Secrets', children: <Alert severity="error">The access is not allowed</Alert> },
  },
} satisfies Record<string, PageState>;

type StateName = keyof typeof STATES;
type VariantName = keyof typeof STORY_VARIANTS;

/** What each state shows, so a story fails when its zone is lost. */
const SHOWN: Record<StateName, (canvasElement: HTMLElement) => Promise<void>> = {
  data: async (canvasElement) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByText('Report script')).toBeInTheDocument();
    await expect(canvas.getByRole('textbox', { name: 'Search' })).toBeInTheDocument();
    await expect(canvas.getByRole('button', { name: 'Generate new token' })).toBeInTheDocument();
  },
  form: async (canvasElement) => {
    const canvas = within(canvasElement);
    const section = canvas.getByRole('region', { name: 'Error reports' });
    await expect(within(section).getAllByRole('radio')).toHaveLength(3);
    // No header row here, so the content keeps its own space under the title row.
    const page = canvas.getByRole('region', { name: 'Settings' }).getBoundingClientRect();
    await expect(section.getBoundingClientRect().top).toBeGreaterThan(page.top + 8);
  },
  long: async (canvasElement) => {
    const canvas = within(canvasElement);
    const search = canvas.getByRole('textbox', { name: 'Search' });
    const before = search.getBoundingClientRect().top;
    const last = canvas.getByText('Token 60');
    await expect(last.getBoundingClientRect().top).toBeGreaterThan(window.innerHeight);
    last.scrollIntoView({ block: 'end' });
    // A pixel of tolerance: the scroll position is rounded.
    await expect(last.getBoundingClientRect().bottom).toBeLessThanOrEqual(window.innerHeight + 1);
    // The content scrolled under the header row.
    await expect(search.getBoundingClientRect().top).toBe(before);
  },
  blocks: async (canvasElement) => {
    const canvas = within(canvasElement);
    const last = canvas.getByRole('region', { name: 'Reports 12' });
    await expect(last.getBoundingClientRect().top).toBeGreaterThan(window.innerHeight);
    // The blocks are higher than the page together, and the table still keeps the height of its rows.
    const row = canvas.getByText('Report script').getBoundingClientRect();
    await expect(canvas.getByRole('region', { name: 'Reports 1' }).getBoundingClientRect().top).toBeGreaterThan(row.bottom);
  },
  loading: async (canvasElement) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByText('Loading...')).toBeInTheDocument();
    await expect(canvas.queryByText('Report script')).toBeNull();
  },
  empty: async (canvasElement) => {
    const canvas = within(canvasElement);
    // The empty state takes the free height and stands in its middle, not under the header row.
    const page = canvas.getByRole('region', { name: 'Settings' }).getBoundingClientRect();
    await expect(canvas.getByText('No tokens yet').getBoundingClientRect().top).toBeGreaterThan(page.top + page.height / 4);
    await expect(canvas.getByRole('button', { name: 'Create token' })).toBeInTheDocument();
  },
  error: async (canvasElement) => {
    await expect(within(canvasElement).getByRole('alert')).toHaveTextContent('Your tokens did not load.');
  },
  noAccess: async (canvasElement) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByRole('alert')).toHaveTextContent('The access is not allowed');
    await expect(canvas.queryByRole('textbox')).toBeNull();
  },
};

const meta = {
  title: 'widgets/page-templates/SettingsPageTemplate',
  component: SettingsPageTemplate,
  parameters: { a11y: { test: 'error' }, layout: 'fullscreen' },
} satisfies Meta<typeof SettingsPageTemplate>;

export default meta;
type Story = StoryObj<typeof meta>;

function story(state: StateName, variant: VariantName): Story {
  const { page, tab }: PageState = STATES[state];
  return {
    args: page,
    decorators: [
      (Page) => (
        <StoryShell path={`/settings/${tab}`}>
          <SettingsLayoutTemplate sections={SECTIONS} onItemClick={noop}>
            <Page />
          </SettingsLayoutTemplate>
        </StoryShell>
      ),
    ],
    globals: { ...STORY_VARIANTS[variant] },
    play: async ({ canvasElement }) => {
      const canvas = within(canvasElement);
      await expect(await canvas.findByRole('heading', { level: 1, name: page.title })).toBeInTheDocument();
      const menu = canvas.getAllByRole('button', { current: 'page' });
      await expect(menu).toHaveLength(1);
      await expect(menu[0]).toHaveTextContent(page.title);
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

export const FormDark = story('form', 'dark');
export const FormLight = story('form', 'light');
export const FormForeignBrand = story('form', 'foreign');
export const FormRightToLeft = story('form', 'rtl');
export const FormCompact = story('form', 'compact');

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
export const BlocksDark = story('blocks', 'dark');
