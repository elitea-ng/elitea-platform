import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';

import { isEmptyNode } from '@/shared/ui/lib/isEmptyNode';
import { PageToolbar, pageSx, type PageToolbarTabsConfig } from '@/widgets/page-header';

import { tabPanelProps } from '../lib/tabPanelProps';

export interface EditorPageTemplateProps {
  /** The parts of the editor, in the toolbar: a toolkit's Configuration and Indexes. */
  readonly tabs?: PageToolbarTabsConfig | undefined;
  /** The controls of the editor, in the toolbar: the version, export, Save and Discard. With no tabs and no controls there is no toolbar. */
  readonly actions?: ReactNode;
  /** Lines above the form that do not scroll with it: a refused save, where the entity came from. With nothing to say they draw no element at all, not a closed `Collapse`: then the zone takes no space. */
  readonly notices?: ReactNode;
  /** The form, or what the page shows in its place: loading, not found. */
  readonly children: ReactNode;
  /**
   * Where the person tries what they edit: a test chat, a tool run. The page passes nothing (`canRun && …`) when there
   * is nothing to run or no right to run it: the width of the form depends on it, so a component that draws nothing
   * leaves an empty column. The template gives the pane no name: the page passes a `section` with an `aria-label`.
   */
  readonly testPane?: ReactNode;
  /** `half`: as wide as the form, as the agent's chat. `wide`: twice the form, as a toolkit's tool run. One value for a page, also while it has no pane. */
  readonly testPaneSize?: 'half' | 'wide';
  /** The dialogs and messages the page opens. */
  readonly overlays?: ReactNode;
}

/**
 * The page that creates or edits one entity (ADR-0062 stage 3): the frame
 * that today's editors write by hand around `PageToolbar`
 * (`pages/agents/EditApplication.tsx` with its `EditApplicationSplit`,
 * `pages/skills/EditSkill.tsx`, `pages/toolkits/EditToolkit.tsx`,
 * `pages/credentials/CredentialForm.tsx`). The toolbar stays in place. The
 * form and the test pane stand side by side and each scrolls on its own; in a
 * narrow window the pane stands under the form and the page scrolls. The title
 * is the shell's. No screen uses it yet: screens move in stage 5.
 *
 * The form has one place in the tree and one scroll box, so it keeps unsaved
 * text and its scroll offset when the pane comes or goes.
 */
export function EditorPageTemplate({
  tabs,
  actions,
  notices,
  children,
  testPane,
  testPaneSize = 'half',
  overlays,
}: EditorPageTemplateProps): ReactNode {
  const hasToolbar = tabs !== undefined || !isEmptyNode(actions);
  const hasPane = !isEmptyNode(testPane);
  const { pane: paneSx, ...layout } = LAYOUTS[testPaneSize];
  const { body: bodySx, form: formSx } = hasPane ? layout.split : layout.alone;
  return (
    <Box sx={pageSx}>
      {hasToolbar ? <PageToolbar {...(tabs === undefined ? {} : { tabs })} secondaryActions={actions} /> : null}
      <Box sx={noticesSx}>{notices}</Box>
      <Box sx={bodySx} {...tabPanelProps(tabs)}>
        <Box sx={formSx}>{children}</Box>
        {hasPane ? <Box sx={paneSx}>{testPane}</Box> : null}
      </Box>
      {overlays}
    </Box>
  );
}

// The form under it brings its own space on top. `:empty`: a page passes one component for all its notices
// (`EditApplicationNotices.tsx`), and with nothing to say that component draws nothing.
const noticesSx: SxProps<Theme> = { flexShrink: 0, paddingX: 3, paddingTop: 2, '&:empty': { display: 'none' } };

// As high as the free space at least, so a loading circle or "not found" can stand in the middle of it.
const FORM_ROW = 'minmax(min-content, 1fr)';

/**
 * From the breakpoint up the form and the pane stand side by side and each scrolls; under it they are one column
 * that scrolls as one, with a pane of a fixed height. With no pane the same element scrolls, so the form
 * keeps its scroll offset when the pane comes or goes.
 */
function layouts(from: 'md' | 'lg', columns: string) {
  const body = {
    flex: 1,
    minHeight: 0,
    display: 'grid',
    overflowY: { xs: 'auto', [from]: 'hidden' },
    gridTemplateColumns: 'minmax(0, 1fr)',
    gridTemplateRows: { xs: `${FORM_ROW} auto`, [from]: 'minmax(0, 1fr)' },
  } as const satisfies SxProps<Theme>;
  // The space around the form and the pane is inside their scroll boxes, so a box does not cut a focus ring or a
  // label on a field's edge.
  const form = {
    minWidth: 0,
    boxSizing: 'border-box',
    padding: 3,
    overflowY: { xs: 'visible', [from]: 'auto' },
  } as const satisfies SxProps<Theme>;
  return {
    alone: { body, form },
    // Each takes half of the space between them, so `half` gives both the same width.
    split: {
      body: { ...body, gridTemplateColumns: { xs: 'minmax(0, 1fr)', [from]: columns } },
      form: { ...form, paddingBottom: { xs: 1.5, [from]: 3 }, paddingInlineEnd: { xs: 3, [from]: 1.5 } },
    },
    pane: {
      minWidth: 0,
      boxSizing: 'content-box',
      height: { xs: '32rem', [from]: 'auto' },
      minHeight: 0,
      overflowY: 'auto',
      paddingTop: { xs: 1.5, [from]: 3 },
      paddingBottom: 3,
      paddingInlineStart: { xs: 3, [from]: 1.5 },
      paddingInlineEnd: 3,
    },
  } as const;
}

const LAYOUTS = {
  half: layouts('md', 'minmax(0, 1fr) minmax(0, 1fr)'),
  wide: layouts('lg', 'minmax(0, 1fr) minmax(0, 2fr)'),
} as const;
