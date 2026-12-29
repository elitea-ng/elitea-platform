import { useMemo, useState, type ReactNode } from 'react';

import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, waitFor, within } from 'storybook/test';

import RefreshOutlinedIcon from '@mui/icons-material/RefreshOutlined';
import SettingsOutlinedIcon from '@mui/icons-material/SettingsOutlined';
import Box from '@mui/material/Box';
import Breadcrumbs from '@mui/material/Breadcrumbs';
import IconButton from '@mui/material/IconButton';
import Typography from '@mui/material/Typography';

import { SidePanelSlotProvider, type SidePanelSlot } from '@/shared/desktop/inspectorSlot';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BaseTab } from '@/shared/ui/BaseTab';
import { BaseTabs } from '@/shared/ui/BaseTabs';
import { BasicAccordion } from '@/shared/ui/BasicAccordion';
import { PageChromeProvider, PageCrumbFallback, usePageCrumbs, useShellCrumbs } from '@/shared/ui/page-chrome';
import { PageFrame, PageHeader } from '@/shared/ui/page-frame';
import { ResizableDrawer, ResizableDrawerBody, ResizableDrawerHeader } from '@/shared/ui/ResizableDrawer';
import { SidePanelTab } from '@/shared/ui/side-panel';
import { StyledAccordion } from '@/shared/ui/StyledAccordion';
import { StyledAccordionDetails } from '@/shared/ui/StyledAccordionDetails';
import { StyledAccordionSummary } from '@/shared/ui/StyledAccordionSummary';
import { StyledExpandMoreIcon } from '@/shared/ui/StyledExpandMoreIcon';
import { cellOf, expectDrawn, lookOf } from '@/test/foundation/look';
import { OverlayFrame } from '@/test/foundation/OverlayFrame';
import {
  ElementPage,
  Example,
  POINTER_STATES,
  REPEATED_LANDMARKS,
  Schemes,
  StateGrid,
  type StateGridRow,
} from '@/test/foundation/Page';

/** The parts that give a page its shape: its frame, a panel beside it, tabs and folding sections. */
const meta = {
  title: 'Foundation/Page and layout',
  parameters: { a11y: { test: 'error' }, layout: 'fullscreen' },
} satisfies Meta;

export default meta;
type Story = StoryObj<typeof meta>;

const noop = () => undefined;
const DESCRIPTION = 'Prepares reports from project documents.';

const CREATE = <BaseBtn variant="contained">Create agent</BaseBtn>;
const HEADERS = [
  { label: 'PageHeader · title only', props: {} },
  { label: 'PageHeader · with a subtitle', props: { subtitle: 'Assistants for working with project documents.' } },
  {
    label: 'PageHeader · with actions',
    props: { subtitle: 'Assistants for working with project documents.', actions: CREATE },
  },
] as const;
const HEADER_ACTION: readonly StateGridRow[] = [{ label: 'Create agent', cell: () => CREATE }];

/** A page that gives its title to the shell, and the row of the shell that shows it. */
function PageInAShell(): ReactNode {
  usePageCrumbs([{ label: 'Analyst' }]);
  const crumbs = useShellCrumbs();
  return (
    <PageFrame>
      <Breadcrumbs aria-label="Breadcrumbs">
        <Typography variant="bodyMedium">Agents</Typography>
        {crumbs.map(({ label }) => (
          <Typography key={label} variant="bodyMedium">
            {label}
          </Typography>
        ))}
      </Breadcrumbs>
      <PageCrumbFallback title="Analyst" />
      <Typography variant="bodyMedium">{DESCRIPTION}</Typography>
    </PageFrame>
  );
}

export const PageFrameAndHeaderPage: Story = {
  name: 'Page frame and header',
  parameters: REPEATED_LANDMARKS,
  render: () => (
    <ElementPage
      title="Page frame and header"
      component="PageFrame, PageHeader, PageChromeProvider"
      about="The frame of a page: its title, subtitle and actions."
    >
      <Schemes>
        {HEADERS.map(({ label, props }) => (
          <Example key={label} label={label}>
            <Box sx={{ height: 240, minWidth: 560, border: 1, borderColor: 'divider' }}>
              <PageFrame>
                <PageHeader title="Agents" {...props} />
                <Typography variant="bodyMedium">Analyst · updated 12 Dec 2026</Typography>
              </PageFrame>
            </Box>
          </Example>
        ))}
        <Example label="PageCrumbFallback · no shell, the page draws its title">
          <PageFrame>
            <PageCrumbFallback title="Analyst" />
            <Typography variant="bodyMedium">{DESCRIPTION}</Typography>
          </PageFrame>
        </Example>
        <Example label="PageChromeProvider · in a shell, the title is in its row">
          <PageChromeProvider>
            <PageInAShell />
          </PageChromeProvider>
        </Example>
        <Example label="Action in the header">
          <StateGrid states={POINTER_STATES} rows={HEADER_ACTION} />
        </Example>
      </Schemes>
    </ElementPage>
  ),
  // «Analyst» is a heading only where no shell draws it: once in each half.
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await waitFor(() => expect(canvas.getAllByRole('heading', { name: 'Analyst' })).toHaveLength(2));
    await expect(canvas.getAllByRole('heading', { name: 'Agents' })).toHaveLength(2 * HEADERS.length);
  },
};

interface Panel {
  readonly label: string;
  readonly modal?: boolean;
  readonly width: { width: string } | { initialWidth: number; minWidth: number; maxWidth: number };
  readonly header: ReactNode;
  readonly body: ReactNode;
}

/** The content of a tab, put into the panel by the page through the slot of the shell. */
function FiltersFromThePage(): ReactNode {
  const [node, setNode] = useState<HTMLElement | null>(null);
  const slot = useMemo<SidePanelSlot>(
    () => ({ register: () => noop, show: noop, targets: node ? new Map([['filters', { node }]]) : new Map() }),
    [node],
  );
  return (
    <SidePanelSlotProvider value={slot}>
      <div ref={setNode} />
      <SidePanelTab id="filters" title="Filters" subject="Agents">
        <Typography variant="bodyMedium" component="p">
          Status: published
        </Typography>
        <Typography variant="bodySmall" component="p">
          Author: Anna Smirnova
        </Typography>
      </SidePanelTab>
    </SidePanelSlotProvider>
  );
}

const PANEL_TEXT = <Typography variant="bodyMedium">{DESCRIPTION}</Typography>;
const REFRESH = (
  <IconButton aria-label="Refresh">
    <RefreshOutlinedIcon />
  </IconButton>
);
const FIXED = { width: '18rem' };
const PANELS: readonly Panel[] = [
  {
    label: 'Fixed width',
    width: FIXED,
    header: <ResizableDrawerHeader title="Analyst" onClose={noop} />,
    body: PANEL_TEXT,
  },
  {
    label: 'Resizable',
    width: { initialWidth: 280, minWidth: 220, maxWidth: 288 },
    header: <ResizableDrawerHeader title="Analyst" onClose={noop} />,
    body: PANEL_TEXT,
  },
  {
    label: 'Over the page',
    modal: true,
    width: FIXED,
    header: <ResizableDrawerHeader title="Analyst" subtitle="Updated 12 Dec 2026" actions={REFRESH} onClose={noop} />,
    body: PANEL_TEXT,
  },
  {
    label: 'SidePanelTab',
    width: FIXED,
    header: <ResizableDrawerHeader title="Filters" onClose={noop} />,
    body: <FiltersFromThePage />,
  },
];

const PANEL_ROWS: readonly StateGridRow[] = PANELS.map(({ label, modal = false, width, header, body }) => ({
  label,
  target: '[aria-label="Close"]',
  cell: () => (
    <OverlayFrame sx={{ width: 292, height: 260, overflow: 'hidden', border: 1, borderColor: 'divider' }}>
      <Typography variant="bodyMedium" sx={{ p: 2 }}>
        Agents
      </Typography>
      <ResizableDrawer open onClose={noop} modal={modal} aria-label="Agent details" {...width}>
        {header}
        <ResizableDrawerBody>{body}</ResizableDrawerBody>
      </ResizableDrawer>
    </OverlayFrame>
  ),
}));

export const SidePanelPage: Story = {
  name: 'Side panel',
  parameters: REPEATED_LANDMARKS,
  render: () => (
    <ElementPage
      title="Side panel"
      component="ResizableDrawer, SidePanelTab"
      about="Details or settings next to the page content."
    >
      <Schemes>
        {PANEL_ROWS.map((row) => (
          <Example key={row.label} label={`${row.label} · states of the close button`}>
            <StateGrid states={POINTER_STATES} rows={[row]} />
          </Example>
        ))}
      </Schemes>
    </ElementPage>
  ),
  // Each panel stands at the end edge of its own cell, and the page puts its filters into the last one.
  play: async ({ canvasElement }) => {
    for (const { label, modal } of PANELS) {
      const cell = cellOf(canvasElement, label, 'default');
      const panel = await within(cell).findByRole(modal ? 'dialog' : 'region', { name: 'Agent details' });
      await waitFor(async () => {
        const [outer, inner] = [cell.firstElementChild, panel].map((element) => element?.getBoundingClientRect());
        await expect(inner?.right, label).toBeCloseTo((outer?.right ?? 0) - 1, 0);
        await expect(inner?.top, label).toBeCloseTo((outer?.top ?? 0) + 1, 0);
      });
      await expectDrawn(canvasElement, label, ['hover']);
    }
    await within(cellOf(canvasElement, 'SidePanelTab', 'default')).findByText('Status: published');
  },
};

const TAB_FORMS = [
  { form: 'Text', props: { label: 'Settings' } },
  { form: 'Icon and text', props: { label: 'Settings', icon: <SettingsOutlinedIcon /> } },
  { form: 'Icon only', props: { 'aria-label': 'Settings', icon: <SettingsOutlinedIcon /> } },
] as const;

const TAB_ROWS: readonly StateGridRow[] = TAB_FORMS.flatMap(({ form, props }) =>
  [false, true].map((selected) => ({
    label: `${form} · ${selected ? 'selected' : 'not selected'}`,
    cell: (state) => (
      <BaseTabs value={selected ? 0 : false} aria-label="Agent sections">
        <BaseTab value={0} iconPosition="start" disabled={state === 'disabled'} {...props} />
      </BaseTabs>
    ),
  })),
);

export const TabsPage: Story = {
  name: 'Tabs',
  render: () => (
    <ElementPage title="Tabs" component="BaseTabs, BaseTab" about="Switches between views of the same object.">
      <Schemes>
        <StateGrid states={[...POINTER_STATES, 'disabled']} rows={TAB_ROWS} />
      </Schemes>
    </ElementPage>
  ),
  // The selected tab does not look like the other one, and a disabled tab has a look of its own.
  play: async ({ canvasElement }) => {
    for (const { form } of TAB_FORMS) {
      await expectDrawn(canvasElement, `${form} · not selected`, ['hover', 'disabled']);
      await expect(lookOf(canvasElement, `${form} · selected`, 'default'), form).not.toBe(
        lookOf(canvasElement, `${form} · not selected`, 'default'),
      );
    }
  },
};

const ACCORDIONS = [
  { label: 'Arrow at the start', props: { showMode: 'left' } },
  { label: 'Arrow at the end', props: { showMode: 'right' } },
  { label: 'Not uppercase', props: { showMode: 'left', uppercase: false } },
  { label: 'With an action', props: { showMode: 'left' }, action: REFRESH },
] as const;
const FOLDED = 'Access to project documents is on.';

let copies = 0;

/** `BasicAccordion` numbers its ids from 0 each time, so each copy on the page takes ids of its own. */
function ownIds(root: HTMLElement | null): void {
  root?.querySelectorAll<HTMLElement>('[aria-controls]').forEach((summary) => {
    const panel = root.querySelector<HTMLElement>(`#${CSS.escape(summary.getAttribute('aria-controls') ?? '')}`);
    if (!panel || summary.id.startsWith('own-')) return;
    copies += 1;
    const id = `own-${copies}`;
    summary.id = `${id}-header`;
    panel.id = `${id}-panel`;
    summary.setAttribute('aria-controls', panel.id);
    panel.setAttribute('aria-labelledby', summary.id);
  });
}

const accordionRows = (expanded: boolean): readonly StateGridRow[] =>
  ACCORDIONS.map(({ label, props, ...rest }) => ({
    label: `${label} · ${expanded ? 'expanded' : 'collapsed'}`,
    cell: () => (
      <Box ref={ownIds} sx={{ width: 260 }}>
        <BasicAccordion
          {...props}
          defaultExpanded={expanded}
          items={[
            { title: 'Agent settings', content: FOLDED, ...('action' in rest ? { summaryAction: rest.action } : {}) },
          ]}
        />
      </Box>
    ),
  }));
const COLLAPSED_ROWS = accordionRows(false);
const EXPANDED_ROWS = accordionRows(true);

const DISABLED_ROWS: readonly StateGridRow[] = [
  {
    label: 'Disabled',
    cell: (state) => (
      <Box sx={{ width: 260 }}>
        <StyledAccordion disabled expanded={state === 'expanded'}>
          <StyledAccordionSummary expandIcon={<StyledExpandMoreIcon sx={{ width: '1rem', height: '1rem' }} />}>
            <Typography variant="subtitle">Agent settings</Typography>
          </StyledAccordionSummary>
          <StyledAccordionDetails>{FOLDED}</StyledAccordionDetails>
        </StyledAccordion>
      </Box>
    ),
  },
];

export const AccordionPage: Story = {
  name: 'Accordion',
  parameters: REPEATED_LANDMARKS,
  render: () => (
    <ElementPage
      title="Accordion"
      component="BasicAccordion, StyledAccordion"
      about="Hides secondary content until it is needed."
    >
      <Schemes>
        <Example label="BasicAccordion · collapsed">
          <StateGrid states={POINTER_STATES} rows={COLLAPSED_ROWS} />
        </Example>
        <Example label="BasicAccordion · expanded">
          <StateGrid states={POINTER_STATES} rows={EXPANDED_ROWS} />
        </Example>
        <Example label="StyledAccordion · disabled">
          <StateGrid states={['collapsed', 'expanded']} rows={DISABLED_ROWS} />
        </Example>
      </Schemes>
    </ElementPage>
  ),
  // The content shows in an expanded section only.
  play: async ({ canvasElement }) => {
    for (const { label } of ACCORDIONS) {
      const textIn = (fold: string) => within(cellOf(canvasElement, `${label} · ${fold}`, 'default')).getByText(FOLDED);
      await waitFor(() => expect(textIn('expanded'), label).toBeVisible());
      await expect(textIn('collapsed'), label).not.toBeVisible();
    }
  },
};
