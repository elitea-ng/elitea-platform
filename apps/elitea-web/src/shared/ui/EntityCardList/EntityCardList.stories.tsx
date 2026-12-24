import { useState } from 'react';

import MoreVertIcon from '@mui/icons-material/MoreVert';
import PushPinOutlinedIcon from '@mui/icons-material/PushPinOutlined';
import IconButton from '@mui/material/IconButton';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, waitFor, within } from 'storybook/test';

import {
  EntityCardList,
  type EntityCardListProps,
  EntityEmptyState,
  type EntityListItem,
  EntityRowSlotProvider,
  EntitySelectionProvider,
  entityTypeIcon,
} from '.';

const onOpen = fn();
const onFork = fn();
const onChat = fn();

// The colour behind the initials comes from the name. These names have a dark one; `InitialsOnLightColours` shows the others.
const author = { name: 'Maria Kowal' };

function agent(id: string, name: string, more: Partial<EntityListItem> = {}): EntityListItem {
  return {
    id,
    name,
    icon: entityTypeIcon('agent'),
    onClick: () => {
      onOpen(id);
    },
    ...more,
  };
}

const LONG_NAME =
  'Agent that compares the contracts of all the regions with the template and makes a list of the differences';

const items: readonly EntityListItem[] = [
  agent('notes', 'Release notes', {
    description: 'Writes the release notes from the merged changes',
    authors: [author],
    tags: [{ name: 'release' }, { name: 'writing' }, { name: 'weekly' }],
    createdAt: '2026-03-14T12:00:00Z',
    badge: 'Published',
  }),
  agent('audit', 'Contract audit', {
    authors: [author, { name: 'Jan Haddad' }, { name: 'Li Petrov' }, { name: 'Ana Shah' }],
    createdAt: '2026-05-02T12:00:00Z',
    badge: 'Draft',
    forkedFrom: { onClick: onFork },
  }),
  agent('long', LONG_NAME, {
    authors: [{ name: '', deleted: true }],
    tags: [{ name: 'legal' }],
    createdAt: '2026-01-20T12:00:00Z',
    badge: 'Draft',
  }),
];

const pagination = { page: 0, pageSize: 10, total: 24, onPageChange: fn(), onPageSizeChange: fn() };

/** The list in a page that lets the person select rows. */
function SelectableList(props: EntityCardListProps) {
  const [selected, setSelected] = useState<ReadonlySet<string>>(new Set());
  return (
    <EntitySelectionProvider
      value={{
        selected,
        toggle: (id) => {
          setSelected((now) => new Set(now.has(id) ? [...now].filter((other) => other !== id) : [...now, id]));
        },
        toggleAll: (ids) => {
          setSelected((now) => new Set(ids.every((id) => now.has(id)) ? [] : ids));
        },
      }}
    >
      <EntityCardList {...props} />
    </EntitySelectionProvider>
  );
}

const meta = {
  title: 'shared/ui/EntityCardList',
  component: EntityCardList,
  parameters: { a11y: { test: 'error' } },
  args: { items, view: 'cards' },
  beforeEach: () => {
    onOpen.mockClear();
    onFork.mockClear();
    onChat.mockClear();
  },
} satisfies Meta<typeof EntityCardList>;

export default meta;
type Story = StoryObj<typeof meta>;

function cardOf(canvasElement: HTMLElement, name: string): HTMLElement {
  const card = within(canvasElement).getByRole('button', { name }).closest<HTMLElement>('[data-testid="entity-card"]');
  if (card === null) throw new Error(`no card with the name ${name}`);
  return card;
}

/** At most two tags and three authors, then the number of the others. A long name stays in its card. */
export const Cards: Story = {
  play: async ({ canvasElement }) => {
    const notes = within(cardOf(canvasElement, 'Release notes'));
    await expect(notes.getAllByTestId('entity-card-tag-chip')).toHaveLength(2);
    await expect(notes.getByTestId('entity-card-tag-overflow')).toHaveTextContent('+1');
    const audit = within(cardOf(canvasElement, 'Contract audit'));
    await expect(audit.getAllByTestId('entity-card-author-avatar')).toHaveLength(3);
    await expect(audit.getByText('+1')).toBeVisible();
    await expect(audit.getByTestId('entity-card-status')).toHaveTextContent('Draft');
    await expect(audit.getByText('Forked from')).toBeVisible();
    const long = cardOf(canvasElement, LONG_NAME);
    await expect(within(long).getByTestId('entity-card-deleted-author-avatar')).toBeInTheDocument();
    await expect(Math.round(long.getBoundingClientRect().height)).toBe(112);
    const name = within(long).getByRole('button', { name: LONG_NAME }).getBoundingClientRect();
    await expect(name.right).toBeLessThanOrEqual(long.getBoundingClientRect().right);
  },
};

/** `stringToColor` can give a light colour (this name gives one): the initials are black or white, whichever reads better on it. */
export const InitialsOnLightColours: Story = {
  args: { items: [agent('notes', 'Release notes', { authors: [{ name: 'Maria Novak' }] })] },
  play: async ({ canvasElement }) => {
    const avatar = within(canvasElement).getByTestId('entity-card-author-avatar');
    await expect(avatar).toHaveTextContent('MN');
  },
};

/** The name is the button of the card, and the focus ring is around the card. */
export const OpensByKeyboard: Story = {
  play: async ({ canvasElement }) => {
    await userEvent.tab();
    await expect(within(canvasElement).getByRole('button', { name: 'Release notes' })).toHaveFocus();
    await expect(getComputedStyle(cardOf(canvasElement, 'Release notes')).outlineStyle).toBe('solid');
    await userEvent.keyboard('{Enter}');
    await expect(onOpen).toHaveBeenCalledWith('notes');
    await expect(onOpen).toHaveBeenCalledOnce();
  },
};

/** A click on a tag filters the list and does not open the card. */
export const FiltersByTag: Story = {
  args: { onTagClick: fn() },
  play: async ({ canvasElement, args }) => {
    await userEvent.click(within(canvasElement).getByText('legal'));
    await expect(args.onTagClick).toHaveBeenCalledWith({ name: 'legal' });
    await expect(onOpen).not.toHaveBeenCalled();
  },
};

const richItems: readonly EntityListItem[] = [
  {
    id: 'notes',
    name: 'Release notes',
    onClick: () => {
      onOpen('notes');
    },
    subtitle: 'Technical writer',
    description:
      'Writes the release notes from the merged changes, groups them by product and asks the owner of each change for the missing words',
    authors: [author],
    tags: [{ name: 'release' }, { name: 'writing' }, { name: 'weekly' }],
    updatedAt: '2026-03-14T12:00:00Z',
    badge: 'Published',
    primaryAction: { label: 'Chat', onClick: onChat },
  },
  {
    id: 'audit',
    name: 'Contract audit',
    authors: [author],
    onClick: () => {
      onOpen('audit');
    },
  },
];

/** The card of the Agents page: the actions come with the focus, and the action does not open the card. */
export const RichCards: Story = {
  args: { items: richItems, variant: 'rich' },
  render: (args) => (
    <EntityRowSlotProvider
      value={{
        columnLabel: 'Folder',
        renderCell: () => null,
        renderCardAction: (item) => (
          <IconButton
            size="small"
            aria-label={`Pin ${item.name}`}
            onClick={(event) => {
              event.stopPropagation();
            }}
          >
            <PushPinOutlinedIcon fontSize="small" />
          </IconButton>
        ),
        isPinned: (item) => item.id === 'notes',
      }}
    >
      <EntityCardList {...args} />
    </EntityRowSlotProvider>
  ),
  play: async ({ canvasElement }) => {
    const notes = within(cardOf(canvasElement, 'Release notes'));
    await expect(notes.getByTitle('Pinned')).toBeInTheDocument();
    await expect(notes.getByText(/^Updated .+ ago$/)).toBeInTheDocument();
    // No picture of its own: the card draws the first letters of the name.
    const audit = within(cardOf(canvasElement, 'Contract audit'));
    await expect(audit.getByText('CA')).toBeVisible();
    await expect(audit.queryByTitle('Pinned')).not.toBeInTheDocument();
    const chat = notes.getByRole('button', { name: 'Chat Release notes' });
    const actions = chat.parentElement;
    if (actions === null) throw new Error('the actions have no box');
    await expect(getComputedStyle(actions).opacity).toBe('0');
    await userEvent.tab();
    await expect(notes.getByRole('button', { name: 'Release notes' })).toHaveFocus();
    await waitFor(() => expect(getComputedStyle(actions).opacity).toBe('1'));
    await userEvent.tab();
    await expect(notes.getByRole('button', { name: 'Pin Release notes' })).toHaveFocus();
    await userEvent.tab();
    await expect(chat).toHaveFocus();
    await userEvent.keyboard('{Enter}');
    await expect(onChat).toHaveBeenCalledOnce();
    await expect(onOpen).not.toHaveBeenCalled();
  },
};

/** After the first selected card a plain click selects the next one, and does not open it. */
export const SelectsCards: Story = {
  render: (args) => <SelectableList {...args} />,
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await userEvent.tab();
    const box = canvas.getByRole('checkbox', { name: 'Select Release notes' });
    await expect(box).toHaveFocus();
    await userEvent.keyboard(' ');
    await waitFor(() => expect(cardOf(canvasElement, 'Release notes')).toHaveAttribute('data-selected', 'true'));
    await userEvent.click(canvas.getByRole('button', { name: 'Contract audit' }));
    await waitFor(() => expect(cardOf(canvasElement, 'Contract audit')).toHaveAttribute('data-selected', 'true'));
    await expect(onOpen).not.toHaveBeenCalled();
  },
};

function names(canvasElement: HTMLElement): (string | undefined)[] {
  return within(canvasElement)
    .getAllByTestId('entity-list-row')
    .map((row) => items.find((item) => row.textContent.includes(item.name))?.id);
}

/** The newest is first. The header sorts with the keyboard and says which way. */
export const TableSortsByKeyboard: Story = {
  args: { view: 'table' },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(names(canvasElement)).toEqual(['audit', 'notes', 'long']);
    await expect(canvas.getByRole('columnheader', { name: 'Created' })).toHaveAttribute('aria-sort', 'descending');
    await userEvent.tab();
    await expect(canvas.getByRole('button', { name: 'Name & Description' })).toHaveFocus();
    await userEvent.keyboard('{Enter}');
    await waitFor(() => expect(names(canvasElement)).toEqual(['notes', 'audit', 'long']));
    await userEvent.keyboard('{Enter}');
    await waitFor(() => expect(names(canvasElement)).toEqual(['long', 'audit', 'notes']));
    await expect(canvas.getByRole('columnheader', { name: 'Name & Description' })).toHaveAttribute(
      'aria-sort',
      'ascending',
    );
  },
};

/** The name of a row is its button: the keyboard opens the row with it. */
export const TableOpensByKeyboard: Story = {
  args: { view: 'table' },
  play: async ({ canvasElement }) => {
    const name = within(canvasElement).getByRole('button', { name: 'Release notes' });
    name.focus();
    await userEvent.keyboard('{Enter}');
    await expect(onOpen).toHaveBeenCalledWith('notes');
  },
};

/** The link to the source of a copy and the menu of a row do not open the row. */
export const TableRowActions: Story = {
  args: {
    view: 'table',
    renderRowActions: (item) => (
      <IconButton size="small" aria-label={`Actions of ${item.name}`}>
        <MoreVertIcon fontSize="small" />
      </IconButton>
    ),
  },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await userEvent.click(canvas.getByRole('link', { name: 'Forked from' }));
    await expect(onFork).toHaveBeenCalledOnce();
    await userEvent.click(canvas.getByRole('button', { name: 'Actions of Contract audit' }));
    await expect(onOpen).not.toHaveBeenCalled();
    await userEvent.click(canvas.getByText('Contract audit'));
    await expect(onOpen).toHaveBeenCalledWith('audit');
  },
};

/** Some rows are selected: the box in the header is in its middle state, and a click selects all. */
export const TableSelectsAll: Story = {
  args: { view: 'table' },
  render: (args) => <SelectableList {...args} />,
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    const all = canvas.getByRole('checkbox', { name: 'Select all' });
    await userEvent.click(canvas.getByRole('checkbox', { name: 'Select Contract audit' }));
    await waitFor(() => expect(all).toBePartiallyChecked());
    await userEvent.click(all);
    await waitFor(() => expect(all).toBeChecked());
    for (const row of canvas.getAllByTestId('entity-list-row')) {
      await expect(row).toHaveAttribute('data-selected', 'true');
    }
  },
};

export const FirstPage: Story = {
  args: { pagination },
  play: async ({ canvasElement, args }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByText('1 - 10 of 24')).toBeVisible();
    await expect(canvas.getByRole('button', { name: 'Previous page' })).toBeDisabled();
    await userEvent.click(canvas.getByRole('button', { name: 'Next page' }));
    await expect(args.pagination?.onPageChange).toHaveBeenCalledWith(1);
    await userEvent.click(canvas.getByRole('combobox', { name: /Rows per page/ }));
    await userEvent.click(await within(canvasElement.ownerDocument.body).findByRole('option', { name: '50' }));
    await expect(args.pagination?.onPageSizeChange).toHaveBeenCalledWith(50);
  },
};

export const LastPage: Story = {
  args: { pagination: { ...pagination, page: 2 } },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByText('21 - 24 of 24')).toBeVisible();
    await expect(canvas.getByRole('button', { name: 'Next page' })).toBeDisabled();
    await expect(canvas.getByRole('button', { name: 'Previous page' })).toBeEnabled();
  },
};

export const Loading: Story = {
  args: { items: [], isLoading: true },
  play: async ({ canvasElement }) => {
    await expect(within(canvasElement).getAllByTestId('entity-card-skeleton')).toHaveLength(6);
  },
};

export const Failed: Story = {
  args: { items: [], isError: true },
  play: async ({ canvasElement }) => {
    await expect(within(canvasElement).getByRole('alert')).toHaveTextContent('Oops! Something went wrong.');
  },
};

const onCreate = fn();

export const Empty: Story = {
  args: {
    items: [],
    emptyState: (
      <EntityEmptyState
        title="No agents yet"
        description="Create the first agent of this project."
        createLabel="Create agent"
        onCreateClick={onCreate}
        onGuidedTourClick={fn()}
      />
    ),
  },
  play: async ({ canvasElement }) => {
    onCreate.mockClear();
    const canvas = within(canvasElement);
    await expect(canvas.getByText('No agents yet')).toBeVisible();
    await expect(canvas.getByRole('button', { name: 'Start Guided Tour' })).toBeEnabled();
    await userEvent.click(canvas.getByRole('button', { name: 'Create agent' }));
    await expect(onCreate).toHaveBeenCalledOnce();
  },
};
