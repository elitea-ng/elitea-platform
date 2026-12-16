/**
 * The version picker on the header's meta line (issue 3984), replacing the
 * list of manifests that sat above the reader. Options read
 * `Dec 16, 14:02 · 1a2b3c4d`; the newest is labelled "Latest".
 *
 * Versions share their page keys until issue 3985, so the menu says that a
 * version picks the manifest (commit, time, page list), not older page text.
 */
import { useState } from 'react';

import CheckIcon from '@mui/icons-material/Check';
import ExpandMoreIcon from '@mui/icons-material/ExpandMore';
import ListItemIcon from '@mui/material/ListItemIcon';
import ListItemText from '@mui/material/ListItemText';
import Menu from '@mui/material/Menu';
import MenuItem from '@mui/material/MenuItem';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';

import type { WikiVersionOption } from '../lib/wikiVersions';

export interface WikiVersionPickerProps {
  readonly options: readonly WikiVersionOption[];
  readonly selectedId: string | undefined;
  readonly onSelect: (option: WikiVersionOption) => void;
}

function optionText(option: WikiVersionOption): string {
  return option.latest ? t('deepwiki.version.latest', '{{label}} (Latest)', { label: option.label }) : option.label;
}

export function WikiVersionPicker({ options, selectedId, onSelect }: WikiVersionPickerProps): React.JSX.Element | null {
  const [anchor, setAnchor] = useState<HTMLElement | null>(null);
  if (options.length === 0) return null;
  const selected = options.find((option) => option.id === selectedId) ?? options[0];
  return (
    <>
      <BaseBtn
        variant="tertiary"
        size="small"
        aria-haspopup="menu"
        aria-label={t('deepwiki.version.label', 'Version: {{version}}', {
          version: selected ? optionText(selected) : '',
        })}
        endIcon={<ExpandMoreIcon fontSize="small" />}
        onClick={(event: React.MouseEvent<HTMLElement>) => {
          setAnchor(event.currentTarget);
        }}
        data-testid="wiki-version-picker"
      >
        {t('deepwiki.version.button', 'Version')}
      </BaseBtn>
      <Menu
        anchorEl={anchor}
        open={anchor !== null}
        onClose={() => {
          setAnchor(null);
        }}
      >
        {options.map((option) => {
          const current = option.id === selected?.id;
          return (
            <MenuItem
              key={option.id}
              selected={current}
              data-testid="wiki-version-option"
              onClick={() => {
                setAnchor(null);
                onSelect(option);
              }}
            >
              <ListItemIcon>{current ? <CheckIcon fontSize="small" /> : null}</ListItemIcon>
              <ListItemText>{optionText(option)}</ListItemText>
            </MenuItem>
          );
        })}
        {options.length > 1 ? (
          <MenuItem disabled data-testid="wiki-version-note" sx={{ whiteSpace: 'normal', maxWidth: 360 }}>
            <ListItemText
              secondary={t(
                'deepwiki.version.note',
                'A version sets the commit and time shown above. Page text is from the latest generation until versions keep their own pages.',
              )}
            />
          </MenuItem>
        ) : null}
      </Menu>
    </>
  );
}
