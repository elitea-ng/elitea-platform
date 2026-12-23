import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Paper from '@mui/material/Paper';
import type { SxProps, Theme } from '@mui/material/styles';

import { isEmptyNode } from '@/shared/ui/lib/isEmptyNode';
import { DrawerPageHeader, type DrawerPageHeaderSlotProps } from '@/shared/ui/settings/DrawerPageHeader';

type HeaderAddButton = NonNullable<DrawerPageHeaderSlotProps['addButton']>;

export interface SettingsPageTemplateProps {
  /** The section's name. The shell draws it in its title row; a page outside a shell draws it itself. */
  readonly title: string;
  readonly search?: DrawerPageHeaderSlotProps['searchInput'] | undefined;
  /**
   * The round "add" button. Absent for a person who may not create. The header
   * draws no disabled state and no tour mark, so the type takes neither.
   */
  readonly addButton?: Pick<HeaderAddButton, 'onAdd' | 'tooltip'> | undefined;
  /** Other controls of the header row, between the search and the add button. */
  readonly actions?: ReactNode;
  /** Lines above the content that do not scroll with it: a notice, a filter row. */
  readonly notices?: ReactNode;
  /** A table or form sections, or what the page shows in their place: loading, empty, an error. */
  readonly children: ReactNode;
  /** The dialogs and messages the page opens. */
  readonly overlays?: ReactNode;
}

/**
 * One section of Settings (ADR-0062 stage 3): the frame that the settings
 * pages write by hand around `DrawerPageHeader` (`pages/settings/Webhooks.tsx`,
 * `Secrets.tsx`, `Devices.tsx`). The header row stays in place and the content
 * scrolls. No screen uses it yet: screens move in stage 5.
 */
export function SettingsPageTemplate({
  title,
  search,
  addButton,
  actions,
  notices,
  children,
  overlays,
}: SettingsPageTemplateProps): ReactNode {
  return (
    <Paper elevation={0} sx={pageSx}>
      <DrawerPageHeader
        title={title}
        showSearchInput={search !== undefined}
        showAddButton={addButton !== undefined}
        // The header keeps its row for any content that is not `undefined`, also for a `false` that draws nothing.
        extraContent={isEmptyNode(actions) ? undefined : actions}
        slotProps={{
          ...(search === undefined ? {} : { searchInput: search }),
          ...(addButton === undefined ? {} : { addButton }),
        }}
      />
      {isEmptyNode(notices) ? null : <Box sx={noticesSx}>{notices}</Box>}
      <Box sx={contentSx}>{children}</Box>
      {overlays}
    </Paper>
  );
}

const pageSx: SxProps<Theme> = (theme: Theme) => ({
  display: 'flex',
  flexDirection: 'column',
  height: '100%',
  overflow: 'hidden',
  borderRadius: theme.vars.shape.radiusSm,
});

const noticesSx: SxProps<Theme> = { flexShrink: 0, paddingX: 3, paddingY: 1.5 };

// A block that asks for the free height gets it (an empty state stands in the
// middle), and no block is lower than its content: the zone scrolls. Without
// that floor a `GridTable` (`flex: 1`, `minHeight: 0`) above taller blocks
// shrinks to nothing. `&&` wins over the block's own `minHeight`.
// In a shell, a page with no search and no buttons has no header row. Its
// content is then the first block of the page and needs its own space on top.
const contentSx: SxProps<Theme> = {
  flex: 1,
  minHeight: 0,
  overflow: 'auto',
  display: 'flex',
  flexDirection: 'column',
  gap: 3,
  paddingX: 3,
  paddingBottom: 3,
  '&:first-of-type': { paddingTop: 2 },
  '&& > *': { minHeight: 'max-content' },
};
