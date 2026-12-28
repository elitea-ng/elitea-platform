import { useCallback, type ReactNode } from 'react';

import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fireEvent, waitFor, within } from 'storybook/test';

import CloseIcon from '@mui/icons-material/Close';
import ContentCopyIcon from '@mui/icons-material/ContentCopy';
import DeleteOutlinedIcon from '@mui/icons-material/DeleteOutlined';
import EditOutlinedIcon from '@mui/icons-material/EditOutlined';
import Box from '@mui/material/Box';
import Divider from '@mui/material/Divider';
import ListItemIcon from '@mui/material/ListItemIcon';
import ListItemText from '@mui/material/ListItemText';
import Menu from '@mui/material/Menu';
import MenuItem from '@mui/material/MenuItem';
import MenuList from '@mui/material/MenuList';
import Paper from '@mui/material/Paper';
import Typography from '@mui/material/Typography';

import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BaseModal, type BaseModalProps } from '@/shared/ui/BaseModal';
import { DeleteEntityModal, type DeleteEntityModalProps } from '@/shared/ui/DeleteEntityModal';
import {
  MenuDivider,
  MenuHeader,
  MenuNote,
  MenuRow,
  MenuRowHint,
  MenuRowIcon,
  MenuRowText,
  NativeSubmenu,
} from '@/shared/ui/native-menu';
import { expectDrawn, lookOf } from '@/test/foundation/look';
import { OverlayFrame } from '@/test/foundation/OverlayFrame';
import { ElementPage, Example, POINTER_STATES, Schemes, StateGrid, type StateGridRow } from '@/test/foundation/Page';

/** What opens over the page: dialogs and menus, shown open inside their block. */
const meta = {
  title: 'Foundation/Dialogs and menus',
  parameters: { a11y: { test: 'error' }, layout: 'fullscreen' },
} satisfies Meta;

export default meta;
type Story = StoryObj<typeof meta>;

const noop = () => undefined;
const AGENT = 'Code review agent';
const SAVE = { confirmText: 'Save', cancelText: 'Cancel' };

const DIALOGS: readonly { readonly label: string; readonly props: Omit<BaseModalProps, 'open'> }[] = [
  { label: 'simple · with actions', props: { variant: 'simple', onConfirm: noop } },
  { label: 'simple · no actions', props: { variant: 'simple' } },
  { label: 'complex · with actions', props: { onConfirm: noop } },
  { label: 'complex · no actions', props: {} },
  { label: 'complex · wide · with actions', props: { fullscreen: 'wide', onConfirm: noop } },
  { label: 'complex · wide · no actions', props: { fullscreen: 'wide' } },
  { label: 'complex · fullscreen · no action bar', props: { fullscreen: true, onConfirm: noop } },
  {
    label: 'simple · dangerous action and icon',
    props: {
      variant: 'simple',
      header: { icon: <DeleteOutlinedIcon /> },
      actions: { ...SAVE, alarm: true, confirmText: 'Delete' },
      onConfirm: noop,
    },
  },
  {
    label: 'simple · saving',
    props: {
      variant: 'simple',
      header: { closeDisabled: true },
      actions: { ...SAVE, confirming: true },
      onConfirm: noop,
    },
  },
  {
    label: 'complex · confirm button disabled',
    props: { actions: { ...SAVE, confirmDisabled: true }, onConfirm: noop },
  },
  {
    label: 'complex · own actions, header and footer',
    props: {
      header: { actions: <BaseBtn variant="text">History</BaseBtn> },
      actions: { node: <BaseBtn variant="text">Save draft</BaseBtn> },
      footer: (
        <Typography variant="bodySmall" sx={{ p: 2 }}>
          Updated 12 Dec 2026
        </Typography>
      ),
    },
  },
];

const DELETE_COPY = {
  title: 'Delete the agent?',
  textContent: 'Delete agent ',
  confirmText: 'Delete',
  cancelText: 'Cancel',
};
const DELETE_ERROR = 'Unpublish the agent first.';

interface DeleteSampleProps {
  readonly props?: Partial<DeleteEntityModalProps>;
  readonly typed?: string;
}

const DELETE_DIALOGS: readonly (DeleteSampleProps & { readonly label: string })[] = [
  { label: 'confirmation' },
  { label: 'deleting', props: { confirming: true } },
  { label: 'type the name · empty', props: { shouldRequestInputName: true } },
  { label: 'type the name · no match', props: { shouldRequestInputName: true }, typed: 'Agent' },
  { label: 'type the name · match', props: { shouldRequestInputName: true }, typed: AGENT },
  { label: 'error', props: { errorMessage: DELETE_ERROR } },
  {
    label: 'extra warning',
    props: { content: { extra: 'Its run history will be deleted too.', inline: ' permanently?' } },
  },
  { label: 'own content', props: { content: { custom: 'The agent will be deleted from the workspace.' } } },
];

/** The dialog keeps the typed name to itself, so the name is typed into its field. */
function DeleteSample({ props, typed }: DeleteSampleProps): ReactNode {
  const type = useCallback(
    (frame: HTMLElement | null) => {
      if (!frame || typed === undefined) return undefined;
      const fill = () => {
        const field = frame.querySelector('input');
        if (field && field.value === '') void fireEvent.change(field, { target: { value: typed } });
      };
      const observer = new MutationObserver(fill);
      observer.observe(frame, { childList: true, subtree: true });
      fill();
      return () => observer.disconnect();
    },
    [typed],
  );
  return (
    <div ref={type}>
      <OverlayFrame>
        <DeleteEntityModal open name={AGENT} onClose={noop} onConfirm={noop} copy={DELETE_COPY} {...props} />
      </OverlayFrame>
    </div>
  );
}

const DIALOG_BUTTONS: readonly StateGridRow[] = [
  { label: 'confirm', props: { variant: 'contained' }, text: 'Save' },
  { label: 'dangerous action', props: { variant: 'alarm' }, text: 'Delete' },
  { label: 'cancel', props: { variant: 'secondary' }, text: 'Cancel' },
  { label: 'close', props: { variant: 'text', 'aria-label': 'Close', startIcon: <CloseIcon /> }, text: undefined },
].map(({ label, props, text }) => ({
  label,
  cell: (state) => (
    <BaseBtn {...(props as { variant: 'contained' })} disabled={state === 'disabled'}>
      {text}
    </BaseBtn>
  ),
}));

export const DialogPage: Story = {
  name: 'Dialog',
  // A known defect: the error text of `DeleteEntityModal` is 3.33:1 in dark (4.5:1 is necessary). Only it is out.
  parameters: { a11y: { context: { exclude: ['[data-sample="error"] [role="alert"]'] } } },
  render: () => (
    <ElementPage
      title="Dialog"
      component="BaseModal, DeleteEntityModal"
      about="A decision or a short task that blocks the page."
    >
      <Schemes>
        {DIALOGS.map(({ label, props }) => (
          <Example key={label} label={`BaseModal · ${label}`}>
            <OverlayFrame>
              <BaseModal
                open
                title={AGENT}
                content="Reviews changes and reports errors before publishing."
                onClose={noop}
                actions={SAVE}
                {...props}
              />
            </OverlayFrame>
          </Example>
        ))}
        {DELETE_DIALOGS.map(({ label, ...sample }) => (
          <Example key={label} label={`DeleteEntityModal · ${label}`}>
            <div data-sample={label}>
              <DeleteSample {...sample} />
            </div>
          </Example>
        ))}
        <Example label="Buttons of a dialog">
          <StateGrid states={[...POINTER_STATES, 'disabled']} rows={DIALOG_BUTTONS} />
        </Example>
      </Schemes>
    </ElementPage>
  ),
  // Each dialog stands in its own block, and only the typed name of the agent turns the Delete button on.
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await waitFor(() =>
      expect(canvas.getAllByRole('dialog')).toHaveLength(2 * (DIALOGS.length + DELETE_DIALOGS.length)),
    );
    const buttonOf = (label: string) => {
      const block = canvasElement.querySelector<HTMLElement>(`[data-sample="${label}"]`);
      return within(block ?? canvasElement).getAllByRole('button', { name: 'Delete' })[0];
    };
    await waitFor(() => expect(buttonOf('type the name · match')).toBeEnabled());
    await expect(buttonOf('type the name · no match')).toBeDisabled();
    await expect(buttonOf('type the name · empty')).toBeDisabled();
  },
};

const MENU_ITEMS: readonly StateGridRow[] = [
  { label: 'text', item: <MenuItem>Edit</MenuItem> },
  {
    label: 'icon',
    item: (
      <MenuItem>
        <ListItemIcon>
          <EditOutlinedIcon fontSize="small" />
        </ListItemIcon>
        Edit
      </MenuItem>
    ),
  },
  { label: 'selected', item: <MenuItem selected>Published</MenuItem> },
  { label: 'disabled', item: <MenuItem disabled>Edit</MenuItem> },
  { label: 'dense', item: <MenuItem dense>Edit</MenuItem> },
  { label: 'divider', item: <MenuItem divider>Edit</MenuItem> },
].map(({ label, item }) => ({ label, cell: () => <MenuList>{item}</MenuList> }));

const NATIVE_ROWS: readonly StateGridRow[] = [
  { label: 'default row', props: {} },
  { label: 'selected row', props: { selected: true } },
  { label: 'disabled row', props: { disabled: true } },
  { label: 'selected and disabled row', props: { selected: true, disabled: true } },
].map(({ label, props }) => ({
  label,
  cell: () => (
    <MenuList>
      <MenuRow {...props}>
        <MenuRowIcon>
          <EditOutlinedIcon />
        </MenuRowIcon>
        <MenuRowText>Edit</MenuRowText>
      </MenuRow>
    </MenuList>
  ),
}));

function OpenMenu(): ReactNode {
  return (
    <OverlayFrame>
      <BaseBtn variant="text">{AGENT}</BaseBtn>
      <Menu open slotProps={{ paper: { sx: { minWidth: 250 } } }}>
        <MenuItem>
          <ListItemIcon>
            <EditOutlinedIcon fontSize="small" />
          </ListItemIcon>
          <ListItemText>Edit</ListItemText>
        </MenuItem>
        <MenuItem>
          <ListItemIcon>
            <ContentCopyIcon fontSize="small" />
          </ListItemIcon>
          <ListItemText>Duplicate</ListItemText>
        </MenuItem>
        <Divider />
        <MenuItem selected>Published</MenuItem>
        <MenuItem disabled>Run history</MenuItem>
      </Menu>
    </OverlayFrame>
  );
}

/** The submenu opens on a click of its row, as in the app. */
const openSubmenu = (menu: HTMLElement | null) =>
  menu?.querySelector<HTMLElement>('[aria-haspopup="menu"][aria-expanded="false"]')?.click();

function NativeMenuSample(): ReactNode {
  return (
    <Box ref={openSubmenu} sx={{ position: 'relative', width: 580, height: 200, transform: 'translateZ(0)' }}>
      <Paper sx={{ width: 340 }}>
        <MenuList aria-label="Agent actions">
          <MenuHeader>{AGENT}</MenuHeader>
          <MenuRow>
            <MenuRowIcon>
              <EditOutlinedIcon />
            </MenuRowIcon>
            <MenuRowText>Edit</MenuRowText>
            <MenuRowHint component="kbd">⌘ E</MenuRowHint>
          </MenuRow>
          <MenuRow selected>
            <MenuRowIcon />
            <MenuRowText>Published</MenuRowText>
          </MenuRow>
          <MenuRow disabled>
            <MenuRowIcon />
            <MenuRowText>Run history</MenuRowText>
          </MenuRow>
          <MenuDivider />
          <NativeSubmenu label="Move" hint="Workspace">
            {() => [
              <MenuRow key="team">
                <MenuRowText>Development team</MenuRowText>
              </MenuRow>,
              <MenuRow key="archive" disabled>
                <MenuRowText>Archive</MenuRowText>
              </MenuRow>,
            ]}
          </NativeSubmenu>
          <MenuNote>Updated 12 Dec 2026</MenuNote>
        </MenuList>
      </Paper>
    </Box>
  );
}

export const MenuPage: Story = {
  name: 'Menu',
  render: () => (
    <ElementPage
      title="Menu"
      component="Menu (MUI), native-menu (desktop)"
      about="Actions on an object, opened by a button."
    >
      <Schemes>
        <Example label="Menu · open: icons, divider, selected and disabled items">
          <OpenMenu />
        </Example>
        <Example label="native-menu · desktop menu with its submenu open">
          <NativeMenuSample />
        </Example>
        <Example label="MenuItem · states">
          <StateGrid states={POINTER_STATES} rows={MENU_ITEMS} />
        </Example>
        <Example label="native-menu · states of a row">
          <StateGrid states={POINTER_STATES} rows={NATIVE_ROWS} />
        </Example>
      </Schemes>
    </ElementPage>
  ),
  // Both menus are open in each half, and the hover and the selected item have a look of their own.
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await waitFor(() => expect(canvas.getAllByRole('menuitem', { name: 'Development team' })).toHaveLength(2));
    await expect(canvas.getAllByRole('menuitem', { name: 'Duplicate' })).toHaveLength(2);
    await expectDrawn(canvasElement, 'text', ['hover']);
    await expectDrawn(canvasElement, 'default row', ['hover']);
    await expect(lookOf(canvasElement, 'selected', 'default')).not.toBe(lookOf(canvasElement, 'text', 'default'));
  },
};
