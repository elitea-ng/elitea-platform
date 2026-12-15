/**
 * The form of one notification route (E5.6d, issue 2673), in a modal: its
 * name, on or off, the severity and confidence thresholds, the categories
 * and projects it is limited to, whether every floor-type and derived
 * signal matches, the recipients, the channels and the hourly rate cap.
 *
 * The form blocks what the server would refuse and says why
 * (`routeProblems`): for the default route, every change that would leave a
 * floor type without its route. A change that narrows or removes a route is
 * allowed and warned about (`routeWeakening`): the server raises
 * `platform.control_disabled` for it. The server judges both again.
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Autocomplete from '@mui/material/Autocomplete';
import Box from '@mui/material/Box';
import FormControlLabel from '@mui/material/FormControlLabel';
import FormGroup from '@mui/material/FormGroup';
import MenuItem from '@mui/material/MenuItem';
import Stack from '@mui/material/Stack';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import { serverErrorMessage } from '@/shared/api/serverErrorMessage';
import { t } from '@/shared/i18n';
import { BaseCheckbox } from '@/shared/ui/BaseCheckbox';
import { BaseModal } from '@/shared/ui/BaseModal/BaseModal';
import { BaseSwitch } from '@/shared/ui/BaseSwitch';

import type { SecuritySignalRoute, SecuritySignalRouteWrite } from './api/securitySignalRoutesApi';
import { ProjectListEditor } from './ProjectListEditor';
import { SecuritySignalRouteRecipients } from './SecuritySignalRouteRecipients';
import { channelLabel, routeProblemText, routeWeakeningText } from './securitySignalRoutesCopy';
import {
  bodyOfForm,
  formOfRoute,
  NEW_ROUTE_FORM,
  ROUTE_CATEGORIES,
  ROUTE_CHANNELS,
  ROUTE_CONFIDENCES,
  ROUTE_SEVERITIES,
  routeProblems,
  routeWeakening,
  type RouteForm,
} from './securitySignalRoutesModel';
import { confidenceLabel, severityLabel } from './securitySignalLabels';
import { testIdPart } from './testIdPart';

interface PartProps {
  readonly form: RouteForm;
  readonly onChange: (form: RouteForm) => void;
}

function Toggle({ checked, label, testId, onChange }: {
  readonly checked: boolean;
  readonly label: string;
  readonly testId: string;
  readonly onChange: (checked: boolean) => void;
}): ReactNode {
  return (
    <FormControlLabel label={label} control={
      <BaseSwitch checked={checked} onChange={(event) => onChange(event.target.checked)}
        slotProps={{ input: { 'data-testid': testId } as object }} />
    } />
  );
}

function Thresholds({ form, onChange }: PartProps): ReactNode {
  return (
    <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 1.5 }}>
      <TextField select size="small" sx={{ minWidth: '10rem' }} value={form.minSeverity}
        label={t('pages.admin.securityRoutes.field.severity', 'Minimum severity')}
        onChange={(event) => onChange({ ...form, minSeverity: event.target.value })}
        slotProps={{ htmlInput: { 'data-testid': 'security-route-severity' } }}>
        {ROUTE_SEVERITIES.map((entry) => <MenuItem key={entry} value={entry}>{severityLabel(entry)}</MenuItem>)}
      </TextField>
      <TextField select size="small" sx={{ minWidth: '10rem' }} value={form.minConfidence}
        label={t('pages.admin.securityRoutes.field.confidence', 'Minimum confidence')}
        onChange={(event) => onChange({ ...form, minConfidence: event.target.value })}
        slotProps={{ htmlInput: { 'data-testid': 'security-route-confidence' } }}>
        {ROUTE_CONFIDENCES.map((entry) => <MenuItem key={entry} value={entry}>{confidenceLabel(entry)}</MenuItem>)}
      </TextField>
    </Box>
  );
}

function Filters({ form, onChange }: PartProps): ReactNode {
  return (
    <>
      <Autocomplete multiple freeSolo options={[...ROUTE_CATEGORIES]} value={[...form.categories]}
        onChange={(_event, next) => onChange({ ...form, categories: next.map((entry) => entry.trim()).filter((entry) => entry !== '') })}
        renderInput={(params) => (
          <TextField {...params} size="small" label={t('pages.admin.securityRoutes.field.categories', 'Categories (empty: every category)')}
            slotProps={{ ...params.slotProps, htmlInput: { ...params.slotProps.htmlInput, 'data-testid': 'security-route-categories' } }} />
        )}
      />
      <ProjectListEditor fieldKey="security-route" value={form.projectIds}
        label={t('pages.admin.securityRoutes.field.projects', 'Projects (empty: every project)')}
        onChange={(next) => onChange({ ...form, projectIds: next })} />
      <Toggle checked={form.includeFloorTypes} testId="security-route-floor"
        label={t('pages.admin.securityRoutes.field.floor', 'Every floor-type signal, whatever its severity')}
        onChange={(checked) => onChange({ ...form, includeFloorTypes: checked })} />
      <Toggle checked={form.includeDerived} testId="security-route-derived"
        label={t('pages.admin.securityRoutes.field.derived', 'Every derived signal, whatever its severity')}
        onChange={(checked) => onChange({ ...form, includeDerived: checked })} />
    </>
  );
}

function Delivery({ form, onChange }: PartProps): ReactNode {
  const toggle = (channel: string, on: boolean): string[] =>
    ROUTE_CHANNELS.filter((entry) => (entry === channel ? on : form.channels.includes(entry)));
  return (
    <>
      <FormGroup row aria-label={t('pages.admin.securityRoutes.field.channels', 'Channels')}>
        {ROUTE_CHANNELS.map((channel) => (
          <FormControlLabel key={channel} label={channelLabel(channel)} control={
            <BaseCheckbox size="small" checked={form.channels.includes(channel)}
              onChange={(event) => onChange({ ...form, channels: toggle(channel, event.target.checked) })}
              slotProps={{ input: { 'data-testid': `security-route-channel-${testIdPart(channel)}` } as object }} />
          } />
        ))}
      </FormGroup>
      <TextField size="small" sx={{ maxWidth: '14rem' }} value={form.rateCap}
        label={t('pages.admin.securityRoutes.field.rateCap', 'At most, per hour')}
        onChange={(event) => onChange({ ...form, rateCap: event.target.value })}
        slotProps={{ htmlInput: { inputMode: 'numeric', 'data-testid': 'security-route-rate-cap' } }} />
    </>
  );
}

function Problems({ route, form }: { readonly route: SecuritySignalRoute | undefined; readonly form: RouteForm }): ReactNode {
  const problems = routeProblems(route, form);
  const weakening = problems.length === 0 ? routeWeakening(route, form) : undefined;
  return (
    <>
      {problems.length === 0 ? null : (
        <Alert severity="error" data-testid="security-route-problems">
          <Box component="ul" sx={{ m: 0, pl: 2 }}>
            {problems.map((problem) => <li key={problem} data-problem={problem}>{routeProblemText(problem)}</li>)}
          </Box>
        </Alert>
      )}
      {weakening === undefined ? null : (
        <Alert severity="warning" data-testid="security-route-weakening" data-kind={weakening}>{routeWeakeningText(weakening)}</Alert>
      )}
    </>
  );
}

export interface SecuritySignalRouteFormProps {
  /** The route to edit; undefined for a new one. */
  readonly route: SecuritySignalRoute | undefined;
  readonly busy: boolean;
  readonly error: Error | null;
  readonly onClose: () => void;
  readonly onSave: (body: SecuritySignalRouteWrite) => void;
}

export function SecuritySignalRouteForm({ route, busy, error, onClose, onSave }: SecuritySignalRouteFormProps): ReactNode {
  const [form, setForm] = useState<RouteForm>(() => (route === undefined ? NEW_ROUTE_FORM : formOfRoute(route)));
  const blocked = routeProblems(route, form).length > 0;
  return (
    <BaseModal open variant="complex" fullscreen="wide" data-testid="security-route-form" onClose={onClose}
      title={route === undefined ? t('pages.admin.securityRoutes.form.new', 'New route') : t('pages.admin.securityRoutes.form.edit', 'Edit route')}
      onConfirm={() => { if (!blocked) onSave(bodyOfForm(form)); }}
      actions={{ confirmText: t('pages.admin.securityRoutes.form.save', 'Save route'), confirming: busy, confirmDisabled: blocked }}
      content={
        <Stack spacing={2}>
          {route?.is_default === true ? (
            <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} data-testid="security-route-default-note">
              {t('pages.admin.securityRoutes.form.defaultNote', 'The default route carries every floor-type signal. It cannot be deleted, switched off or limited to projects or categories.')}
            </Typography>
          ) : null}
          <TextField size="small" value={form.name} label={t('pages.admin.securityRoutes.field.name', 'Name')}
            onChange={(event) => setForm({ ...form, name: event.target.value })}
            slotProps={{ htmlInput: { maxLength: 128, 'data-testid': 'security-route-name' } }} />
          <Toggle checked={form.enabled} testId="security-route-enabled"
            label={t('pages.admin.securityRoutes.field.enabled', 'Route is on')}
            onChange={(checked) => setForm({ ...form, enabled: checked })} />
          <Thresholds form={form} onChange={setForm} />
          <Filters form={form} onChange={setForm} />
          <SecuritySignalRouteRecipients form={form} disabled={false} onChange={setForm} />
          <Delivery form={form} onChange={setForm} />
          <Problems route={route} form={form} />
          {error === null ? null : (
            <Alert severity="error" data-testid="security-route-save-error">
              {serverErrorMessage(error, t('pages.admin.securityRoutes.saveError', 'The route could not be saved.'))}
            </Alert>
          )}
        </Stack>
      }
    />
  );
}
