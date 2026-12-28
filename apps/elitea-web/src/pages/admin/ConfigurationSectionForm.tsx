/**
 * The schema-driven form for one Configuration section — unit A14, issue #200.
 *
 * The server sends field specs; this renders a control per spec. It renders
 * exactly the widget kinds the AVAILABLE sections need — boolean, string,
 * enum-as-select, multiline string, number, the `*_links` editor and the
 * toolkit-to-tools map behind Guardrails — and, for a spec it has no honest
 * widget for, a disabled row saying so.
 *
 * That last part is the whole design. The reference's `SchemaField.jsx` falls
 * back to a raw JSON CodeMirror for `object` fields and to a chips input for
 * arrays it does not recognise, so a field whose editor was never written still
 * LOOKS editable. Here it says it is not. No available section declares such a
 * field today, so the branch is unreached in production and covered by a unit
 * test — but it is the branch that keeps the next section honest when one does.
 *
 * The `toolMap` widget exists because Guardrails made that branch reachable.
 * Guardrails is `order: 1`, so it is the section this page LANDS on, and two of
 * its five fields are `{toolkit: [tools]}` maps — `blocked_tools` and
 * `sensitive_tools`, which are the substance of the feature. Shipping them as
 * unsupported rows would have made the page's first screen a form whose two
 * most important controls do nothing.
 */
import { parseObjectId } from '@elitea/client-core/ids';
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import FormControlLabel from '@mui/material/FormControlLabel';
import Switch from '@mui/material/Switch';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { ChoiceListField, NumberField, SelectField } from './ConfigurationChoiceFields';
import { ConfigurationTable } from './ConfigurationTable';
import { ConfigurationHtmlField } from './ConfigurationHtmlField';
import { ConfigurationLinksEditor, toConfigLinks } from './ConfigurationLinksEditor';
import {
  ConfigurationListEditor,
  fromConfigListRows,
  toConfigListRows,
  type ConfigListItemType,
} from './ConfigurationListEditor';
import { ConfigurationToolMapEditor, useConfigToolMapRows } from './ConfigurationToolMapEditor';
import { ProjectListEditor } from './ProjectListEditor';
import type { AdminConfigField } from './api/adminConfigurationApi';
import { useConfigSuggestions } from './api/adminConfigurationSuggestionsApi';
import { fieldLabel, isFieldVisible, listItemTypeFor, widgetFor, type ConfigWidget } from './configurationFields';

// Re-exported so the spec-reading helpers keep ONE import path for their
// existing consumers (`useAdminConfigurationPage`, and the two page test
// suites). Moving the file should not have moved the module's public surface.
export { isFieldVisible, isToolMapField, listItemTypeFor, widgetFor, type ConfigWidget } from './configurationFields';

interface FieldProps {
  readonly field: AdminConfigField;
  readonly value: unknown;
  readonly disabled: boolean;
  readonly onChange: (key: string, next: unknown) => void;
}

/**
 * Title + description above a control that cannot carry its own label. The
 * title is a section title (`headingSmall`, an `<h2>` under the page `<h1>`;
 * spec §2), not body text the same size and weight as the description.
 */
function FieldHeading({ field }: { readonly field: AdminConfigField }) {
  return (
    <>
      <Typography variant="headingSmall">{fieldLabel(field)}</Typography>
      {field.description !== undefined && field.description !== '' ? (
        <Typography variant="bodySmall" color="text.secondary" component="div">
          {field.description}
        </Typography>
      ) : null}
    </>
  );
}

/**
 * A switch with its label beside it and its help below the label. The switch's
 * accessible name is the label alone; the help is a sentence under it.
 */
function BooleanField({ field, value, disabled, onChange }: FieldProps) {
  const help = field.description ?? '';
  return (
    <FormControlLabel
      control={
        <Switch
          checked={value === true}
          disabled={disabled}
          slotProps={{ input: { 'aria-label': fieldLabel(field) } }}
          onChange={(event) => {
            onChange(field.key, event.target.checked);
          }}
        />
      }
      label={
        <Box>
          <Typography variant="bodyMedium">{fieldLabel(field)}</Typography>
          {help === '' ? null : (
            <Typography variant="bodySmall" color="text.secondary" component="div">
              {help}
            </Typography>
          )}
        </Box>
      }
      sx={{ alignItems: 'flex-start', margin: 0, gap: 1 }}
    />
  );
}

function LinksField({ field, value, disabled, onChange }: FieldProps) {
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: '0.375rem' }}>
      <FieldHeading field={field} />
      <ConfigurationLinksEditor
        fieldKey={field.key}
        label={fieldLabel(field)}
        links={toConfigLinks(value)}
        disabled={disabled}
        onChange={(next) => {
          onChange(field.key, next);
        }}
      />
    </Box>
  );
}

/**
 * The toolkit-to-tools map behind `blocked_tools` and `sensitive_tools`.
 *
 * The toolkit-name suggestions are fetched ONCE per field rather than per row —
 * they are the same list for every row, and the query is shared by key anyway,
 * but hoisting it keeps the row component free of a second network concern.
 */
function ToolMapField({ field, value, disabled, onChange }: FieldProps) {
  const toolkitOptions = useConfigSuggestions(field.enum_source_keys);
  // Rows are editor state, not a projection of `value` — a blank row added by
  // "Add toolkit" has no key in the map. See `useConfigToolMapRows`.
  const [rows, setRows] = useConfigToolMapRows(value, (next) => {
    onChange(field.key, next);
  });
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: '0.375rem' }}>
      <FieldHeading field={field} />
      <ConfigurationToolMapEditor
        label={fieldLabel(field)}
        rows={rows}
        disabled={disabled}
        toolkitOptions={toolkitOptions}
        toolSource={field.enum_source_values}
        onChange={setRows}
      />
    </Box>
  );
}

/**
 * A spec this platform has no honest editor for.
 *
 * The reference falls back to a raw JSON CodeMirror, so a field whose editor was
 * never written still looks editable. This says it is not, and says why.
 */
function UnsupportedField({ field }: { readonly field: AdminConfigField }) {
  return (
    <TextField
      size="small"
      label={fieldLabel(field)}
      value=""
      disabled
      helperText={t(
        'pages.admin.configuration.field.unsupported',
        'This platform has no editor for this field yet, so it is shown read-only rather than as a control that discards what you type.',
      )}
    />
  );
}

/**
 * A field the SERVER says cannot be set here, inside a section that can.
 *
 * The current value is shown — read-only, so the operator can see what the
 * platform holds — and the server's own sentence is the helper text. Hiding the
 * field instead would make the control simply vanish relative to the reference,
 * which reads as a page that lost a feature rather than a platform that does not
 * have one; and rendering it as a live control would let a save be attempted
 * that the server refuses with a 400, teaching the operator nothing.
 */
function UnavailableField({ field, value }: { readonly field: AdminConfigField; readonly value: unknown }) {
  return (
    <TextField
      size="small"
      label={fieldLabel(field)}
      data-testid={`admin-config-field-unavailable-${field.key}`}
      value={typeof value === 'string' ? value : ''}
      disabled
      multiline={field.format === 'textarea'}
      minRows={field.format === 'textarea' ? 3 : undefined}
      helperText={field.unavailable_reason}
    />
  );
}

function ListField({ field, value, disabled, onChange }: FieldProps) {
  const itemType: ConfigListItemType = listItemTypeFor(field) ?? 'string';
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: '0.375rem' }}>
      <FieldHeading field={field} />
      <ConfigurationListEditor
        fieldKey={field.key}
        label={fieldLabel(field)}
        itemType={itemType}
        rows={toConfigListRows(value)}
        disabled={disabled}
        onChange={(next) => {
          // The editor works in TEXT and the field stores typed elements, so the
          // conversion happens on every keystroke rather than at save time. That
          // keeps `values[key]` the single source the form reads back — the
          // alternative, holding text in a second piece of state, is how a
          // discard ends up restoring one half of a field.
          onChange(field.key, fromConfigListRows(next, itemType));
        }}
      />
    </Box>
  );
}

/** A1 (ELITEA-0016): the project-picker widget for `*whitelist_project_ids` fields — see `ProjectListEditor.tsx`'s own module doc. */
function ProjectListField({ field, value, disabled, onChange }: FieldProps) {
  const ids = Array.isArray(value)
    ? value.flatMap((entry) => (typeof entry === 'string' ? (parseObjectId(entry) ?? []) : []))
    : [];
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: '0.375rem' }}>
      <FieldHeading field={field} />
      <ProjectListEditor
        fieldKey={field.key}
        label={fieldLabel(field)}
        value={ids}
        disabled={disabled}
        onChange={(next) => {
          onChange(field.key, [...next]);
        }}
      />
    </Box>
  );
}

function TextFieldRow({ field, value, disabled, onChange, multiline }: FieldProps & { readonly multiline: boolean }) {
  return (
    <TextField
      size="small"
      label={fieldLabel(field)}
      helperText={field.description}
      multiline={multiline}
      minRows={multiline ? 4 : undefined}
      value={typeof value === 'string' ? value : ''}
      disabled={disabled}
      onChange={(event) => {
        onChange(field.key, event.target.value);
      }}
    />
  );
}

/**
 * A lookup table, not a `switch`, DELIBERATELY (A1): a `switch` over
 * `ConfigWidget`'s dozen variants counts every `case` as a branch under
 * oxlint's `complexity` rule, and `projectList` (this unit's own addition)
 * was the one that finally tipped it over the §3.5 budget (12). Same fix
 * shape as `widgetFor`'s own `arrayWidgetFor` split just above.
 */
const WIDGET_RENDERERS: Record<ConfigWidget, (props: FieldProps) => ReactNode> = {
  boolean: (props) => <BooleanField {...props} />,
  links: (props) => <LinksField {...props} />,
  none: (props) => <UnsupportedField field={props.field} />,
  unavailable: (props) => <UnavailableField field={props.field} value={props.value} />,
  list: (props) => <ListField {...props} />,
  choices: (props) => <ChoiceListField {...props} />,
  projectList: (props) => <ProjectListField {...props} />,
  toolMap: (props) => <ToolMapField {...props} />,
  select: (props) => <SelectField {...props} />,
  number: (props) => <NumberField {...props} />,
  multiline: (props) => <TextFieldRow {...props} multiline />,
  html: (props) => <ConfigurationHtmlField {...props} />,
  text: (props) => <TextFieldRow {...props} multiline={false} />,
};

function FieldRow(props: FieldProps) {
  return WIDGET_RENDERERS[widgetFor(props.field)](props);
}

/** A section with more fields than this shows its group titles. */
const GROUPED_FROM = 5;

/** The fields the section shows, each with the group title that opens its run (or none). */
export function fieldsWithGroupTitles(
  fields: readonly AdminConfigField[],
): readonly { readonly field: AdminConfigField; readonly title: string | undefined }[] {
  const grouped = fields.length > GROUPED_FROM;
  let previous: string | undefined;
  return fields.map((field) => {
    const group = grouped ? field.group : undefined;
    const title = group !== undefined && group !== previous ? group : undefined;
    previous = group;
    return { field, title };
  });
}

/** The key of the field that opens a table: the table is drawn there, once. */
function firstOfTable(fields: readonly AdminConfigField[], name: string): string | undefined {
  return fields.find((field) => field.table?.name === name)?.key;
}

interface FieldBlock {
  readonly title: string | undefined;
  readonly fields: AdminConfigField[];
  /** A run of number fields of one group: drawn side by side, one per row when narrow. */
  readonly numbers: boolean;
}

/** The fields in the order they come, with each run of number fields of a group together. */
export function blocksOf(
  entries: readonly { readonly field: AdminConfigField; readonly title: string | undefined }[],
): readonly FieldBlock[] {
  const blocks: FieldBlock[] = [];
  for (const { field, title } of entries) {
    const numeric = field.table === undefined && widgetFor(field) === 'number';
    const last = blocks.at(-1);
    if (numeric && title === undefined && last?.numbers === true) last.fields.push(field);
    else blocks.push({ title, fields: [field], numbers: numeric });
  }
  return blocks;
}

const numbersSx = {
  display: 'grid',
  gridTemplateColumns: 'repeat(auto-fill, minmax(min(100%, 14rem), 1fr))',
  columnGap: 3,
  rowGap: 3,
  alignItems: 'start',
} as const;

export function ConfigurationSectionForm({
  fields,
  values,
  disabled,
  onChange,
}: {
  readonly fields: readonly AdminConfigField[];
  readonly values: Readonly<Record<string, unknown>>;
  readonly disabled: boolean;
  readonly onChange: (key: string, next: unknown) => void;
}) {
  const visible = fields.filter((field) => isFieldVisible(field, values));
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 3 }}>
      {blocksOf(fieldsWithGroupTitles(visible)).map((block) => {
        const first = block.fields[0] as AdminConfigField;
        if (first.table !== undefined && first.key !== firstOfTable(visible, first.table.name)) return null;
        return (
          <Box key={first.key} sx={{ display: 'flex', flexDirection: 'column', gap: 3 }}>
            {block.title === undefined ? null : (
              <Typography variant="headingSmall" component="h3" sx={{ marginTop: 1 }}>
                {block.title}
              </Typography>
            )}
            {first.table !== undefined ? (
              <ConfigurationTable
                fields={visible.filter((entry) => entry.table?.name === first.table?.name)}
                values={values}
                disabled={disabled}
                onChange={onChange}
              />
            ) : (
              <Box sx={block.numbers ? numbersSx : undefined}>
                {block.fields.map((field) => (
                  <FieldRow key={field.key} field={field} value={values[field.key]} disabled={disabled} onChange={onChange} />
                ))}
              </Box>
            )}
          </Box>
        );
      })}
    </Box>
  );
}
