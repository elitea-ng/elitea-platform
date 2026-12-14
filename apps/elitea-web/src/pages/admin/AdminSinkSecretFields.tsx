/**
 * The write-only secrets of an export sink (ADR-0058 section 6; E4.17
 * issue 2666, E4.13b issue 2664). A stored secret shows "Set" and a Replace
 * action, never a value: the route returns only the names of the set
 * secrets. A secret field starts empty and is a password field; an untouched
 * field sends nothing (`adminSinkBody.typedSecrets`).
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { StatusChip } from '@/shared/ui/status-chip';

import { errorText, SinkText, type SinkFieldGroupProps } from './AdminSinkFields';
import { isHeaderSecret, MAX_STATIC_HEADERS, secretsFor, type SinkSecretName } from './adminSinkCatalog';
import { secretLabel } from './adminSinkCopy';
import { secretEditable, storedSecret, type SinkRecord } from './adminSinkForm';

export interface SinkSecretFieldsProps extends SinkFieldGroupProps {
  /** The sink being edited, for which secrets are stored; `undefined` for a new sink. */
  readonly record: SinkRecord | undefined;
}

function StoredSecret({
  name,
  onReplace,
}: {
  readonly name: SinkSecretName;
  readonly onReplace: () => void;
}): ReactNode {
  return (
    <Box sx={{ display: 'flex', alignItems: 'center', gap: 1 }} data-testid={`sink-secret-${name}`}>
      <Typography variant="bodySmall" sx={{ color: 'role.text' }}>
        {secretLabel(name)}
      </Typography>
      <StatusChip
        tone="success"
        label={t('pages.admin.sinkForm.secretSet', 'Set')}
        data-testid={`sink-secret-${name}-state`}
      />
      <Button size="small" variant="outlined" onClick={onReplace} data-testid={`sink-secret-${name}-replace`}>
        {t('pages.admin.sinkForm.secretReplace', 'Replace')}
      </Button>
    </Box>
  );
}

function HeaderRows({
  form,
  update,
  errors,
  name,
}: SinkFieldGroupProps & { readonly name: SinkSecretName }): ReactNode {
  const setRow = (index: number, key: 'name' | 'value', value: string) =>
    update((previous) => ({
      ...previous,
      headers: previous.headers.map((header, at) => (at === index ? { ...header, [key]: value } : header)),
    }));
  const error = errorText(errors, `secret.${name}`);
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1 }} data-testid={`sink-secret-${name}`}>
      <Typography variant="labelSmall" sx={{ color: 'role.textMuted' }}>
        {secretLabel(name)}
      </Typography>
      {form.headers.map((header, index) => (
        <Box key={index} sx={{ display: 'flex', gap: 1 }}>
          <SinkText
            label={t('pages.admin.sinkForm.headerName', 'Header name')}
            value={header.name}
            onChange={(value) => setRow(index, 'name', value)}
            testId={`sink-header-name-${index}`}
          />
          <TextField
            fullWidth
            size="small"
            type="password"
            autoComplete="new-password"
            label={t('pages.admin.sinkForm.headerValue', 'Header value')}
            value={header.value}
            onChange={(event) => setRow(index, 'value', event.target.value)}
            slotProps={{ htmlInput: { 'data-testid': `sink-header-value-${index}` } }}
          />
        </Box>
      ))}
      <Box>
        <Button
          size="small"
          variant="outlined"
          disabled={form.headers.length >= MAX_STATIC_HEADERS}
          onClick={() =>
            update((previous) => ({ ...previous, headers: [...previous.headers, { name: '', value: '' }] }))
          }
          data-testid="sink-header-add"
        >
          {t('pages.admin.sinkForm.headerAdd', 'Add header')}
        </Button>
      </Box>
      {error === undefined ? null : (
        <Typography variant="bodySmall" sx={{ color: 'role.danger' }} data-testid={`sink-secret-${name}-error`}>
          {error}
        </Typography>
      )}
    </Box>
  );
}

function TextSecret({
  form,
  update,
  errors,
  name,
}: SinkFieldGroupProps & { readonly name: SinkSecretName }): ReactNode {
  const pem = name === 'oauth_client_key' || name === 'client_key';
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1 }}>
      {name === 'hmac_keys' ? (
        <SinkText
          label={t('pages.admin.sinkForm.hmacKeyId', 'HMAC key ID')}
          value={form.hmacKeyId}
          onChange={(value) => update((previous) => ({ ...previous, hmacKeyId: value }))}
          testId="sink-hmac-key-id"
        />
      ) : null}
      <TextField
        fullWidth
        size="small"
        type={pem ? 'text' : 'password'}
        multiline={pem}
        minRows={pem ? 3 : undefined}
        // A pasted private key is masked like a password field (a textarea
        // has no password type).
        sx={pem ? { '& textarea': { WebkitTextSecurity: 'disc' } } : undefined}
        autoComplete="new-password"
        label={secretLabel(name)}
        value={form.secrets[name] ?? ''}
        onChange={(event) => {
          const value = event.target.value;
          update((previous) => ({ ...previous, secrets: { ...previous.secrets, [name]: value } }));
        }}
        error={errors[`secret.${name}`] !== undefined}
        helperText={
          errorText(errors, `secret.${name}`) ??
          t('pages.admin.sinkForm.secretHelp', 'Sealed when saved and never shown again.')
        }
        slotProps={{ htmlInput: { 'data-testid': `sink-secret-${name}-input` } }}
      />
    </Box>
  );
}

export function SinkSecretFields(props: SinkSecretFieldsProps): ReactNode {
  const { form, update, record } = props;
  const { required, optional } = secretsFor(form.authMode, form.oauthClientAuth);
  const names = [...required, ...optional];
  if (names.length === 0) return null;
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 2 }} data-testid="sink-secrets">
      {names.map((name) => {
        if (!secretEditable(form, record, name)) {
          return (
            <StoredSecret
              key={name}
              name={name}
              onReplace={() => update((previous) => ({ ...previous, replacing: [...previous.replacing, name] }))}
            />
          );
        }
        return isHeaderSecret(name) ? (
          <HeaderRows key={name} {...props} name={name} />
        ) : (
          <TextSecret key={name} {...props} name={name} />
        );
      })}
      {record !== undefined && names.some((name) => storedSecret(record, name)) ? (
        <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
          {t('pages.admin.sinkForm.secretStoredNote', 'A stored secret is kept unless you replace it.')}
        </Typography>
      ) : null}
    </Box>
  );
}
