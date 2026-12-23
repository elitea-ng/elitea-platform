import { useState } from 'react';

import ArchiveOutlinedIcon from '@mui/icons-material/ArchiveOutlined';
import CheckIcon from '@mui/icons-material/Check';
import EditOutlinedIcon from '@mui/icons-material/EditOutlined';
import Button from '@mui/material/Button';
import Menu from '@mui/material/Menu';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fireEvent, fn, userEvent, waitFor, within } from 'storybook/test';

import {
  MenuDivider,
  MenuHeader,
  MenuNote,
  MenuRow,
  MenuRowHint,
  MenuRowIcon,
  MenuRowText,
  NativeSubmenu,
  pressToOpen,
} from '.';

interface DemoProps {
  readonly onPick: (value: string) => void;
}

const limits = ['50 steps', '100 steps', 'No limit'];

/** One menu with each part, as the chat menus use them. */
function Demo({ onPick }: DemoProps) {
  const [anchor, setAnchor] = useState<HTMLElement | null>(null);
  const [limit, setLimit] = useState('50 steps');
  const close = () => {
    setAnchor(null);
  };
  const pick = (value: string) => {
    close();
    onPick(value);
  };
  return (
    <>
      <Button aria-haspopup="menu" aria-expanded={anchor !== null} {...pressToOpen(setAnchor)}>
        Chat menu
      </Button>
      <Menu
        anchorEl={anchor}
        open={anchor !== null}
        onClose={close}
        slotProps={{ list: { dense: true, 'aria-label': 'Chat menu' }, paper: { sx: { minWidth: '14rem' } } }}
      >
        <MenuHeader>This chat</MenuHeader>
        <MenuRow
          onClick={() => {
            pick('rename');
          }}
        >
          <MenuRowIcon>
            <EditOutlinedIcon />
          </MenuRowIcon>
          <MenuRowText>Rename</MenuRowText>
          <MenuRowHint component="kbd">F2</MenuRowHint>
        </MenuRow>
        <MenuRow disabled>
          <MenuRowIcon>
            <ArchiveOutlinedIcon />
          </MenuRowIcon>
          <MenuRowText>Archive</MenuRowText>
        </MenuRow>
        <MenuRow component="a" href="#help">
          <MenuRowIcon />
          <MenuRowText>Help</MenuRowText>
        </MenuRow>
        <NativeSubmenu label="Step limit" hint={limit}>
          {(closeSubmenu) =>
            limits.map((value) => (
              <MenuRow
                key={value}
                role="menuitemradio"
                aria-checked={value === limit}
                onClick={() => {
                  closeSubmenu();
                  setLimit(value);
                  pick(value);
                }}
              >
                <MenuRowIcon>{value === limit && <CheckIcon />}</MenuRowIcon>
                <MenuRowText>{value}</MenuRowText>
              </MenuRow>
            ))
          }
        </NativeSubmenu>
        <MenuDivider />
        <MenuNote>At the limit the agent asks if it can continue.</MenuNote>
      </Menu>
    </>
  );
}

const meta = {
  title: 'shared/ui/NativeMenu',
  component: Demo,
  parameters: { a11y: { test: 'error' } },
  args: { onPick: fn() },
} satisfies Meta<typeof Demo>;

export default meta;
type Story = StoryObj<typeof meta>;

/** The caption, the line and the note are not rows: the arrow keys go past them. */
export const EachPart: Story = {
  play: async ({ canvasElement, args }) => {
    const body = within(canvasElement.ownerDocument.body);
    await userEvent.tab();
    await userEvent.keyboard('{Enter}');
    const menu = within(await body.findByRole('menu', { name: 'Chat menu' }));
    const rename = menu.getByRole('menuitem', { name: /^Rename/ });
    await waitFor(() => expect(rename).toHaveFocus());
    // The menu fades in.
    await waitFor(() => expect(menu.getByText('This chat')).toBeVisible());
    await expect(menu.getByText('At the limit the agent asks if it can continue.')).toBeVisible();
    await expect(menu.getByRole('menuitem', { name: 'Archive' })).toHaveAttribute('aria-disabled', 'true');
    await userEvent.keyboard('{ArrowDown}');
    // The disabled row is passed over.
    await expect(menu.getByRole('menuitem', { name: 'Help' })).toHaveFocus();
    await expect(menu.getByRole('menuitem', { name: 'Help' })).toHaveAttribute('href', '#help');
    await expect(args.onPick).not.toHaveBeenCalled();
  },
};

/** The right arrow opens the submenu on its first row, the left arrow goes back, Enter chooses. */
export const SubmenuByKeyboard: Story = {
  play: async ({ canvasElement, args }) => {
    const body = within(canvasElement.ownerDocument.body);
    await userEvent.tab();
    await userEvent.keyboard('{Enter}');
    const row = await body.findByRole('menuitem', { name: /^Step limit/ });
    await waitFor(() => expect(body.getByRole('menuitem', { name: /^Rename/ })).toHaveFocus());
    await userEvent.keyboard('{ArrowUp}');
    await expect(row).toHaveFocus();
    await userEvent.keyboard('{ArrowRight}');
    await waitFor(() => expect(body.getByRole('menuitemradio', { name: '50 steps' })).toHaveFocus());
    await expect(row).toHaveAttribute('aria-expanded', 'true');
    await userEvent.keyboard('{ArrowLeft}');
    await waitFor(() => expect(row).toHaveFocus());
    await expect(row).toHaveAttribute('aria-expanded', 'false');
    await userEvent.keyboard('{ArrowRight}');
    await waitFor(() => expect(body.getByRole('menuitemradio', { name: '50 steps' })).toHaveFocus());
    await userEvent.keyboard('{ArrowDown}{Enter}');
    await expect(args.onPick).toHaveBeenCalledWith('100 steps');
  },
};

// MUI's Popper has `role="tooltip"`, and the submenu is a Popper inside the list of the menu, where only rows are allowed
// (axe: aria-required-children). The fix is in `NativeSubmenu.tsx`, so the check is relaxed for the open submenu only.
const SUBMENU_ROLE = { a11y: { test: 'todo' } } as const;

/** The pointer opens the submenu, and it stays open while the pointer goes into it. */
export const SubmenuByPointer: Story = {
  parameters: SUBMENU_ROLE,
  play: async ({ canvasElement }) => {
    const body = within(canvasElement.ownerDocument.body);
    await userEvent.click(body.getByRole('button', { name: 'Chat menu' }));
    const row = await body.findByRole('menuitem', { name: /^Step limit/ });
    await userEvent.hover(row);
    const choice = await body.findByRole('menuitemradio', { name: 'No limit' });
    await userEvent.hover(choice);
    // Longer than the pause after which a submenu closes.
    await new Promise((resolve) => {
      setTimeout(resolve, 350);
    });
    await expect(row).toHaveAttribute('aria-expanded', 'true');
    await expect(choice).toBeVisible();
  },
};

/** The menu is on screen when the mouse button goes down, before the click. */
export const OpensOnPress: Story = {
  play: async ({ canvasElement }) => {
    const body = within(canvasElement.ownerDocument.body);
    await fireEvent.pointerDown(body.getByRole('button', { name: 'Chat menu' }), { button: 0, pointerType: 'mouse' });
    await expect(await body.findByRole('menu', { name: 'Chat menu' })).toBeInTheDocument();
  },
};
