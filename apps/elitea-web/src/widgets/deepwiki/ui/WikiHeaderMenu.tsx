/**
 * The header's ⋮ menu (issue 3984): Settings, Delete wiki, Copy link. Each
 * item appears only when its handler is given — no toolkit, no settings; no
 * open wiki, nothing to delete or link to.
 */
import { useState } from 'react';

import DeleteOutlineIcon from '@mui/icons-material/DeleteOutlineOutlined';
import LinkIcon from '@mui/icons-material/Link';
import MoreVertIcon from '@mui/icons-material/MoreVert';
import SettingsOutlinedIcon from '@mui/icons-material/SettingsOutlined';
import IconButton from '@mui/material/IconButton';
import ListItemIcon from '@mui/material/ListItemIcon';
import ListItemText from '@mui/material/ListItemText';
import Menu from '@mui/material/Menu';
import MenuItem from '@mui/material/MenuItem';

import { t } from '@/shared/i18n';

export interface WikiHeaderMenuActions {
  readonly onSettings?: (() => void) | undefined;
  readonly onDelete?: (() => void) | undefined;
  readonly onCopyLink?: (() => void) | undefined;
}

interface Item {
  readonly testId: string;
  readonly label: string;
  readonly icon: React.ReactNode;
  readonly run: () => void;
}

function itemsOf({ onSettings, onDelete, onCopyLink }: WikiHeaderMenuActions): Item[] {
  const items: Item[] = [];
  if (onSettings) {
    items.push({
      testId: 'wiki-settings-toggle',
      label: t('deepwiki.settings.show', 'Settings'),
      icon: <SettingsOutlinedIcon fontSize="small" />,
      run: onSettings,
    });
  }
  if (onCopyLink) {
    items.push({
      testId: 'wiki-copy-link',
      label: t('deepwiki.header.copyLink', 'Copy link'),
      icon: <LinkIcon fontSize="small" />,
      run: onCopyLink,
    });
  }
  if (onDelete) {
    items.push({
      testId: 'wiki-delete',
      label: t('deepwiki.delete.button', 'Delete wiki'),
      icon: <DeleteOutlineIcon fontSize="small" />,
      run: onDelete,
    });
  }
  return items;
}

export function WikiHeaderMenu(actions: WikiHeaderMenuActions): React.JSX.Element | null {
  const [anchor, setAnchor] = useState<HTMLElement | null>(null);
  const items = itemsOf(actions);
  if (items.length === 0) return null;
  const close = (): void => {
    setAnchor(null);
  };
  return (
    <>
      <IconButton
        color="tertiary"
        aria-label={t('deepwiki.header.more', 'More wiki actions')}
        aria-haspopup="menu"
        onClick={(event) => {
          setAnchor(event.currentTarget);
        }}
        data-testid="wiki-header-menu"
      >
        <MoreVertIcon fontSize="small" />
      </IconButton>
      <Menu anchorEl={anchor} open={anchor !== null} onClose={close}>
        {items.map((item) => (
          <MenuItem
            key={item.testId}
            data-testid={item.testId}
            onClick={() => {
              close();
              item.run();
            }}
          >
            <ListItemIcon>{item.icon}</ListItemIcon>
            <ListItemText>{item.label}</ListItemText>
          </MenuItem>
        ))}
      </Menu>
    </>
  );
}
