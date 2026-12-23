import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';

import { isEmptyNode } from '@/shared/ui/lib/isEmptyNode';
import { PageToolbar, pageSx, type PageToolbarTabsConfig } from '@/widgets/page-header';

import { tabPanelProps } from '../lib/tabPanelProps';

export interface EditorPageTemplateProps {
  /** The parts of the editor, in the toolbar: a toolkit's Configuration and Indexes. */
  readonly tabs?: PageToolbarTabsConfig | undefined;
  /** The controls of the editor, in the toolbar: the version, export, Save and Discard. */
  readonly actions?: ReactNode;
  /** Lines above the form that do not scroll with it: a refused save, where the entity came from. */
  readonly notices?: ReactNode;
  /** The form, or what the page shows in its place: loading, not found. */
  readonly children: ReactNode;
  /** Where the person tries what they edit: a test chat, a tool run. Absent when there is nothing to run or no right to run it. */
  readonly testPane?: ReactNode;
  /** `half`: as wide as the form, as the agent's chat. `wide`: twice the form, as a toolkit's tool run. */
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
 * The form has one place in the tree, so it keeps unsaved text when the pane
 * comes or goes.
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
  const layout = hasPane ? SPLIT[testPaneSize] : ALONE;
  return (
    <Box sx={pageSx}>
      {hasToolbar ? <PageToolbar {...(tabs === undefined ? {} : { tabs })} secondaryActions={actions} /> : null}
      {isEmptyNode(notices) ? null : <Box sx={noticesSx}>{notices}</Box>}
      <Box sx={layout.body} {...tabPanelProps(tabs)}>
        <Box sx={layout.form}>{children}</Box>
        {hasPane ? <Box sx={layout.pane}>{testPane}</Box> : null}
      </Box>
      {overlays}
    </Box>
  );
}

// The form under it brings its own space on top.
const noticesSx: SxProps<Theme> = { flexShrink: 0, paddingX: 3, paddingTop: 2 };

const bodySx = { flex: 1, minHeight: 0, display: 'grid' } as const satisfies SxProps<Theme>;

// As high as the free space at least, so a loading circle or "not found" can stand in the middle of it.
const FORM_ROW = 'minmax(min-content, 1fr)';

const formSx = { minWidth: 0, boxSizing: 'border-box', padding: 3 } as const satisfies SxProps<Theme>;

const ALONE = {
  body: { ...bodySx, overflowY: 'auto', gridTemplateColumns: 'minmax(0, 1fr)', gridTemplateRows: FORM_ROW },
  form: formSx,
  pane: {},
} as const satisfies Record<'body' | 'form' | 'pane', SxProps<Theme>>;

/** Side by side from the breakpoint up; under it one column that scrolls as one, with a pane of a fixed height. */
function split(from: 'md' | 'lg', columns: string) {
  return {
    body: {
      ...bodySx,
      overflowY: { xs: 'auto', [from]: 'hidden' },
      gridTemplateColumns: { xs: 'minmax(0, 1fr)', [from]: columns },
      gridTemplateRows: { xs: `${FORM_ROW} auto`, [from]: 'minmax(0, 1fr)' },
    },
    // The space around the form is inside its scroll box, so the box does not cut a focus ring or a label on a field's edge.
    form: { ...formSx, overflowY: { xs: 'visible', [from]: 'auto' } },
    pane: {
      minWidth: 0,
      boxSizing: 'content-box',
      height: { xs: '32rem', [from]: 'auto' },
      minHeight: 0,
      overflowY: 'auto',
      paddingTop: { xs: 0, [from]: 3 },
      paddingBottom: 3,
      paddingInlineStart: { xs: 3, [from]: 0 },
      paddingInlineEnd: 3,
    },
  } as const satisfies Record<'body' | 'form' | 'pane', SxProps<Theme>>;
}

const SPLIT = {
  half: split('md', 'minmax(0, 1fr) minmax(0, 1fr)'),
  wide: split('lg', 'minmax(0, 1fr) minmax(0, 2fr)'),
} as const;
