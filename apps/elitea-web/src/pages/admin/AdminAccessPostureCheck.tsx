/**
 * One check of the access posture list (R2.14c, issue 2608): its title, its
 * state, the server's finding with any operator command as copyable code,
 * and its facts (people, roles, sealed credentials, elevations).
 *
 * Only a `fail` that does not pass is drawn as a failure. A `warn` or an
 * `info` that needs attention is drawn as a warning or a note: neither looks
 * like an error.
 */
import type { ReactNode } from 'react';

import ContentCopyIcon from '@mui/icons-material/ContentCopy';
import Box from '@mui/material/Box';
import Chip from '@mui/material/Chip';
import IconButton from '@mui/material/IconButton';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';

import type { AccessPostureFacts } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { handleCopy } from '@/shared/lib/clipboard';

import { AccessLegacyPermissions } from './AccessLegacyPermissions';
import { severityOf, type AccessPostureCheck } from './api/adminAccessPostureApi';
import { postureCheckTitle } from './accessPostureCopy';

/** The check that names the custom roles with a legacy permission (R4.5): it shows them with their replacement. */
const LEGACY_PERMISSION_CHECK = 'custom_role_legacy_permission';

/** The operator commands a finding can name; they render as copyable code. */
const COMMAND_PREFIX = 'elitea-main ';

/**
 * A command with a placeholder (`<role>`, `<id>`) is not runnable as it is:
 * it renders as code, without a copy button.
 */
function isRunnableCommand(part: string): boolean {
  return part.startsWith(COMMAND_PREFIX) && !part.includes('<');
}

function CopyableCommand({ command }: { readonly command: string }): ReactNode {
  const label = t('pages.admin.access.posture.copyCommand', 'Copy the command');
  return (
    <Box component="span" sx={{ display: 'inline-flex', alignItems: 'center', gap: 0.5 }}>
      <Box component="code" data-testid="admin-access-posture-command">
        {command}
      </Box>
      <Tooltip title={label}>
        <IconButton
          size="small"
          aria-label={label}
          onClick={() => {
            void handleCopy(command);
          }}
        >
          <ContentCopyIcon fontSize="inherit" />
        </IconButton>
      </Tooltip>
    </Box>
  );
}

/** The finding, with each back-quoted part as code and each command copyable. */
function FindingText({ text }: { readonly text: string }): ReactNode {
  const parts = text.split('`');
  return (
    <Typography variant="bodySmall" component="div" data-testid="admin-access-posture-text">
      {parts.map((part, index) => {
        // An odd part sits between two back quotes. A key by position: the
        // text is static for one render, and parts may repeat.
        const key = `${String(index)}-${part}`;
        if (index % 2 === 0) return <span key={key}>{part}</span>;
        if (isRunnableCommand(part)) return <CopyableCommand key={key} command={part} />;
        return (
          <Box component="code" key={key}>
            {part}
          </Box>
        );
      })}
    </Typography>
  );
}

function personName(person: AccessPostureFacts['people'][number]): string {
  if (person.name !== '' && person.email !== '') return `${person.name} <${person.email}>`;
  return person.email !== '' ? person.email : person.name;
}

function FactList({ label, items, testId }: { readonly label: string; readonly items: readonly string[]; readonly testId: string }): ReactNode {
  if (items.length === 0) return null;
  return (
    <Typography variant="bodySmall" component="div" data-testid={testId}>
      {label}: {items.join('; ')}
    </Typography>
  );
}

/** A credential by its label (when it has one) and always its id, which the operator commands take. */
function credentialText(credential: AccessPostureFacts['credentials'][number]): string {
  return t('pages.admin.access.posture.credentialFact', '{{label}} {{id}} ({{level}}, expires {{expires}})', {
    label: credential.label,
    id: credential.id,
    level: credential.level,
    expires: credential.expires_at.slice(0, 10),
  }).trim();
}

function Facts({ facts }: { readonly facts: AccessPostureFacts }): ReactNode {
  return (
    <>
      <FactList
        label={t('pages.admin.access.posture.facts.people', 'People')}
        items={facts.people.map(personName)}
        testId="admin-access-posture-people"
      />
      <FactList
        label={t('pages.admin.access.posture.facts.roles', 'Roles')}
        items={facts.roles}
        testId="admin-access-posture-roles"
      />
      <FactList
        label={t('pages.admin.access.posture.facts.credentials', 'Sealed credentials')}
        items={facts.credentials.map(credentialText)}
        testId="admin-access-posture-credentials"
      />
      <FactList
        label={t('pages.admin.access.posture.facts.elevations', 'Elevations')}
        items={facts.elevations}
        testId="admin-access-posture-elevations"
      />
    </>
  );
}

/** How a check's state is drawn: a failure only for a `fail` that does not pass. */
function StateChip({ check }: { readonly check: AccessPostureCheck }): ReactNode {
  if (check.state === 'pass') {
    return <Chip size="small" variant="outlined" color="success" label={t('pages.admin.access.posture.state.pass', 'Passes')} />;
  }
  switch (severityOf(check)) {
    case 'fail':
      return <Chip size="small" color="error" label={t('pages.admin.access.posture.state.fail', 'Fails')} />;
    case 'warn':
      return <Chip size="small" variant="outlined" color="warning" label={t('pages.admin.access.posture.state.warn', 'Needs attention')} />;
    case 'info':
    default:
      return <Chip size="small" variant="outlined" color="info" label={t('pages.admin.access.posture.state.info', 'Worth knowing')} />;
  }
}

export function AdminAccessPostureCheck({ check }: { readonly check: AccessPostureCheck }): ReactNode {
  const title = postureCheckTitle(check.id) ?? `${check.id} (${check.severity})`;
  return (
    <Box
      component="li"
      sx={{ display: 'flex', flexDirection: 'column', gap: 0.5, py: 1 }}
      data-testid={`admin-access-posture-check-${check.id}`}
      data-severity={check.severity}
      data-state={check.state}
    >
      <Box sx={{ display: 'flex', alignItems: 'center', gap: 1 }}>
        <Typography variant="bodyMedium" component="div">
          {title}
        </Typography>
        <StateChip check={check} />
      </Box>
      <FindingText text={check.text} />
      <Facts facts={check.facts} />
      {check.id === LEGACY_PERMISSION_CHECK && check.state !== 'pass' ? <AccessLegacyPermissions /> : null}
    </Box>
  );
}
