/**
 * The field groups of the export sink dialogs (ADR-0058 section 6; E4.17
 * issue 2666, reused by the project form E4.13b issue 2664): the sink's
 * definition, its authentication options, and its filter and content level.
 * The identity mode and the secrets have their own files
 * (`AdminSinkIdentityField`, `AdminSinkSecretFields`). Each group offers only
 * what the profile and the chosen type and format allow
 * (`adminSinkCatalog`), so the form never offers a combination the server
 * would refuse.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import FormControlLabel from '@mui/material/FormControlLabel';
import TextField from '@mui/material/TextField';

import { t } from '@/shared/i18n';
import { BaseCheckbox } from '@/shared/ui/BaseCheckbox';

import {
  authModesFor,
  framingsFor,
  isContentLevel,
  isSinkType,
  OAUTH2,
  SEVERITIES,
  SPLUNK_HEC,
  takesBatchBytes,
  takesEgressAllowlist,
  type SinkProfile,
} from './adminSinkCatalog';
import { authModeLabel, contentLevelLabel, refusalSentence } from './adminSinkCopy';
import type { SinkForm, SinkFormErrors } from './adminSinkForm';
import { withAuthMode, withFormat, withType } from './adminSinkFormChanges';

export type SinkFormUpdate = (next: (previous: SinkForm) => SinkForm) => void;

export interface SinkFieldGroupProps {
  readonly form: SinkForm;
  readonly update: SinkFormUpdate;
  readonly errors: SinkFormErrors;
  readonly profile: SinkProfile;
  /** Editing: the name and the type do not change. */
  readonly editing: boolean;
}

/** The sentence of the field's refusal code, if any. */
export function errorText(errors: SinkFormErrors, key: string): string | undefined {
  const code = errors[key];
  return code === undefined ? undefined : (refusalSentence(code) ?? code);
}

interface SelectProps {
  readonly label: string;
  readonly value: string;
  readonly options: readonly { readonly value: string; readonly label: string }[];
  readonly onChange: (value: string) => void;
  readonly testId: string;
  readonly disabled?: boolean | undefined;
  readonly error?: string | undefined;
  readonly help?: string | undefined;
}

export function SinkSelect({ label, value, options, onChange, testId, disabled, error, help }: SelectProps): ReactNode {
  return (
    <TextField
      select
      fullWidth
      size="small"
      label={label}
      value={value}
      disabled={disabled === true}
      error={error !== undefined}
      helperText={error ?? help}
      onChange={(event) => onChange(event.target.value)}
      slotProps={{ select: { native: true }, inputLabel: { shrink: true }, htmlInput: { 'data-testid': testId } }}
    >
      {options.map((option) => (
        <option key={option.value} value={option.value}>
          {option.label}
        </option>
      ))}
    </TextField>
  );
}

interface TextProps {
  readonly label: string;
  readonly value: string;
  readonly onChange: (value: string) => void;
  readonly testId: string;
  readonly disabled?: boolean | undefined;
  readonly error?: string | undefined;
  readonly help?: string | undefined;
  readonly required?: boolean | undefined;
  /** An input type other than text (`datetime-local` for the backfill start). */
  readonly type?: string | undefined;
}

export function SinkText({
  label,
  value,
  onChange,
  testId,
  disabled,
  error,
  help,
  required,
  type,
}: TextProps): ReactNode {
  return (
    <TextField
      fullWidth
      size="small"
      type={type ?? 'text'}
      label={label}
      value={value}
      required={required === true}
      disabled={disabled === true}
      error={error !== undefined}
      helperText={error ?? help}
      onChange={(event) => onChange(event.target.value)}
      slotProps={{ htmlInput: { 'data-testid': testId }, inputLabel: type === undefined ? {} : { shrink: true } }}
    />
  );
}

const plain = (values: readonly string[]) => values.map((value) => ({ value, label: value }));

function BatchAndAllowlist({ form, update, errors, editing }: SinkFieldGroupProps): ReactNode {
  return (
    <>
      {takesBatchBytes(form.type) && !editing ? (
        <SinkText
          label={t('pages.admin.sinkForm.maxBatchBytes', 'Largest batch in bytes')}
          value={form.maxBatchBytes}
          onChange={(value) => update((previous) => ({ ...previous, maxBatchBytes: value }))}
          testId="sink-max-batch-bytes"
          error={errorText(errors, 'maxBatchBytes')}
          help={t('pages.admin.sinkForm.maxBatchBytesHelp', 'From 16384 to 4194304. Empty keeps the default.')}
        />
      ) : null}
      {takesEgressAllowlist(form.type) ? (
        <SinkText
          label={t('pages.admin.sinkForm.egressAllowlist', 'Egress allowlist')}
          value={form.egressAllowlist}
          onChange={(value) => update((previous) => ({ ...previous, egressAllowlist: value }))}
          testId="sink-egress-allowlist"
          help={t(
            'pages.admin.sinkForm.egressAllowlistHelp',
            'Hosts, *. wildcards or CIDR blocks the sink may connect to, separated by commas. Needed for a plain http receiver.',
          )}
        />
      ) : null}
    </>
  );
}

export function SinkDefinitionFields(props: SinkFieldGroupProps): ReactNode {
  const { form, update, errors, profile, editing } = props;
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 2 }}>
      <SinkText
        label={t('pages.admin.sinkForm.name', 'Name')}
        value={form.name}
        onChange={(value) => update((previous) => ({ ...previous, name: value }))}
        testId="sink-name"
        required
        disabled={editing}
        error={errorText(errors, 'name')}
        help={t(
          'pages.admin.sinkForm.nameHelp',
          'Lower-case letters, digits and underscores. It does not change later.',
        )}
      />
      {profile.types.length > 1 ? (
        <SinkSelect
          label={t('pages.admin.sinkForm.type', 'Type')}
          value={form.type}
          options={plain(profile.types)}
          onChange={(value) => {
            if (isSinkType(value)) update((previous) => withType(previous, value, profile));
          }}
          testId="sink-type"
          disabled={editing}
        />
      ) : null}
      <SinkText
        label={t('pages.admin.sinkForm.target', 'Target')}
        value={form.target}
        onChange={(value) => update((previous) => ({ ...previous, target: value }))}
        testId="sink-target"
        required
        error={errorText(errors, 'target')}
        help={t(
          'pages.admin.sinkForm.targetHelp',
          'The receiver URL (host:port for OTLP over gRPC, syslog+tls://host:port for syslog), on the operator allowlist. Never put a token in it.',
        )}
      />
      <SinkSelect
        label={t('pages.admin.sinkForm.format', 'Format')}
        value={form.format}
        options={plain(profile.formats(form.type))}
        onChange={(value) => update((previous) => withFormat(previous, value))}
        testId="sink-format"
        error={errorText(errors, 'format')}
      />
      <SinkSelect
        label={t('pages.admin.sinkForm.framing', 'Framing')}
        value={form.framing}
        options={plain(framingsFor(form.type, form.format))}
        onChange={(value) => update((previous) => ({ ...previous, framing: value }))}
        testId="sink-framing"
        error={errorText(errors, 'framing')}
      />
      <BatchAndAllowlist {...props} />
      <FormControlLabel
        label={t('pages.admin.sinkForm.enabled', 'Deliver to this sink')}
        control={
          <BaseCheckbox
            checked={form.enabled}
            onChange={(event) => {
              const enabled = event.target.checked;
              update((previous) => ({ ...previous, enabled }));
            }}
          />
        }
      />
    </Box>
  );
}

function HecOptions({ form, update, errors }: SinkFieldGroupProps): ReactNode {
  return (
    <>
      <SinkSelect
        label={t('pages.admin.sinkForm.hecAck', 'Indexer acknowledgement')}
        value={form.hecAck}
        options={[
          { value: '', label: t('pages.admin.sinkForm.hecAckChoose', 'Choose one') },
          { value: 'required', label: t('pages.admin.sinkForm.hecAckRequired', 'required (Splunk Enterprise)') },
          { value: 'off', label: t('pages.admin.sinkForm.hecAckOff', 'off (Splunk Cloud Platform)') },
        ]}
        onChange={(value) => update((previous) => ({ ...previous, hecAck: value }))}
        testId="sink-hec-ack"
        error={errorText(errors, 'hecAck')}
      />
      <SinkText
        label={t('pages.admin.sinkForm.hecIndex', 'Index')}
        value={form.hecIndex}
        onChange={(value) => update((previous) => ({ ...previous, hecIndex: value }))}
        testId="sink-hec-index"
      />
    </>
  );
}

function OAuthOptions({ form, update, errors }: SinkFieldGroupProps): ReactNode {
  const error = errorText(errors, 'oauth');
  return (
    <>
      <SinkText
        label={t('pages.admin.sinkForm.oauthTokenUrl', 'Token URL')}
        value={form.oauthTokenUrl}
        onChange={(value) => update((previous) => ({ ...previous, oauthTokenUrl: value }))}
        testId="sink-oauth-token-url"
        required
        error={error}
      />
      <SinkText
        label={t('pages.admin.sinkForm.oauthClientId', 'Client ID')}
        value={form.oauthClientId}
        onChange={(value) => update((previous) => ({ ...previous, oauthClientId: value }))}
        testId="sink-oauth-client-id"
        required
      />
      <SinkText
        label={t('pages.admin.sinkForm.oauthScope', 'Scope')}
        value={form.oauthScope}
        onChange={(value) => update((previous) => ({ ...previous, oauthScope: value }))}
        testId="sink-oauth-scope"
      />
      <SinkSelect
        label={t('pages.admin.sinkForm.oauthClientAuth', 'Client authentication')}
        value={form.oauthClientAuth}
        options={[
          { value: 'client_secret', label: t('pages.admin.sinkForm.oauthClientSecret', 'Client secret') },
          {
            value: 'client_assertion_certificate',
            label: t('pages.admin.sinkForm.oauthAssertion', 'Client assertion signed with a certificate'),
          },
        ]}
        onChange={(value) =>
          update((previous) => ({
            ...previous,
            oauthClientAuth:
              value === 'client_assertion_certificate' ? 'client_assertion_certificate' : 'client_secret',
          }))
        }
        testId="sink-oauth-client-auth"
      />
    </>
  );
}

export function SinkAuthFields(props: SinkFieldGroupProps): ReactNode {
  const { form, update, errors } = props;
  const modes = authModesFor(form.type, form.format);
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 2 }}>
      <SinkSelect
        label={t('pages.admin.sinkForm.authMode', 'Authentication')}
        value={form.authMode}
        options={modes.map((mode) => ({ value: mode, label: authModeLabel(mode) }))}
        onChange={(value) => update((previous) => withAuthMode(previous, value))}
        testId="sink-auth-mode"
        error={errorText(errors, 'authMode')}
      />
      {form.format === SPLUNK_HEC ? <HecOptions {...props} /> : null}
      {form.authMode === OAUTH2 ? <OAuthOptions {...props} /> : null}
    </Box>
  );
}

/** The levels the profile offers, and a stored level above them, which stays shown as it is. */
function levelOptions(levels: readonly string[], stored: string): { value: string; label: string }[] {
  const shown = levels.includes(stored) ? levels : [...levels, stored];
  return shown.map((level) => ({ value: level, label: contentLevelLabel(level) }));
}

export function SinkFilterFields({ form, update, errors, profile }: SinkFieldGroupProps): ReactNode {
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 2 }} data-testid="sink-filter">
      <SinkText
        label={t('pages.admin.sinkForm.sources', 'Sources')}
        value={form.sources}
        onChange={(value) => update((previous) => ({ ...previous, sources: value }))}
        testId="sink-filter-sources"
        help={t('pages.admin.sinkForm.filterHelp', 'Separated by commas. Empty admits every value.')}
      />
      <SinkSelect
        label={t('pages.admin.sinkForm.minSeverity', 'Minimum severity')}
        value={form.minSeverity}
        options={[{ value: '', label: t('pages.admin.sinkForm.anySeverity', 'Any') }, ...plain(SEVERITIES)]}
        onChange={(value) => update((previous) => ({ ...previous, minSeverity: value }))}
        testId="sink-filter-min-severity"
      />
      <SinkText
        label={t('pages.admin.sinkForm.categories', 'Categories')}
        value={form.categories}
        onChange={(value) => update((previous) => ({ ...previous, categories: value }))}
        testId="sink-filter-categories"
      />
      {profile.kind === 'administrator' ? (
        <SinkText
          label={t('pages.admin.sinkForm.projects', 'Project IDs')}
          value={form.projects}
          onChange={(value) => update((previous) => ({ ...previous, projects: value }))}
          testId="sink-filter-projects"
          error={errorText(errors, 'projects')}
        />
      ) : null}
      <SinkText
        label={t('pages.admin.sinkForm.types', 'Event and signal types')}
        value={form.types}
        onChange={(value) => update((previous) => ({ ...previous, types: value }))}
        testId="sink-filter-types"
      />
      <SinkSelect
        label={t('pages.admin.sinkForm.contentLevel', 'Content level')}
        value={form.contentLevel}
        options={levelOptions(profile.contentLevels, form.contentLevel)}
        onChange={(value) => {
          if (isContentLevel(value)) update((previous) => ({ ...previous, contentLevel: value }));
        }}
        testId="sink-content-level"
        error={errorText(errors, 'contentLevel')}
      />
    </Box>
  );
}
