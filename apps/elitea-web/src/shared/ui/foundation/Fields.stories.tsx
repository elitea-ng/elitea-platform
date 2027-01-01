import type { ReactNode } from 'react';

import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, waitFor, within } from 'storybook/test';

import SmartToyOutlinedIcon from '@mui/icons-material/SmartToyOutlined';
import Autocomplete, { type AutocompleteProps } from '@mui/material/Autocomplete';
import Box from '@mui/material/Box';
import FormControlLabel from '@mui/material/FormControlLabel';
import FormHelperText, { formHelperTextClasses } from '@mui/material/FormHelperText';
import InputAdornment from '@mui/material/InputAdornment';
import Radio from '@mui/material/Radio';
import Slider, { sliderClasses } from '@mui/material/Slider';
import { switchClasses } from '@mui/material/Switch';
import { ThemeProvider, type Theme } from '@mui/material/styles';
import TextField from '@mui/material/TextField';

import { BaseCheckbox } from '@/shared/ui/BaseCheckbox';
import { BaseSwitch } from '@/shared/ui/BaseSwitch';
import { DiscreteSlider } from '@/shared/ui/DiscreteSlider';
import { FilterBar } from '@/shared/ui/filter-bar';
import { FormFields, FormFieldset, FormSection } from '@/shared/ui/form-section';
import { InputBase } from '@/shared/ui/InputBase';
import { MultiSelect } from '@/shared/ui/MultiSelect';
import { RadioButtonGroup } from '@/shared/ui/RadioButtonGroup';
import { SimpleSearchBar } from '@/shared/ui/SimpleSearchBar';
import { SingleSelect, type SingleSelectOption } from '@/shared/ui/SingleSelect';
import { cellOf, expectDrawn, lookOf } from '@/test/foundation/look';
import { added, OverlayFrame } from '@/test/foundation/OverlayFrame';
import {
  ElementPage,
  Example,
  POINTER_STATES,
  REPEATED_LANDMARKS,
  Schemes,
  StateGrid,
  type StateGridRow,
} from '@/test/foundation/Page';

/** The controls a person fills in or chooses with, in each variant and state of the theme. */
const meta = {
  title: 'Foundation/Fields and selection',
  parameters: { a11y: { test: 'error' }, layout: 'fullscreen' },
} satisfies Meta;

export default meta;
type Story = StoryObj<typeof meta>;

const noop = () => undefined;
const FOCUS = 'keyboard focus';

/** Disabled text has no contrast to keep (WCAG 1.4.3). axe knows a disabled field, not the text under it. */
const DISABLED_HELPER = `.${formHelperTextClasses.root}.${formHelperTextClasses.disabled}`;

/** A focused field has a state in React beside the CSS one, for its label. The theme is the only way in to a field that takes no `focused`. */
const focusedFields = (outer: Theme): Theme => ({
  ...outer,
  components: {
    ...outer.components,
    MuiFormControl: added(outer.components?.MuiFormControl, { defaultProps: { focused: true } }),
  },
});

/** A field in a cell: its width, and the focused look in the column of the keyboard focus. */
function Field({ state, width = 240, children }: { state: string; width?: number; children: ReactNode }): ReactNode {
  return (
    <Box sx={{ width }}>
      {state === FOCUS ? <ThemeProvider theme={focusedFields}>{children}</ThemeProvider> : children}
    </Box>
  );
}

const DESCRIPTION = 'Prepares reports from project documents.';
const LONG_DESCRIPTION =
  'Reads the project documents.\nPicks out the main findings.\nChecks the sources.\nPrepares a report.\nSaves the result.';

/** What a state changes in the props of a text field; hover, focus and press change none. */
const TEXT_STATES: Readonly<Record<string, object>> = {
  empty: { defaultValue: '' },
  error: { error: true, helperText: 'This agent name is taken' },
  disabled: { disabled: true },
  'read only': { slotProps: { inputLabel: { shrink: true }, input: { readOnly: true } } },
  multiline: { label: 'Description', defaultValue: DESCRIPTION, multiline: true, minRows: 3 },
  'with adornments': {
    slotProps: {
      inputLabel: { shrink: true },
      input: {
        startAdornment: (
          <InputAdornment position="start">
            <SmartToyOutlinedIcon />
          </InputAdornment>
        ),
        endAdornment: <InputAdornment position="end">AI</InputAdornment>,
      },
    },
  },
  'with helper text': { helperText: 'Project members see this name' },
  required: { required: true },
};
const TEXT_PROPS = {
  label: 'Agent name',
  defaultValue: 'Analyst',
  placeholder: 'Enter an agent name',
  fullWidth: true,
  slotProps: { inputLabel: { shrink: true } },
} as const;

const textRows = (part: 'InputBase' | 'TextField', outlined: boolean): readonly StateGridRow[] =>
  (['small', 'medium'] as const).map((size) => ({
    label: `${part} · ${outlined ? 'outlined' : 'standard'} · ${size}`,
    cell: (state) => (
      <Field state={state}>
        {part === 'InputBase' ? (
          <InputBase {...TEXT_PROPS} {...TEXT_STATES[state]} size={size} outlined={outlined} />
        ) : (
          <TextField {...TEXT_PROPS} {...TEXT_STATES[state]} size={size} variant={outlined ? 'outlined' : 'standard'} />
        )}
      </Field>
    ),
  }));
const TEXT_BLOCKS = (['InputBase', 'TextField'] as const).flatMap((part) =>
  [false, true].map((outlined) => ({
    label: `${part} · ${outlined ? 'outlined' : 'standard'}`,
    rows: textRows(part, outlined),
  })),
);

/** The same looks as `TextField` in its outlined form, and the field with no frame. */
const SHAPE_ROWS: readonly StateGridRow[] = (['small', 'medium'] as const).map((size) => ({
  label: `InputBase · framed · ${size}`,
  cell: (state: string) => {
    // A framed field takes its lines from `expand`.
    const { multiline, minRows, ...props } = (TEXT_STATES[state] ?? {}) as { multiline?: boolean; minRows?: number };
    return (
      <Field state={state}>
        <InputBase
          shape="framed"
          {...TEXT_PROPS}
          {...props}
          size={size}
          {...(multiline && minRows !== undefined ? { expand: { minRows } } : {})}
        />
      </Field>
    );
  },
}));

const LONG_TEXT_ROWS: readonly StateGridRow[] = [true, false].map((collapsed) => ({
  label: collapsed ? 'Collapsed' : 'Expanded',
  cell: (state) => (
    <Field state={state} width={270}>
      <InputBase
        label="Description"
        value={LONG_DESCRIPTION}
        onChange={noop}
        outlined
        expand={{ minRows: 2, maxRows: 5, collapsed }}
        actions={{ enabled: true, forceShow: true }}
        onFullScreen={noop}
      />
    </Field>
  ),
}));

const HINT_ROOM = { pt: 7, px: 6, width: 436 };

export const TextFieldPage: Story = {
  name: 'Text field',
  render: () => (
    <ElementPage
      title="Text field"
      component="InputBase, TextField (MUI)"
      about="One line or several lines of text typed by the person."
    >
      <Schemes>
        {TEXT_BLOCKS.map(({ label, rows }) => (
          <Example key={label} label={label}>
            <StateGrid transpose states={[...POINTER_STATES, ...Object.keys(TEXT_STATES)]} rows={rows} />
          </Example>
        ))}
        <Example label="InputBase · framed, the label in the border">
          <StateGrid transpose states={[...POINTER_STATES, ...Object.keys(TEXT_STATES)]} rows={SHAPE_ROWS} />
        </Example>
        <Example label="InputBase · bare, for a place that draws its own frame">
          <InputBase shape="bare" label="Conversation name" defaultValue="Weekly report" />
        </Example>
        <Example label="InputBase · long text with actions">
          <StateGrid states={POINTER_STATES} rows={LONG_TEXT_ROWS} />
        </Example>
        <Example label="InputBase · hint of the label open">
          <OverlayFrame open="tooltip" sx={HINT_ROOM}>
            <InputBase
              label="Agent name"
              defaultValue="Analyst"
              tooltipDescription="Project members see this name"
              fullWidth
            />
          </OverlayFrame>
        </Example>
      </Schemes>
    </ElementPage>
  ),
  // Focus, error and disabled of each field have a look of their own.
  play: async ({ canvasElement }) => {
    for (const { label } of [...TEXT_BLOCKS.flatMap(({ rows }) => rows), ...SHAPE_ROWS]) {
      await expectDrawn(canvasElement, label, [FOCUS, 'error', 'disabled']);
    }
  },
};

const AGENTS: SingleSelectOption[] = [
  { value: 'analyst', label: 'Analyst' },
  { value: 'editor', label: 'Editor', icon: <SmartToyOutlinedIcon />, description: 'Reviews texts' },
  { value: 'researcher', label: 'Researcher', disabled: true },
];
const NO_AGENTS: SingleSelectOption[] = [];
const SELECT_PROPS = { label: 'Agent', placeholder: 'Select an agent', options: AGENTS, onChange: noop };
const SELECT_FORMS = [
  { form: '', field: {} },
  { form: ' · framed · small', field: { shape: 'framed', size: 'small', fullWidth: true } },
  { form: ' · framed · medium', field: { shape: 'framed', size: 'medium', fullWidth: true } },
] as const;
const SELECT_ROWS: readonly StateGridRow[] = SELECT_FORMS.map(({ form, field }) => ({
  label: `SingleSelect${form}`,
  cell: (state) => (
    <Field state={state}>
      <SingleSelect
        {...SELECT_PROPS}
        field={field}
        value={state === 'empty' || state === 'required' ? '' : 'analyst'}
        disabled={state === 'disabled'}
        required={state === 'required'}
        {...(state === 'error' ? { error: 'Select an available agent' } : {})}
      />
    </Field>
  ),
}));
const MULTI_ROWS: readonly StateGridRow[] = SELECT_FORMS.flatMap(({ form, field }) =>
  (['chips', 'text'] as const).map((display) => ({
    label: `MultiSelect${form} · ${display}`,
    cell: (state) => (
      <Field state={state}>
        <MultiSelect
          label="Agents"
          placeholder="Select agents"
          options={AGENTS}
          onChange={noop}
          display={display}
          field={field}
          value={state === 'empty' ? [] : ['analyst', 'editor']}
          disabled={state === 'disabled'}
          {...(state === 'error' ? { error: 'Select one agent' } : {})}
        />
      </Field>
    ),
  })),
);
const LIST_ROOM = { width: 240 };

export const SelectPage: Story = {
  name: 'Select',
  render: () => (
    <ElementPage title="Select" component="SingleSelect, MultiSelect" about="One or several choices from a list that opens on demand.">
      <Schemes>
        <StateGrid
          transpose
          states={[...POINTER_STATES, 'empty', 'disabled', 'error', 'required']}
          rows={SELECT_ROWS}
        />
        <Example label="MultiSelect">
          <StateGrid transpose states={[...POINTER_STATES, 'empty', 'disabled', 'error']} rows={MULTI_ROWS} />
        </Example>
        <Example label="SingleSelect · open: selected, with an icon and description, disabled">
          <OverlayFrame open="select" sx={LIST_ROOM}>
            <SingleSelect {...SELECT_PROPS} value="analyst" />
          </OverlayFrame>
        </Example>
        <Example label="SingleSelect · open, no options">
          <OverlayFrame open="select" sx={LIST_ROOM}>
            <SingleSelect {...SELECT_PROPS} options={NO_AGENTS} value="" />
          </OverlayFrame>
        </Example>
      </Schemes>
    </ElementPage>
  ),
  // The open list has its three options under the field, in each half.
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    for (const { label } of AGENTS) {
      await waitFor(() => expect(canvas.getAllByRole('option', { name: new RegExp(label) }), label).toHaveLength(2));
    }
    for (const { label } of [...SELECT_ROWS, ...MULTI_ROWS]) {
      await expectDrawn(canvasElement, label, [FOCUS, 'disabled', 'error']);
    }
  },
};

const RADIO_GROUPS = [
  {
    label: 'Labels',
    items: [
      { value: 'private', label: 'Private' },
      { value: 'team', label: 'Team' },
    ],
  },
  {
    label: 'Description and hint',
    items: [
      { value: 'private', label: 'Private', description: 'Only you can use it' },
      { value: 'team', label: 'Team', info: 'Project members can use it' },
    ],
  },
  {
    label: 'Wrapped, with a disabled option',
    wrapRow: true,
    items: [
      { value: 'private', label: 'Private' },
      { value: 'team', label: 'Team', disabled: true },
    ],
  },
  {
    label: 'Column, with a note under an option',
    direction: 'column',
    items: [
      { value: 'private', label: 'Private', after: <FormHelperText>Only you can use it</FormHelperText> },
      { value: 'team', label: 'Team' },
    ],
  },
] as const;

const RADIO_ROWS: readonly StateGridRow[] = RADIO_GROUPS.map(({ label, items, ...rest }) => ({
  label,
  cell: (state) => (
    <Box sx={{ width: 'wrapRow' in rest ? 160 : 340 }}>
      <RadioButtonGroup
        {...rest}
        items={items}
        onChange={noop}
        defaultValue={state.endsWith('not selected') ? '' : 'private'}
        disabled={state.startsWith('disabled')}
        aria-label="Agent access"
      />
    </Box>
  ),
}));

export const RadioButtonsPage: Story = {
  name: 'Radio buttons',
  render: () => (
    <ElementPage title="Radio buttons" component="RadioButtonGroup" about="One choice from a few options, all visible.">
      <Schemes>
        <StateGrid
          transpose
          states={[...POINTER_STATES, 'not selected', 'disabled, not selected', 'disabled, selected']}
          rows={RADIO_ROWS}
        />
        <Example label="RadioButtonGroup · hint of an option open">
          <OverlayFrame open="tooltip" sx={HINT_ROOM}>
            <Box sx={{ width: 340 }}>
              <RadioButtonGroup
                items={RADIO_GROUPS[1].items}
                defaultValue="private"
                onChange={noop}
                aria-label="Agent access"
              />
            </Box>
          </OverlayFrame>
        </Example>
      </Schemes>
    </ElementPage>
  ),
  // Every group keeps its own choice, and an empty or disabled group does not look like the default.
  play: async ({ canvasElement }) => {
    for (const { label } of RADIO_GROUPS) {
      const chosen = within(cellOf(canvasElement, label, 'default')).getByRole('radio', { name: /Private/ });
      await expect(chosen, label).toBeChecked();
      await expectDrawn(canvasElement, label, ['not selected', 'disabled, selected']);
    }
  },
};

const CHECKBOX_VALUES = [
  { value: 'off', props: {} },
  { value: 'on', props: { defaultChecked: true } },
  { value: 'partly selected', props: { indeterminate: true } },
] as const;
const CHECKBOX_ROWS: readonly StateGridRow[] = (['xs', 'small', 'medium', 'large', 'xl'] as const).flatMap((size) =>
  CHECKBOX_VALUES.map(({ value, props }) => ({
    label: `${size} · ${value}`,
    cell: (state) => (
      <BaseCheckbox size={size} disabled={state === 'disabled'} aria-label="Document access" {...props} />
    ),
  })),
);

export const CheckboxPage: Story = {
  name: 'Checkbox',
  render: () => (
    <ElementPage title="Checkbox" component="BaseCheckbox" about="Independent options, each on or off.">
      <Schemes>
        <StateGrid states={[...POINTER_STATES, 'disabled']} rows={CHECKBOX_ROWS} />
      </Schemes>
    </ElementPage>
  ),
  // The focus and the disabled state are drawn, and a checked box does not look like an empty one.
  play: async ({ canvasElement }) => {
    await expectDrawn(canvasElement, 'medium · on', [FOCUS, 'disabled']);
    await expect(lookOf(canvasElement, 'medium · on', 'default')).not.toBe(
      lookOf(canvasElement, 'medium · off', 'default'),
    );
  },
};

const SIZES = ['small', 'medium'] as const;
const SWITCH_ROWS: readonly StateGridRow[] = SIZES.flatMap((size) =>
  [false, true].map((checked) => ({
    label: `${size} · ${checked ? 'on' : 'off'}`,
    cell: (state) => (
      <BaseSwitch size={size} defaultChecked={checked} disabled={state === 'disabled'} aria-label="Notify when ready" />
    ),
  })),
);

/** The box of each size is MUI's own, so nothing beside a switch moves. */
const SWITCH_BOXES = { small: [40, 24], medium: [58, 38] } as const;

/** The knob lies on the track with 2px of it around, at the start when the switch is off and at the end when it is on. */
async function expectKnobInTrack(cell: HTMLElement, size: (typeof SIZES)[number], checked: boolean): Promise<void> {
  const px = (lengths: readonly number[]) => lengths.map((length) => Math.round(length * 10) / 10);
  const boxOf = (name: 'root' | 'track' | 'thumb') =>
    cell.querySelector(`.${switchClasses[name]}`)?.getBoundingClientRect() ?? new DOMRect();
  const [root, track, knob] = [boxOf('root'), boxOf('track'), boxOf('thumb')];
  const sides = px([knob.left - track.left, track.right - knob.right]);
  const [start, end] = getComputedStyle(cell).direction === 'rtl' ? sides.toReversed() : sides;
  const free = track.width - track.height;
  await expect(px([root.width, root.height]), `${size}, box`).toEqual(SWITCH_BOXES[size]);
  await expect(px([knob.top - track.top, track.bottom - knob.bottom]), `${size}, above and below`).toEqual([2, 2]);
  await expect([start, end], `${size}, ${checked ? 'on' : 'off'}`).toEqual(checked ? [2 + free, 2] : [2, 2 + free]);
}

export const SwitchPage: Story = {
  name: 'Switch',
  render: () => (
    <ElementPage title="Switch" component="BaseSwitch" about="A setting that takes effect at once.">
      <Schemes>
        <StateGrid states={[...POINTER_STATES, 'disabled']} rows={SWITCH_ROWS} />
      </Schemes>
    </ElementPage>
  ),
  // The disabled state is drawn, a switch that is on does not look like one that is off, and the knob stays in the track.
  play: async ({ canvasElement }) => {
    for (const size of SIZES) {
      for (const state of ['default', 'disabled']) {
        // The knob can still be on its way to its place.
        await waitFor(() => expectKnobInTrack(cellOf(canvasElement, `${size} · off`, state), size, false));
        await waitFor(() => expectKnobInTrack(cellOf(canvasElement, `${size} · on`, state), size, true));
      }
      await expectDrawn(canvasElement, `${size} · on`, ['disabled']);
      await expect(lookOf(canvasElement, `${size} · on`, 'default'), size).not.toBe(
        lookOf(canvasElement, `${size} · off`, 'default'),
      );
    }
  },
};

const SEARCH_PROPS = { placeholder: 'Find an agent', 'aria-label': 'Agent search', onChange: noop };
const SEARCH_ROWS: readonly StateGridRow[] = [
  { label: 'Empty', value: '' },
  { label: 'With text', value: 'Analyst' },
].map(({ label, value }) => ({
  label,
  cell: () => (
    <Box sx={{ width: 240 }}>
      <SimpleSearchBar {...SEARCH_PROPS} value={value} />
    </Box>
  ),
}));

const STATUSES: SingleSelectOption[] = [
  { value: 'all', label: 'All statuses' },
  { value: 'published', label: 'Published' },
];
const filterRow = (label: string, align: 'start' | 'center', helperText?: string): StateGridRow => ({
  label,
  cell: () => (
    <Box sx={{ width: 760 }}>
      <FilterBar aria-label="Agent filters" align={align} clear={{ label: 'Reset filters', onClear: noop }}>
        <SimpleSearchBar {...SEARCH_PROPS} value="Analyst" />
        <SingleSelect label="Status" value="published" onChange={noop} options={STATUSES} />
        <TextField label="Updated after" size="small" defaultValue="12 Dec 2026" helperText={helperText} />
      </FilterBar>
    </Box>
  ),
});
const FILTER_ROWS = [
  filterRow('Aligned to the centre', 'center'),
  filterRow('Aligned to the start', 'start', 'Date of the last change to the agent'),
];

export const SearchAndFiltersPage: Story = {
  name: 'Search and filters',
  parameters: REPEATED_LANDMARKS,
  render: () => (
    <ElementPage
      title="Search and filters"
      component="SimpleSearchBar, FilterBar"
      about="Narrows a list by text and by attributes."
    >
      <Schemes>
        <Example label="SimpleSearchBar">
          <StateGrid states={POINTER_STATES} rows={SEARCH_ROWS} />
        </Example>
        {FILTER_ROWS.map((row) => (
          <Example key={row.label} label={`FilterBar · filters set · ${row.label.toLowerCase()}`}>
            <StateGrid transpose states={POINTER_STATES} rows={[row]} />
          </Example>
        ))}
      </Schemes>
    </ElementPage>
  ),
  // The search field takes its hover and its focus colours, alone and in a filter bar.
  play: async ({ canvasElement }) => {
    for (const { label } of [...SEARCH_ROWS, ...FILTER_ROWS]) {
      await expectDrawn(canvasElement, label, ['hover', FOCUS]);
    }
  },
};

const AGENT_NAMES = AGENTS.map(({ label }) => label);

function AutocompleteSample({ state, size = 'medium' }: { state: string; size?: 'small' | 'medium' }): ReactNode {
  const input = { error: state === 'error', helperText: state === 'error' ? 'Select an available agent' : undefined };
  const shared: Omit<AutocompleteProps<string, boolean, false, false>, 'multiple' | 'defaultValue'> = {
    options: AGENT_NAMES,
    size,
    disabled: state === 'disabled',
    readOnly: state === 'read only',
    noOptionsText: 'No agents found',
    loadingText: 'Loading agents…',
    renderInput: (params) => <TextField {...params} {...input} label="Agent" placeholder="Find an agent" />,
    ...AUTOCOMPLETE_LISTS[state],
  };
  const value = AUTOCOMPLETE_EMPTY.has(state) ? null : 'Analyst';
  return (
    <Field state={state} width={300}>
      <Autocomplete
        {...shared}
        multiple={state === 'multiple'}
        defaultValue={state === 'multiple' ? AGENT_NAMES.slice(0, 2) : value}
      />
    </Field>
  );
}

const AUTOCOMPLETE_LISTS: Readonly<Record<string, object>> = {
  open: { open: true },
  'no options': { open: true, options: [] },
  loading: { open: true, options: [], loading: true },
};
const AUTOCOMPLETE_EMPTY = new Set(['empty', 'no options', 'loading']);
const AUTOCOMPLETE_ROWS: readonly StateGridRow[] = SIZES.map((size) => ({
  label: size,
  cell: (state) => <AutocompleteSample state={state} size={size} />,
}));

export const AutocompletePage: Story = {
  name: 'Autocomplete',
  render: () => (
    <ElementPage
      title="Autocomplete"
      component="Autocomplete (MUI)"
      about="A choice from a long list, found by typing."
    >
      <Schemes>
        <StateGrid
          transpose
          states={[...POINTER_STATES, 'empty', 'multiple', 'disabled', 'error', 'read only']}
          rows={AUTOCOMPLETE_ROWS}
        />
        {Object.keys(AUTOCOMPLETE_LISTS).map((state) => (
          <Example key={state} label={`Autocomplete · ${state}`}>
            <OverlayFrame sx={{ height: 210 }}>
              <AutocompleteSample state={state} />
            </OverlayFrame>
          </Example>
        ))}
      </Schemes>
    </ElementPage>
  ),
  // The three lists are open under their fields: options, no options, loading.
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await waitFor(() => expect(canvas.getAllByRole('option', { name: 'Analyst' })).toHaveLength(2));
    await expect(canvas.getAllByText('No agents found')).toHaveLength(2);
    await expect(canvas.getAllByText('Loading agents…')).toHaveLength(2);
    await expectDrawn(canvasElement, 'medium', [FOCUS, 'disabled', 'error']);
  },
};

const CONTROLS = [
  { kind: 'Checkbox', control: <BaseCheckbox defaultChecked /> },
  { kind: 'Switch', control: <BaseSwitch defaultChecked /> },
  { kind: 'Radio button', control: <Radio defaultChecked /> },
];
const LABEL_ROWS: readonly StateGridRow[] = (['end', 'start', 'top', 'bottom'] as const).flatMap((placement) =>
  CONTROLS.map(({ kind, control }) => ({
    label: `${kind} · ${placement}`,
    cell: (state) => (
      <FormControlLabel
        label="Documents"
        labelPlacement={placement}
        disabled={state === 'disabled'}
        required={state === 'required'}
        control={control}
      />
    ),
  })),
);
const HELPER_ROWS: readonly StateGridRow[] = [
  {
    label: 'Text under a field',
    cell: (state) => (
      <FormHelperText error={state === 'error'} disabled={state === 'disabled'}>
        {state === 'error' ? 'This agent name is taken' : 'Project members see this name'}
      </FormHelperText>
    ),
  },
];

export const FieldLabelsPage: Story = {
  name: 'Field labels',
  parameters: { a11y: { context: { exclude: [DISABLED_HELPER] } } },
  render: () => (
    <ElementPage
      title="Field labels"
      component="FormControlLabel, FormHelperText (MUI)"
      about="The label of a control and the text under a field."
    >
      <Schemes>
        <Example label="FormControlLabel · where the label stands">
          <StateGrid states={[...POINTER_STATES, 'disabled', 'required']} rows={LABEL_ROWS} />
        </Example>
        <Example label="FormHelperText">
          <StateGrid states={['default', 'error', 'disabled']} rows={HELPER_ROWS} />
        </Example>
      </Schemes>
    </ElementPage>
  ),
  // The text under a field and the label of a control change with their state.
  play: async ({ canvasElement }) => {
    await expectDrawn(canvasElement, 'Text under a field', ['error', 'disabled']);
    await expectDrawn(canvasElement, 'Checkbox · end', ['disabled']);
  },
};

const FORMS = [
  { label: 'Filled in', field: {}, name: {}, limit: { defaultValue: '10' } },
  {
    label: 'Errors',
    field: {},
    name: { error: true, helperText: 'This skill name is taken' },
    limit: { defaultValue: '80', error: true },
  },
  { label: 'Disabled', field: { disabled: true }, name: {}, limit: { defaultValue: '10' } },
] as const;

export const FormSectionPage: Story = {
  name: 'Form section',
  parameters: { a11y: { ...REPEATED_LANDMARKS.a11y, context: { exclude: [DISABLED_HELPER] } } },
  render: () => (
    <ElementPage
      title="Form section"
      component="FormSection, FormFields, FormFieldset"
      about="A titled group of fields in a form."
    >
      <Schemes>
        {FORMS.map(({ label, field, name, limit }) => (
          <Example key={label} label={label}>
            <Box data-form={label} sx={{ width: 560 }}>
              <FormSection
                title="Agent memory"
                description="What the agent remembers between conversations."
                headingLevel={2}
              >
                <FormControlLabel
                  {...field}
                  control={<BaseCheckbox defaultChecked />}
                  label="Remember past conversations"
                />
                <FormFields>
                  <TextField
                    size="small"
                    required
                    label="Skill name"
                    defaultValue="Document analysis"
                    {...field}
                    {...name}
                  />
                  <TextField size="small" label="Memories per reply" helperText="From 1 to 50." {...field} {...limit} />
                </FormFields>
                <FormFieldset legend="Quiet hours">
                  <FormFields>
                    <TextField size="small" label="Start" defaultValue="22:00" {...field} />
                    <TextField size="small" label="End" defaultValue="08:00" {...field} />
                  </FormFields>
                </FormFieldset>
              </FormSection>
            </Box>
          </Example>
        ))}
      </Schemes>
    </ElementPage>
  ),
  // Each section and each group has its name; the form with errors marks its two wrong fields; the disabled one is off.
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getAllByRole('region', { name: 'Agent memory' })).toHaveLength(2 * FORMS.length);
    await expect(canvas.getAllByRole('group', { name: 'Quiet hours' })).toHaveLength(2 * FORMS.length);
    const fieldsOf = (label: string) => {
      const form = canvasElement.querySelector<HTMLElement>(`[data-form="${label}"]`);
      return within(form ?? canvasElement).getAllByRole('textbox');
    };
    const wrong = (label: string) => fieldsOf(label).filter((field) => field.getAttribute('aria-invalid') === 'true');
    await expect(wrong('Errors')).toHaveLength(2);
    await expect(wrong('Filled in')).toHaveLength(0);
    for (const field of fieldsOf('Disabled')) await expect(field).toBeDisabled();
  },
};

const LEVELS = [
  { value: 1, label: 'Low' },
  { value: 2, label: 'Medium' },
  { value: 3, label: 'High' },
];
/** The states in which a slider opens its value: MUI opens it on a pointer or a key, not in CSS. */
const VALUE_SHOWN = new Set(['hover', FOCUS, 'pressed']);
const valueShown = (outer: Theme): Theme => ({
  ...outer,
  components: {
    ...outer.components,
    MuiSlider: added(outer.components?.MuiSlider, { defaultProps: { slotProps: { valueLabel: { open: true } } } }),
  },
});
const LEVEL_SLIDER = { label: 'Creativity', max: 3, onChange: noop };

const levelRows = (showLabels: boolean): readonly StateGridRow[] =>
  LEVELS.map(({ value }) => ({
    label: `${value} · ${showLabels ? 'level names' : 'numbers'}`,
    cell: (state) => {
      const slider = (
        <DiscreteSlider
          {...LEVEL_SLIDER}
          value={value}
          levels={LEVELS}
          showLabels={showLabels}
          disabled={state === 'disabled'}
        />
      );
      return (
        <Box sx={{ width: 200, px: 2, pt: 6, pb: 2 }}>
          {VALUE_SHOWN.has(state) ? <ThemeProvider theme={valueShown}>{slider}</ThemeProvider> : slider}
        </Box>
      );
    },
  }));
const NUMBER_ROWS = levelRows(false);
const LEVEL_ROWS = levelRows(true);

const SLIDER_ROWS: readonly StateGridRow[] = SIZES.flatMap((size) =>
  [0, 50, 100, [25, 75]].map((value) => ({
    label: `${size} · ${Array.isArray(value) ? 'range' : value}`,
    cell: (state) => (
      <Box sx={{ width: 200, px: 2, pt: 5 }}>
        <Slider
          size={size}
          defaultValue={value}
          disabled={state === 'disabled'}
          aria-label="Creativity"
          valueLabelDisplay="on"
        />
      </Box>
    ),
  })),
);

export const SliderPage: Story = {
  name: 'Slider',
  render: () => (
    <ElementPage title="Slider" component="DiscreteSlider, Slider (MUI)" about="A value from a short range of steps.">
      <Schemes>
        <Example label="DiscreteSlider · numbers">
          <StateGrid states={[...POINTER_STATES, 'disabled']} rows={NUMBER_ROWS} />
        </Example>
        <Example label="DiscreteSlider · level names">
          <StateGrid states={[...POINTER_STATES, 'disabled']} rows={LEVEL_ROWS} />
        </Example>
        <Example label="DiscreteSlider · hint of the label open">
          <OverlayFrame open="tooltip" sx={HINT_ROOM}>
            <DiscreteSlider
              {...LEVEL_SLIDER}
              labelTooltip="The higher the value, the more varied the replies"
              value={2}
            />
          </OverlayFrame>
        </Example>
        <Example label="Slider MUI">
          <StateGrid states={[...POINTER_STATES, 'disabled']} rows={SLIDER_ROWS} />
        </Example>
      </Schemes>
    </ElementPage>
  ),
  // Hover, focus and press open the value of the slider; the default and the disabled one keep it closed.
  play: async ({ canvasElement }) => {
    const isOpen = (state: string) =>
      cellOf(canvasElement, '2 · numbers', state)
        .querySelector(`.${sliderClasses.valueLabel}`)
        ?.classList.contains(sliderClasses.valueLabelOpen);
    for (const state of VALUE_SHOWN) await waitFor(() => expect(isOpen(state), state).toBe(true));
    await expect(isOpen('default')).toBe(false);
    await expect(isOpen('disabled')).toBe(false);
  },
};
