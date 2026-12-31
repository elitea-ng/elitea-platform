import Box from '@mui/material/Box';
import IconButton from '@mui/material/IconButton';
import Typography from '@mui/material/Typography';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { useState, type MouseEvent } from 'react';
import { expect, fn, userEvent, within } from 'storybook/test';

import { BaseCheckbox } from '../BaseCheckbox';
import { BucketIcon } from '../icons/bucket-icon';
import { EditIcon } from '../icons/edit-icon';
import { ListRow, ListRows } from '.';

function tokenColor(element: HTMLElement, token: string): string {
  const probe = element.ownerDocument.createElement('span');
  probe.style.color = `var(--el-palette-${token})`;
  element.append(probe);
  const color = getComputedStyle(probe).color;
  probe.remove();
  return color;
}

/** What the browser computes for `transparent`, to compare a fill that must be absent. */
function transparentColor(element: HTMLElement): string {
  const probe = element.ownerDocument.createElement('span');
  probe.style.backgroundColor = 'transparent';
  element.append(probe);
  const color = getComputedStyle(probe).backgroundColor;
  probe.remove();
  return color;
}

/** What the browser computes for the neutral fill of a chosen row (`lib/rowFill`). */
function chosenColor(element: HTMLElement): string {
  const probe = element.ownerDocument.createElement('span');
  probe.style.backgroundColor = 'color-mix(in srgb, var(--el-palette-role-textMuted) 14%, transparent)';
  element.append(probe);
  const color = getComputedStyle(probe).backgroundColor;
  probe.remove();
  return color;
}

const folders = ['Inbox', 'Drafts', 'Archive'] as const;

/** A pick list: one row is current, clicking another moves it. */
function PickList({ dense = false }: { readonly dense?: boolean }) {
  const [current, setCurrent] = useState<string>('Inbox');
  return (
    <Box sx={{ width: '20rem' }}>
      <ListRows
        dense={dense}
        aria-label="Folders"
      >
        {folders.map((name) => (
          <ListRow
            key={name}
            primary={name}
            selected={name === current}
            onClick={() => {
              setCurrent(name);
            }}
          />
        ))}
        <ListRow
          primary="Shared with me"
          disabled
          onClick={() => {}}
        />
      </ListRows>
    </Box>
  );
}

const meta = {
  title: 'shared/ui/ListRow',
  component: PickList,
  parameters: { a11y: { test: 'error' } },
} satisfies Meta<typeof PickList>;

export default meta;
type Story = StoryObj<typeof meta>;

export const Interactive: Story = {
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    const inbox = canvas.getByRole('button', { name: 'Inbox' });
    const drafts = canvas.getByRole('button', { name: 'Drafts' });
    await expect(inbox).toHaveAttribute('aria-current', 'true');
    const inboxRow = inbox.closest('li') as HTMLElement;
    await expect(getComputedStyle(inboxRow).backgroundColor).toBe(chosenColor(inboxRow));
    await expect(getComputedStyle(inbox).backgroundColor).toBe(transparentColor(inbox));
    await expect(getComputedStyle(inbox).minHeight).toBe('40px');
    await expect(getComputedStyle(inbox).borderTopLeftRadius).toBe('6px');
    await userEvent.click(drafts);
    await expect(drafts).toHaveAttribute('aria-current', 'true');
    await expect(inbox).not.toHaveAttribute('aria-current');
    const list = canvas.getByRole('list', { name: 'Folders' });
    const surface = getComputedStyle(list);
    await expect(surface.borderTopWidth).toBe('0px');
    await expect(surface.boxShadow).toBe('none');
    await expect(surface.backgroundColor).toBe(transparentColor(list));
    const disabled = canvas.getByRole('button', { name: 'Shared with me' });
    await expect(disabled).toHaveAttribute('aria-disabled', 'true');
    await expect(getComputedStyle(disabled).opacity).toBe('0.5');
  },
};

export const Dense: Story = {
  args: { dense: true },
  play: async ({ canvasElement }) => {
    const inbox = within(canvasElement).getByRole('button', { name: 'Inbox' });
    await expect(getComputedStyle(inbox).minHeight).toBe('32px');
    await expect(getComputedStyle(inbox).paddingLeft).toBe('8px');
  },
};

export const KeyboardFocus: Story = {
  play: async ({ canvasElement }) => {
    const inbox = within(canvasElement).getByRole('button', { name: 'Inbox' });
    await userEvent.tab();
    await expect(inbox).toHaveFocus();
    const style = getComputedStyle(inbox);
    await expect(style.outlineColor).toBe(tokenColor(inbox, 'focus-ring'));
    await expect(style.outlineWidth).toBe('2px');
    await expect(style.outlineOffset).toBe('-2px');
    // The ring does not replace the current row's fill.
    const row = inbox.closest('li') as HTMLElement;
    await expect(getComputedStyle(row).backgroundColor).toBe(chosenColor(row));
  },
};

export const Slots: Story = {
  render: () => (
    <Box sx={{ width: '22rem' }}>
      <ListRows aria-label="Folders with counts">
        <ListRow
          primary="Inbox"
          secondary="Updated today"
          start={<BucketIcon />}
          end={<Typography variant="bodySmall">12</Typography>}
          actions={
            <IconButton
              size="small"
              aria-label="Rename Inbox"
            >
              <EditIcon />
            </IconButton>
          }
          selected
          onClick={() => {}}
        />
        <ListRow
          primary="Archive"
          start={<BucketIcon />}
          end={<Typography variant="bodySmall">3</Typography>}
          onClick={() => {}}
        />
      </ListRows>
    </Box>
  ),
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    const row = canvas.getByRole('button', { name: /^Inbox/ });
    const more = canvas.getByRole('button', { name: 'Rename Inbox' });
    await expect(row.contains(more)).toBe(false);
    // The selected fill covers the whole row, the rename control included.
    const item = row.closest('li') as HTMLElement;
    await expect(item.contains(more)).toBe(true);
    await expect(getComputedStyle(item).backgroundColor).toBe(chosenColor(item));
    await expect(item.getBoundingClientRect().right).toBeGreaterThanOrEqual(more.getBoundingClientRect().right);
  },
};

export const Static: Story = {
  render: () => (
    <Box sx={{ width: '22rem' }}>
      <ListRows aria-label="Models">
        {['gpt-5', 'claude-sonnet'].map((id) => (
          <ListRow
            key={id}
            primary={id}
            secondary="Already published"
            start={
              <BaseCheckbox
                size="small"
                checked
                disabled
                slotProps={{ input: { 'aria-label': id } }}
              />
            }
          />
        ))}
      </ListRows>
    </Box>
  ),
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getAllByRole('listitem')).toHaveLength(2);
    await expect(canvas.queryByRole('button')).toBeNull();
  },
};

/** A list that stands alone on a page: the rows lie on one framed surface. */
export const Framed: Story = {
  render: () => (
    <Box sx={{ width: '22rem' }}>
      <ListRows
        framed
        aria-label="Runs"
      >
        {['Invoice check', 'Release notes', 'Weekly report'].map((name, index) => (
          <ListRow
            key={name}
            primary={name}
            secondary="Finished today"
            selected={index < 2}
            onClick={() => {}}
          />
        ))}
      </ListRows>
    </Box>
  ),
  play: async ({ canvasElement }) => {
    const list = within(canvasElement).getByRole('list', { name: 'Runs' });
    const surface = getComputedStyle(list);
    await expect(surface.borderTopWidth).toBe('1px');
    await expect(surface.borderTopColor).toBe(tokenColor(list, 'role-border'));
    await expect(surface.backgroundColor).not.toBe(transparentColor(list));
    // The rows keep off the frame, so the plate of a chosen row does not touch it.
    const first = within(list).getAllByRole('listitem')[0] as HTMLElement;
    await expect(first.getBoundingClientRect().top - list.getBoundingClientRect().top).toBeGreaterThanOrEqual(4);
  },
};

const openChat = fn((event: MouseEvent<HTMLElement>) => event.preventDefault());

/** Rows with an address are links: they open in a new tab, and a handler can go there without a page load. */
export const Links: Story = {
  render: () => (
    <Box sx={{ width: '20rem' }}>
      <ListRows aria-label="Chats">
        <ListRow
          primary="Release plan"
          href="#release-plan"
          selected
          onClick={openChat}
          dataAttributes={{ 'data-chat-id': 'c1' }}
        />
        <ListRow
          primary="Invoice triage"
          href="#invoice-triage"
          onClick={openChat}
        />
      </ListRows>
    </Box>
  ),
  play: async ({ canvasElement }) => {
    openChat.mockClear();
    const canvas = within(canvasElement);
    const current = canvas.getByRole('link', { name: 'Release plan' });
    await expect(current).toHaveAttribute('aria-current', 'true');
    await expect(getComputedStyle(current).textDecorationLine).toBe('none');
    await userEvent.tab();
    await expect(current).toHaveFocus();
    await userEvent.tab();
    await userEvent.keyboard('{Enter}');
    await expect(openChat).toHaveBeenCalledTimes(1);
    await expect(canvas.getByRole('link', { name: 'Invoice triage' })).toHaveAttribute('href', '#invoice-triage');
  },
};
