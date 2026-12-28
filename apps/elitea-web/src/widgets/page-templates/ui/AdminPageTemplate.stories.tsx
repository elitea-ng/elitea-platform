import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Typography from '@mui/material/Typography';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, within } from 'storybook/test';

import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BaseTab } from '@/shared/ui/BaseTab';
import { BaseTabs } from '@/shared/ui/BaseTabs';
import { EmptyState } from '@/shared/ui/empty-state';
import { GridTable, GridTableBody, GridTableHeader, GridTableRow, type GridTableColumn } from '@/shared/ui/grid-table';
import { SimpleSearchBar } from '@/shared/ui/SimpleSearchBar';
import { STORY_VARIANTS, expectVariant } from '@/test/storyVariants';

import { AdminPageTemplate, type AdminPageTemplateProps } from '..';

/*
 * The data is props: no mocked server. The visible copy is the admin Users
 * page's (`pages/admin/Users.tsx`, `src/shared/i18n/en.json`), so a story
 * shows the page the template is taken from.
 */
interface User {
  readonly id: string;
  readonly name: string;
  readonly email: string;
  readonly roles: string;
}

const USERS: readonly User[] = [
  { id: '00000001-0000-4000-8001-000000000000', name: 'Aisha Rahman', email: 'aisha.rahman@example.com', roles: 'Administrator' },
  { id: '00000002-0000-4000-8001-000000000000', name: 'Tomás Herrera', email: 'tomas.herrera@example.com', roles: 'Auditor' },
  { id: '00000003-0000-4000-8001-000000000000', name: 'Mei Lin', email: 'mei.lin@example.com', roles: 'Viewer' },
];

const COLUMNS: readonly GridTableColumn<User>[] = [
  { field: 'name', label: 'Name', width: '1.5fr' },
  { field: 'email', label: 'Email', width: '2fr' },
  { field: 'roles', label: 'Roles' },
];

const GRID = '1.5fr 2fr 1fr';

function UsersTable({ isLoading = false }: { readonly isLoading?: boolean }): ReactNode {
  return (
    <GridTable isLoading={isLoading}>
      <GridTableHeader columns={COLUMNS} gridTemplateColumns={GRID} />
      <GridTableBody>
        {USERS.map((user) => (
          <GridTableRow key={user.id} row={user} columns={COLUMNS} gridTemplateColumns={GRID} />
        ))}
      </GridTableBody>
    </GridTable>
  );
}

/** The look of `AdminPager` (`pages/admin/AdminPager.tsx`): a widget cannot import from a page. */
function UsersPager(): ReactNode {
  return (
    <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 1, alignItems: 'center' }}>
      <Button size="small" disabled>
        Previous
      </Button>
      <Typography variant="bodySmall" sx={{ color: 'role.text' }}>
        1–3 of 12
      </Typography>
      <Button size="small">Next</Button>
    </Box>
  );
}

// The row of `pages/admin/Users.tsx`: the search is limited in width, so the buttons stay beside the title.
const actionsSx = {
  display: 'flex',
  alignItems: 'center',
  gap: 1,
  flex: '1 1 auto',
  justifyContent: 'flex-end',
  minWidth: 0,
} as const;
const searchSx = { flex: '1 1 12rem', minWidth: '8rem', maxWidth: '20rem' } as const;

const tabsOf = (platformUsers: number): ReactNode => (
  <BaseTabs value={0} aria-label="User kind">
    <BaseTab label={`Platform Users (${platformUsers})`} />
    <BaseTab label="System Users (0)" />
  </BaseTabs>
);

const header = {
  title: 'Users',
  actions: (
    <Box sx={actionsSx}>
      <Box sx={searchSx}>
        <SimpleSearchBar
          value=""
          onChange={() => undefined}
          placeholder="Search by name or email"
          aria-label="Search users"
        />
      </Box>
      <BaseBtn variant="tertiary">Bulk invite</BaseBtn>
    </Box>
  ),
  tabs: tabsOf(12),
} satisfies Partial<AdminPageTemplateProps>;

/** What the page gives each zone, per state. */
const STATES = {
  data: { ...header, children: <UsersTable />, footer: <UsersPager /> },
  loading: { ...header, children: <UsersTable isLoading /> },
  empty: { ...header, tabs: tabsOf(0), children: <EmptyState title="No users" /> },
  error: {
    ...header,
    children: <Alert severity="error">Failed to load users.</Alert>,
  },
  noAccess: {
    title: 'You cannot open Users',
    children: (
      <Typography component="p" variant="bodyMedium">
        Your administration roles do not include Users. The server refuses its pages and changes for you.
      </Typography>
    ),
  },
} satisfies Record<string, AdminPageTemplateProps>;

type StateName = keyof typeof STATES;
type VariantName = keyof typeof STORY_VARIANTS;

/** What each state shows, so a story fails when its zone is lost. */
const SHOWN: Record<StateName, (canvasElement: HTMLElement) => Promise<void>> = {
  data: async (canvasElement) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByRole('table')).toBeInTheDocument();
    await expect(canvas.getByText('mei.lin@example.com')).toBeInTheDocument();
    await expect(canvas.getByText('1–3 of 12')).toBeInTheDocument();
    // As on the Users page: the search keeps its width limit, and the actions stay on the row of the title.
    const title = canvas.getByRole('heading', { level: 1 }).getBoundingClientRect();
    const search = canvas.getByRole('textbox', { name: 'Search users' }).getBoundingClientRect();
    const invite = canvas.getByRole('button', { name: 'Bulk invite' }).getBoundingClientRect();
    const rem = Number.parseFloat(getComputedStyle(document.documentElement).fontSize);
    await expect(search.width).toBeLessThanOrEqual(20 * rem);
    await expect(search.top).toBeLessThan(title.bottom);
    await expect(invite.top).toBeLessThan(title.bottom);
  },
  loading: async (canvasElement) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByText('Loading...')).toBeInTheDocument();
  },
  empty: async (canvasElement) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByText('No users')).toBeInTheDocument();
    await expect(canvas.getByRole('tab', { name: 'Platform Users (0)' })).toBeInTheDocument();
  },
  error: async (canvasElement) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByRole('alert')).toHaveTextContent('Failed to load users.');
  },
  noAccess: async (canvasElement) => {
    const canvas = within(canvasElement);
    await expect(canvas.queryByRole('tab')).toBeNull();
  },
};

const meta = {
  title: 'widgets/page-templates/AdminPageTemplate',
  component: AdminPageTemplate,
  parameters: { a11y: { test: 'error' }, layout: 'fullscreen' },
} satisfies Meta<typeof AdminPageTemplate>;

export default meta;
type Story = StoryObj<typeof meta>;

function story(state: StateName, variant: VariantName): Story {
  return {
    args: STATES[state],
    globals: { ...STORY_VARIANTS[variant] },
    play: async ({ canvasElement }) => {
      const canvas = within(canvasElement);
      await expect(canvas.getAllByRole('heading', { level: 1 })).toHaveLength(1);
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
