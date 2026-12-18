/**
 * The version picker on the header's meta line (issue 3984), replacing the
 * list of manifests that sat above the reader. Options read
 * `Dec 16, 14:02 · 1a2b3c4d`; the newest is labelled "Latest".
 *
 * A version is the whole generation: its manifest (commit, time, page list)
 * and, since issue 3985, its own page text. The note that said versions
 * shared their pages went with that change.
 *
 * "Compare with…" (issue 3994 L2) closes the menu and hands over to the
 * caller, which opens the comparison: it is offered only where there is a
 * second version to compare with.
 */
import { useState } from 'react';

import CheckIcon from '@mui/icons-material/Check';
import CompareArrowsIcon from '@mui/icons-material/CompareArrows';
import Divider from '@mui/material/Divider';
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
  /** Opens the comparison of the selected version with another; absent, no "Compare with…". */
  readonly onCompare?: (() => void) | undefined;
}

function optionText(option: WikiVersionOption): string {
  return option.latest ? t('deepwiki.version.latest', '{{label}} (Latest)', { label: option.label }) : option.label;
}

export function WikiVersionPicker({ options, selectedId, onSelect, onCompare }: WikiVersionPickerProps): React.JSX.Element | null {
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
        {onCompare !== undefined && options.length > 1 ? <Divider /> : null}
        {onCompare !== undefined && options.length > 1 ? (
          <MenuItem
            data-testid="wiki-version-compare"
            onClick={() => {
              setAnchor(null);
              onCompare();
            }}
          >
            <ListItemIcon>
              <CompareArrowsIcon fontSize="small" />
            </ListItemIcon>
            <ListItemText>{t('deepwiki.version.compare', 'Compare with…')}</ListItemText>
          </MenuItem>
        ) : null}
      </Menu>
    </>
  );
}
