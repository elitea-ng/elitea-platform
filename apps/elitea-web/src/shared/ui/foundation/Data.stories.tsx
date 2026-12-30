import { useState, type ReactElement, type ReactNode } from 'react';

import type { Meta, StoryObj } from '@storybook/react-vite';
import { marked, type MarkedToken } from 'marked';
import { expect, waitFor, within } from 'storybook/test';

import NotificationsOutlinedIcon from '@mui/icons-material/NotificationsOutlined';
import SmartToyOutlinedIcon from '@mui/icons-material/SmartToyOutlined';
import Badge, { badgeClasses } from '@mui/material/Badge';
import Box from '@mui/material/Box';
import ButtonBase from '@mui/material/ButtonBase';
import Chip from '@mui/material/Chip';
import IconButton from '@mui/material/IconButton';
import Paper from '@mui/material/Paper';
import Typography from '@mui/material/Typography';

import { Avatar } from '@/shared/ui/avatar';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { Card } from '@/shared/ui/card';
import {
  GridTable,
  GridTableBody,
  GridTableHeader,
  GridTableRow,
  type GridTableColumn,
  type GridTableSort,
} from '@/shared/ui/grid-table';
import { HeadingChip } from '@/shared/ui/HeadingChip';
import { AttentionIcon } from '@/shared/ui/icons/attention-icon';
import { RemoveIcon } from '@/shared/ui/icons/remove-icon';
import { SuccessIcon } from '@/shared/ui/icons/success-icon';
import { ListRow, ListRows } from '@/shared/ui/list-row';
import { StatusChip, StatusDot, type StatusTone } from '@/shared/ui/status-chip';
import { Token } from '@/shared/ui/Token';
import { cellOf, expectDrawn, lookOf } from '@/test/foundation/look';
import {
  cellSelector,
  ElementPage,
  Example,
  POINTER_STATES,
  Schemes,
  StateGrid,
  type StateGridRow,
} from '@/test/foundation/Page';

/** The parts that show records: a table, a list, cards, and the small marks on them. */
const meta = {
  title: 'Foundation/Data',
  parameters: { a11y: { test: 'error' }, layout: 'fullscreen' },
} satisfies Meta;

export default meta;
type Story = StoryObj<typeof meta>;

const noop = () => undefined;

interface Agent {
  readonly id: string;
  readonly name: string;
  readonly updated: string;
}
const AGENTS: readonly Agent[] = [
  { id: 'code', name: 'Code review', updated: '12 Dec 2026' },
  { id: 'docs', name: 'Documentation editor', updated: '10 Dec 2026' },
  { id: 'release', name: 'Release assistant', updated: '11 Dec 2026' },
];
const COLUMNS: GridTableColumn<Agent>[] = [
  { field: 'name', label: 'Agent name', sortable: true },
  { field: 'updated', label: 'Updated' },
];

interface AgentTableProps {
  readonly agents?: readonly Agent[];
  readonly direction?: GridTableSort['direction'];
  readonly selectable?: boolean;
  readonly width?: number;
}

/** A table that sorts by name and selects rows, as a list page does. */
function AgentTable({
  agents = AGENTS,
  direction = 'asc',
  selectable = true,
  width = 560,
}: AgentTableProps): ReactNode {
  const [sort, setSort] = useState<GridTableSort>({ field: 'name', direction });
  const [selected, setSelected] = useState<readonly string[]>(['code']);
  const rows = agents.toSorted((a, b) => a.name.localeCompare(b.name, 'en') * (sort.direction === 'asc' ? 1 : -1));
  const template = `${selectable ? '2.5rem ' : ''}minmax(0, 1fr) 7rem`;
  const toggle = (id: string) =>
    setSelected((ids) => (ids.includes(id) ? ids.filter((other) => other !== id) : [...ids, id]));
  const all = selected.length === rows.length;
  const selectAll = {
    checked: all,
    indeterminate: selected.length > 0 && !all,
    label: 'Select all agents',
    onChange: () => setSelected(all ? [] : rows.map(({ id }) => id)),
  };
  return (
    <Box sx={{ width }}>
      <GridTable>
        <GridTableHeader
          columns={COLUMNS}
          gridTemplateColumns={template}
          sort={sort}
          onSort={(field) => setSort({ field, direction: sort.direction === 'asc' ? 'desc' : 'asc' })}
          selectAll={selectable ? selectAll : undefined}
        />
        <GridTableBody>
          {rows.map((row) => (
            <GridTableRow
              key={row.id}
              row={row}
              columns={COLUMNS}
              gridTemplateColumns={template}
              onClick={noop}
              select={
                selectable
                  ? {
                      checked: selected.includes(row.id),
                      label: `Select: ${row.name}`,
                      onChange: () => toggle(row.id),
                    }
                  : undefined
              }
            />
          ))}
        </GridTableBody>
      </GridTable>
    </Box>
  );
}

const ONE_AGENT = AGENTS.slice(0, 1);
const TABLE_ROWS: readonly StateGridRow[] = [
  { label: 'heading', target: 'thead button', selectable: false },
  { label: 'row', target: 'tbody tr', selectable: false },
  { label: 'selected row', target: 'tbody tr', selectable: true },
].map(({ label, target, selectable }) => ({
  label,
  target,
  cell: () => <AgentTable agents={ONE_AGENT} selectable={selectable} width={280} />,
}));

export const TablePage: Story = {
  name: 'Table',
  render: () => (
    <ElementPage
      title="Table"
      component="GridTable"
      about="Records with several attributes to compare, sort and select."
    >
      <Schemes>
        <Example label="GridTable · one row selected, sorted up">
          <AgentTable />
        </Example>
        <Example label="GridTable · no selection, sorted down">
          <AgentTable direction="desc" selectable={false} />
        </Example>
        <Example label="GridTable · states of a heading and of a row">
          <StateGrid states={POINTER_STATES} rows={TABLE_ROWS} />
        </Example>
        <Example label="GridTable · empty">
          <GridTable isEmpty emptyMessage="No agents found">
            {null}
          </GridTable>
        </Example>
        <Example label="GridTable · loading">
          <GridTable isLoading loadingMessage="Loading agents…">
            {null}
          </GridTable>
        </Example>
      </Schemes>
    </ElementPage>
  ),
  // The first table goes up by name and the second one down, and the row under the pointer has its look.
  play: async ({ canvasElement }) => {
    const tables = within(canvasElement).getAllByRole('table');
    const namesIn = (table: HTMLElement | undefined) =>
      AGENTS.map(({ name }) => name).toSorted(
        (a, b) => (table?.textContent.indexOf(a) ?? 0) - (table?.textContent.indexOf(b) ?? 0),
      );
    const up = ['Code review', 'Documentation editor', 'Release assistant'];
    await expect(namesIn(tables[0])).toEqual(up);
    await expect(namesIn(tables[2])).toEqual(up.toReversed());
    await expectDrawn(canvasElement, 'row', ['hover', 'keyboard focus']);
    await expectDrawn(canvasElement, 'selected row', ['keyboard focus']);
    // The plate alone: the checkbox of the selected row makes the two cells differ in any case.
    const plateOf = (row: string) =>
      getComputedStyle(cellOf(canvasElement, row, 'hover').querySelector('tbody tr') as Element, '::before').backgroundColor;
    await expect(plateOf('selected row')).not.toBe(plateOf('row'));
  },
};

const NOTIFY = (
  <IconButton size="small" aria-label="Notifications">
    <NotificationsOutlinedIcon fontSize="small" />
  </IconButton>
);
const LIST_ROWS: readonly StateGridRow[] = [
  { label: 'text', props: {} },
  { label: 'icon and count', props: { start: <SmartToyOutlinedIcon fontSize="small" />, end: '12' } },
  { label: 'second line', props: { secondary: 'Updated 12 Dec 2026' } },
  { label: 'selected', props: { selected: true } },
  { label: 'with an action', props: { actions: NOTIFY } },
  { label: 'dense', dense: true, props: {} },
].map(({ label, dense, props }) => ({
  label,
  cell: (state) => (
    <Box sx={{ width: 220 }}>
      <ListRows aria-label={`${label}, ${state}`} dense={dense}>
        <ListRow primary="Code review" onClick={noop} disabled={state === 'disabled'} {...props} />
      </ListRows>
    </Box>
  ),
}));

export const ListRowPage: Story = {
  name: 'List row',
  render: () => (
    <ElementPage
      title="List row"
      component="ListRow, ListRows"
      about="One row of a plain list, static or clickable, with optional controls after it."
    >
      <Schemes>
        <Example label="ListRow · variants and states">
          <StateGrid states={[...POINTER_STATES, 'disabled']} rows={LIST_ROWS} />
        </Example>
        <Example label="ListRows · one row selected, one disabled">
          <Box sx={{ width: 360 }}>
            <ListRows aria-label="Agents">
              <ListRow primary="Code review" selected onClick={noop} />
              <ListRow primary="Meeting summary" onClick={noop} />
              <ListRow primary="Document search" onClick={noop} />
              <ListRow primary="Archive" disabled onClick={noop} />
            </ListRows>
          </Box>
        </Example>
        <Example label="ListRows · framed, two rows selected">
          <Box sx={{ width: 360 }}>
            <ListRows framed aria-label="Runs">
              <ListRow primary="Invoice check" secondary="Updated 12 Dec 2026" selected onClick={noop} />
              <ListRow primary="Release notes" secondary="Updated 11 Dec 2026" selected onClick={noop} />
              <ListRow primary="Weekly report" secondary="Updated 10 Dec 2026" onClick={noop} />
            </ListRows>
          </Box>
        </Example>
        <Example label="ListRows · rows are links">
          <Box sx={{ width: 360 }}>
            <ListRows aria-label="Chats">
              <ListRow primary="Release plan" href="#release-plan" selected />
              <ListRow primary="Invoice triage" href="#invoice-triage" />
            </ListRows>
          </Box>
        </Example>
        <Example label="ListRows · not clickable">
          <Box sx={{ width: 360 }}>
            <ListRows aria-label="Files">
              <ListRow primary="Project plan.docx" secondary="Updated 12 Dec 2026" end="24 KB" />
              <ListRow primary="Budget.xlsx" secondary="Updated 10 Dec 2026" end="18 KB" />
            </ListRows>
          </Box>
        </Example>
      </Schemes>
    </ElementPage>
  ),
  // Hover, focus and disabled are drawn, and a selected row does not look like the others.
  play: async ({ canvasElement }) => {
    await expectDrawn(canvasElement, 'text', ['hover', 'keyboard focus', 'disabled']);
    await expect(lookOf(canvasElement, 'selected', 'default')).not.toBe(lookOf(canvasElement, 'text', 'default'));
  },
};

const CARD_ROWS: readonly StateGridRow[] = [
  {
    label: 'interactive',
    cell: (state) => {
      const flags = { selected: state === 'selected', disabled: state === 'disabled' };
      return (
        <Card interactive {...flags} focusTarget="[data-card-open]" size={{ width: '10.5rem' }}>
          <ButtonBase data-card-open disableRipple disabled={flags.disabled} aria-pressed={flags.selected}>
            <Typography component="span" variant="headingSmall">
              Code review
            </Typography>
          </ButtonBase>
          <Typography variant="bodyMedium">Reviews changes before publishing.</Typography>
        </Card>
      );
    },
  },
];
const GAPS = { 'gap: 0': 0, 'gap: 0.5': 0.5, 'gap: 1': 1, 'gap: 1.5': 1.5, 'gap: 2': 2 } as const;
const SPACED_CARDS: readonly StateGridRow[] = ([0, 1.5, 2] as const).map((padding) => ({
  label: `padding: ${padding}`,
  cell: (state) => (
    <Card padding={padding} gap={GAPS[state as keyof typeof GAPS]} size={{ width: '11rem' }}>
      <Typography variant="headingSmall">Code review</Typography>
      <Typography variant="bodyMedium">Reviews changes.</Typography>
    </Card>
  ),
}));
const PAPER_TEXT = 'Code review agent';
const ELEVATIONS: readonly StateGridRow[] = Array.from({ length: 25 }, (_, elevation) => ({
  label: `elevation: ${elevation}`,
  cell: () => (
    <Paper elevation={elevation} sx={{ width: 280, p: 2 }}>
      {PAPER_TEXT}
    </Paper>
  ),
}));
const PAPERS: readonly StateGridRow[] = (['elevation', 'outlined'] as const).map((variant) => ({
  label: variant,
  cell: (state) => (
    <Paper variant={variant} square={state === 'square'} sx={{ width: 230, p: 2 }}>
      {PAPER_TEXT}
    </Paper>
  ),
}));

export const CardPage: Story = {
  name: 'Card',
  // A disabled card has no contrast to keep (WCAG 1.4.3). axe knows a disabled button, not the text beside it.
  parameters: { a11y: { context: { exclude: [cellSelector('interactive', 'disabled')] } } },
  render: () => (
    <ElementPage
      title="Card"
      component="Card, Paper (MUI)"
      about="A block of related content; interactive when the whole card opens something."
    >
      <Schemes>
        <Example label="Card · interactive">
          <StateGrid states={[...POINTER_STATES, 'selected', 'disabled']} rows={CARD_ROWS} />
        </Example>
        <Example label="Card · static, every padding and gap">
          <StateGrid states={Object.keys(GAPS)} rows={SPACED_CARDS} />
        </Example>
        <Example label="Card · fixed height, with an action at its end">
          <Box sx={{ width: 560 }}>
            <Card component="article" size={{ width: '100%', height: '12rem' }}>
              <Typography variant="headingSmall">Code review</Typography>
              <Typography variant="bodyMedium">Reviews changes before publishing.</Typography>
              <Box sx={{ mt: 'auto' }}>
                <BaseBtn variant="secondary">Configure</BaseBtn>
              </Box>
            </Card>
          </Box>
        </Example>
        <Example label="Paper · every elevation">
          <StateGrid states={['surface']} rows={ELEVATIONS} />
        </Example>
        <Example label="Paper · outlined and square corners">
          <StateGrid states={['rounded', 'square']} rows={PAPERS} />
        </Example>
      </Schemes>
    </ElementPage>
  ),
  // Each state of an interactive card has a look of its own.
  play: async ({ canvasElement }) => {
    await expectDrawn(canvasElement, 'interactive', ['hover', 'keyboard focus', 'selected', 'disabled']);
  },
};

interface ToneSample {
  readonly tone: StatusTone;
  readonly label: string;
  /** The icon that `StatusChip.stories.tsx` gives the tone; info has none there. */
  readonly icon?: ReactElement;
}
const TONES: readonly ToneSample[] = [
  { tone: 'success', label: 'Published', icon: <SuccessIcon /> },
  { tone: 'warning', label: 'Needs review', icon: <AttentionIcon /> },
  { tone: 'danger', label: 'Error', icon: <RemoveIcon /> },
  { tone: 'info', label: 'Queued' },
  { tone: 'neutral', label: 'Stopped', icon: <RemoveIcon /> },
];
const STATUS_FORMS = {
  label: { variant: 'label' },
  'label · muted': { variant: 'label', muted: true },
  chip: { variant: 'chip' },
  text: { variant: 'text' },
  icon: { variant: 'icon' },
} as const;
const statusRows = (samples: readonly ToneSample[], mark: 'dot' | 'icon'): readonly StateGridRow[] =>
  samples.map(({ tone, label, icon }) => ({
    label: `${tone} · ${mark}`,
    cell: (state) => (
      <StatusChip
        tone={tone}
        label={label}
        {...(mark === 'icon' ? { icon } : {})}
        {...STATUS_FORMS[state as keyof typeof STATUS_FORMS]}
      />
    ),
  }));
const DOT_STATUSES = statusRows(TONES, 'dot');
const ICON_STATUSES = statusRows(
  TONES.filter(({ icon }) => icon),
  'icon',
);
const DOTS: readonly StateGridRow[] = TONES.map(({ tone }) => ({ label: tone, cell: () => <StatusDot tone={tone} /> }));

export const StatusPage: Story = {
  name: 'Status',
  render: () => (
    <ElementPage
      title="Status"
      component="StatusChip, StatusDot"
      about="The state of an object, by tone: a chip with the word, or the word with an icon or a dot."
    >
      <Schemes>
        <Example label="StatusChip · no icon: a dot, and in a chip only the word">
          <StateGrid states={Object.keys(STATUS_FORMS)} rows={DOT_STATUSES} />
        </Example>
        <Example label="StatusChip · with an icon">
          <StateGrid states={Object.keys(STATUS_FORMS)} rows={ICON_STATUSES} />
        </Example>
        <Example label="StatusDot">
          <StateGrid states={['dot']} rows={DOTS} />
        </Example>
      </Schemes>
    </ElementPage>
  ),
  // The five tones are five colours, a chip has no dot, and a problem does not get the icon of a success.
  play: async ({ canvasElement }) => {
    await expect(cellOf(canvasElement, 'success · dot', 'chip').querySelector('[aria-hidden="true"]')).toBeNull();
    const looks = TONES.map(({ tone }) => lookOf(canvasElement, tone, 'dot'));
    await expect(new Set(looks).size).toBe(TONES.length);
    const icons = ['success', 'warning', 'danger'].map(
      (tone) => cellOf(canvasElement, `${tone} · icon`, 'icon').querySelector('svg')?.innerHTML,
    );
    await expect(icons).not.toContain(undefined);
    await expect(new Set(icons).size).toBe(icons.length);
  },
};

const tokenOf = (text: string) => marked.lexer(text)[0] as MarkedToken;
const MARKDOWN: readonly StateGridRow[] = [
  { label: 'title', text: '# Code review agent' },
  { label: 'code', text: '```js\nconst agent = "Code review";\n```' },
  { label: 'list', text: '- Review the code\n- Save the report' },
  { label: 'task list', text: '- [x] Review the code\n- [ ] Save the report' },
  { label: 'table', text: '| Agent | Updated |\n|---|---|\n| Code review | 12 Dec 2026 |' },
  { label: 'quote', text: '> The agent **reviews** the code.' },
  { label: 'text and link', text: 'The agent **reviews** the code. [Open the report](#report)' },
].map(({ label, text }) => ({
  label,
  cell: () => (
    <Box sx={{ width: 400 }}>
      <Token token={tokenOf(text)} />
    </Box>
  ),
}));
const HTML_TOKEN = tokenOf('<div><em>Agent</em> reviews the code</div>');
const HTML_ROWS: readonly StateGridRow[] = [
  {
    label: 'HTML',
    cell: (state) => (
      <Box sx={{ width: 300, minHeight: 24 }}>
        <Token token={HTML_TOKEN} renderHtml={state === 'renderHtml: true'} />
      </Box>
    ),
  },
];
const LINK_ROWS: readonly StateGridRow[] = [
  { label: 'link', target: 'a', cell: () => <Token token={tokenOf('[Open the report](#report)')} /> },
];

const CHIP_FORMS = (['filled', 'outlined'] as const).flatMap((variant) =>
  (['small', 'medium'] as const).map((size) => ({ variant, size })),
);
const CHIP_EXTRAS: Readonly<Record<string, object>> = {
  disabled: { disabled: true },
  icon: { icon: <SmartToyOutlinedIcon /> },
  avatar: { avatar: <Avatar name="Elena Petrova" size={24} /> },
};
const CHIPS: readonly StateGridRow[] = CHIP_FORMS.map(({ variant, size }) => ({
  label: `${variant} · ${size}`,
  cell: (state) => <Chip label="Code review" variant={variant} size={size} {...CHIP_EXTRAS[state]} />,
}));
const CHIP_ACTIONS = [
  { action: 'click', props: { onClick: noop } },
  { action: 'delete', props: { onDelete: noop } },
  { action: 'click and delete', props: { onClick: noop, onDelete: noop } },
] as const;
const ACTIVE_CHIPS: readonly StateGridRow[] = CHIP_FORMS.flatMap(({ variant, size }) =>
  CHIP_ACTIONS.map(({ action, props }) => ({
    label: `${variant} · ${size} · ${action}`,
    cell: (state) => (
      <Chip label="Code review" variant={variant} size={size} disabled={state === 'disabled'} {...props} />
    ),
  })),
);

/** A disabled chip has no contrast to keep (WCAG 1.4.3); axe does not know that a chip is disabled. */
const DISABLED_CHIPS = [...CHIPS, ...ACTIVE_CHIPS].map(({ label }) => cellSelector(label, 'disabled'));
/**
 * Known defects of the theme, out of the accessibility check by name. When the
 * theme is corrected, remove them from this list.
 * - A filled chip under the pointer or the focus: MUI's grey fill under the
 *   muted label, 3.7:1 in light and 3.2:1 in dark (4.5:1 is necessary).
 * - The word that is read aloud: light text on amber in dark, 1.68:1.
 */
const LOW_CONTRAST = [
  ...ACTIVE_CHIPS.filter(({ label }) => label.startsWith('filled')).flatMap(({ label }) => [
    cellSelector(label, 'hover'),
    cellSelector(label, 'keyboard focus'),
  ]),
  '[data-testid="spoken-highlight"] mark',
];

export const TagPage: Story = {
  name: 'Tag',
  parameters: { a11y: { context: { exclude: [...DISABLED_CHIPS, ...LOW_CONTRAST] } } },
  render: () => (
    <ElementPage
      title="Tag"
      component="HeadingChip, Token, Chip (MUI)"
      about="A neutral label next to a heading or inside text."
    >
      <Schemes>
        <Example label="HeadingChip">
          <HeadingChip label="Team agents" />
        </Example>
        <Example label="HeadingChip · long label">
          <HeadingChip label="Code review and release preparation agents" />
        </Example>
        <Example label="Token · Markdown">
          <StateGrid states={['appearance']} rows={MARKDOWN} />
        </Example>
        <Example label="Token · HTML, drawn or left out">
          <StateGrid states={['renderHtml: true', 'renderHtml: false']} rows={HTML_ROWS} />
        </Example>
        <Example label="Token · the word that is read aloud">
          <Token token={tokenOf('The agent reviews the code')} startPos={0} spokenRange={{ start: 4, end: 9 }} />
        </Example>
        <Example label="Token · states of a link">
          <StateGrid states={POINTER_STATES} rows={LINK_ROWS} />
        </Example>
        <Example label="Chip · neutral tag">
          <StateGrid states={['default', ...Object.keys(CHIP_EXTRAS)]} rows={CHIPS} />
        </Example>
        <Example label="Chip · with a click, a delete, or both">
          <StateGrid states={[...POINTER_STATES, 'disabled']} rows={ACTIVE_CHIPS} />
        </Example>
      </Schemes>
    </ElementPage>
  ),
  // HTML is drawn only when it is allowed, and the word that is read aloud is marked.
  play: async ({ canvasElement }) => {
    await waitFor(() => expect(cellOf(canvasElement, 'HTML', 'renderHtml: true')).toHaveTextContent('Agent reviews'));
    await expect(cellOf(canvasElement, 'HTML', 'renderHtml: false')).toHaveTextContent('');
    const spoken = Array.from(canvasElement.querySelectorAll('mark'), (mark) => mark.textContent);
    await expect(spoken).toEqual(['agent', 'agent']);
  },
};

/** A picture of its own, so the page asks no server for one. */
const PORTRAIT = `data:image/svg+xml,${encodeURIComponent(
  '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 128 128"><rect width="128" height="128" fill="slategray"/><g fill="gainsboro"><circle cx="64" cy="48" r="24"/><path d="M16 128v-8a48 48 0 0 1 96 0v8Z"/></g></svg>',
)}`;
const PERSON = { name: 'Elena Petrova', alt: 'Elena Petrova' };
const PEOPLE = {
  picture: { ...PERSON, src: PORTRAIT },
  initials: PERSON,
  'one name': { ...PERSON, name: 'Elena' },
  'no name': { ...PERSON, name: '' },
  deleted: { ...PERSON, src: PORTRAIT, deleted: true },
  'broken picture': { ...PERSON, src: 'data:image/png;base64,broken' },
} as const;
const avatarRows = (shape: 'circle' | 'rounded'): readonly StateGridRow[] =>
  ([20, 24, 28, 32, 36, 44, 64] as const).map((size) => ({
    label: `${shape} · ${size}`,
    cell: (state) => <Avatar size={size} shape={shape} {...PEOPLE[state as keyof typeof PEOPLE]} />,
  }));
const ROUND_AVATARS = avatarRows('circle');
const SQUARE_AVATARS = avatarRows('rounded');
const NAMES = {
  'own colour': { ...PERSON, color: 'var(--el-palette-background-avatar)' },
  'three names': { ...PERSON, name: 'Elena Maria Petrova' },
  'extra spaces': { ...PERSON, name: '  Elena   Petrova  ' },
  'no accessible name': { name: 'Elena Petrova' },
} as const;
const NAME_ROWS: readonly StateGridRow[] = [
  { label: '32', cell: (state) => <Avatar size={32} {...NAMES[state as keyof typeof NAMES]} /> },
];

export const AvatarPage: Story = {
  name: 'Avatar',
  render: () => (
    <ElementPage title="Avatar" component="Avatar" about="A person: a picture, initials or a placeholder.">
      <Schemes>
        <Example label="Avatar · circle">
          <StateGrid states={Object.keys(PEOPLE)} rows={ROUND_AVATARS} />
        </Example>
        <Example label="Avatar · rounded">
          <StateGrid states={Object.keys(PEOPLE)} rows={SQUARE_AVATARS} />
        </Example>
        <Example label="Avatar · colour and names">
          <StateGrid states={Object.keys(NAMES)} rows={NAME_ROWS} />
        </Example>
      </Schemes>
    </ElementPage>
  ),
  // The first and the last name give the initials, also when the picture does not load; a deleted person has none.
  play: async ({ canvasElement }) => {
    const textIn = (state: string) => cellOf(canvasElement, 'circle · 32', state).textContent;
    await expect(textIn('initials')).toBe('EP');
    await expect(textIn('one name')).toBe('E');
    await waitFor(() => expect(textIn('broken picture')).toBe('EP'));
    await expect(textIn('deleted')).toBe('');
    await expect(cellOf(canvasElement, '32', 'three names')).toHaveTextContent('EP');
  },
};

const BADGES = {
  '1': { badgeContent: 1 },
  '9': { badgeContent: 9 },
  '99+': { badgeContent: 100 },
  dot: { variant: 'dot' },
  '0 · hidden': { badgeContent: 0 },
  '0 · showZero': { badgeContent: 0, showZero: true },
  invisible: { badgeContent: 1, invisible: true },
} as const;
const BADGE_ROWS: readonly StateGridRow[] = [
  {
    label: 'any colour',
    cell: (state) => (
      <Box sx={{ p: 1 }}>
        <Badge {...BADGES[state as keyof typeof BADGES]}>
          <NotificationsOutlinedIcon />
        </Badge>
      </Box>
    ),
  },
];
const PLACE_ROWS: readonly StateGridRow[] = (['top', 'bottom'] as const).flatMap((vertical) =>
  (['left', 'right'] as const).map((horizontal) => ({
    label: `${vertical}, ${horizontal}`,
    cell: (state) => (
      <Box sx={{ p: 1.5 }}>
        <Badge
          badgeContent={9}
          anchorOrigin={{ vertical, horizontal }}
          overlap={state === 'circular' ? 'circular' : 'rectangular'}
        >
          <NotificationsOutlinedIcon />
        </Badge>
      </Box>
    ),
  })),
);
const BADGE_BUTTON: readonly StateGridRow[] = [
  {
    label: 'notifications',
    cell: (state) => (
      <IconButton aria-label="Notifications: 9" disabled={state === 'disabled'}>
        <Badge badgeContent={9}>
          <NotificationsOutlinedIcon />
        </Badge>
      </IconButton>
    ),
  },
];

export const BadgePage: Story = {
  name: 'Badge',
  render: () => (
    <ElementPage title="Badge" component="Badge (MUI)" about="A count or a dot on another element.">
      <Schemes>
        <Example label="Badge · counts and dot. The theme draws every colour in one grey">
          <StateGrid states={Object.keys(BADGES)} rows={BADGE_ROWS} />
        </Example>
        <Example label="Badge · place and overlap">
          <StateGrid states={['rectangular', 'circular']} rows={PLACE_ROWS} />
        </Example>
        <Example label="Badge · on an icon button">
          <StateGrid states={[...POINTER_STATES, 'disabled']} rows={BADGE_BUTTON} />
        </Example>
      </Schemes>
    </ElementPage>
  ),
  // A count over 99 is cut, and a zero is hidden unless it is asked for.
  play: async ({ canvasElement }) => {
    const badgeIn = (state: string) =>
      cellOf(canvasElement, 'any colour', state).querySelector(`.${badgeClasses.badge}`);
    await expect(badgeIn('99+')).toHaveTextContent('99+');
    await expect(badgeIn('0 · showZero')).toHaveTextContent('0');
    for (const state of ['0 · hidden', 'invisible']) {
      await expect(badgeIn(state), state).toHaveClass(badgeClasses.invisible);
    }
  },
};
