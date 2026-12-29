/**
 * What a person must enter or pick again after a restore (issue 3920). The list
 * holds names and types, never a value. Each group links to the page where the
 * thing is switched on or connected, in the project the restore wrote to.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Link from '@mui/material/Link';
import Typography from '@mui/material/Typography';

import type { ReconnectListOutput } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { appPageLink } from '@/shared/lib/projectLink';

export interface ReconnectListViewProps {
  readonly reconnect: ReconnectListOutput;
  /** The project the links open; without one the groups name the pages only. */
  readonly projectId?: string | undefined;
}

interface Group {
  readonly id: string;
  readonly title: string;
  readonly hint?: string | undefined;
  readonly lines: readonly string[];
  /** The page of the app where the group is dealt with. */
  readonly path?: string | undefined;
  readonly linkText?: string | undefined;
}

function switchedOffLine(reconnect: ReconnectListOutput): string[] {
  const off = reconnect.switched_off;
  if (off === undefined) return [];
  const lines = [
    off.triggers === undefined ? '' : triggersText(off.triggers),
    off.schedules === undefined ? '' : schedulesText(off.schedules),
    off.webhooks === undefined ? '' : webhooksText(off.webhooks),
    off.heartbeats === undefined ? '' : heartbeatsText(off.heartbeats),
  ];
  return lines.filter((line) => line !== '');
}

// Each text has a form for one and a form for many (`_one`): a count here can be 1.
const triggersText = (count: number): string => (count > 0 ? t('projectBackup.reconnect.triggers', '{{count}} triggers', { count }) : '');
const schedulesText = (count: number): string => (count > 0 ? t('projectBackup.reconnect.schedules', '{{count}} schedules', { count }) : '');
const webhooksText = (count: number): string => (count > 0 ? t('projectBackup.reconnect.webhooksOff', '{{count}} webhooks', { count }) : '');
const heartbeatsText = (count: number): string => (count > 0 ? t('projectBackup.reconnect.heartbeats', '{{count}} heartbeats', { count }) : '');

const disabledMemoryLine = (count: number | undefined): string[] =>
  count === undefined || count === 0 ? [] : [t('projectBackup.reconnect.disabledMemoryCount', '{{count}} entries', { count })];

const pendingLine = (count: number | undefined): string[] =>
  count === undefined || count === 0 ? [] : [t('projectBackup.reconnect.pendingMemoryCount', '{{count}} entries', { count })];

function groupsOf(reconnect: ReconnectListOutput): Group[] {
  const fields = reconnect.toolkit_fields ?? [];
  const fieldsByToolkit = new Map<string, string[]>();
  for (const entry of fields) fieldsByToolkit.set(entry.toolkit, [...(fieldsByToolkit.get(entry.toolkit) ?? []), entry.field]);
  const groups: Group[] = [
    {
      id: 'toolkit-fields',
      title: t('projectBackup.reconnect.toolkitFields', 'Credentials of toolkits to enter again'),
      lines: [...fieldsByToolkit].map(([toolkit, names]) => `${toolkit}: ${names.join(', ')}`),
      path: '/toolkits',
      linkText: t('projectBackup.reconnect.openToolkits', 'Open the toolkits'),
    },
    {
      id: 'configurations',
      title: t('projectBackup.reconnect.configurations', 'Saved credentials and providers to pick again'),
      lines: (reconnect.configurations ?? []).map((entry) => `${entry.title} (${entry.type})`),
      path: '/credentials',
      linkText: t('projectBackup.reconnect.openCredentials', 'Open the credentials'),
    },
    {
      id: 'secret-names',
      title: t('projectBackup.reconnect.secretNames', 'Secrets that agents refer to'),
      hint: t('projectBackup.reconnect.secretNamesHint', 'Create each secret with the same name.'),
      lines: reconnect.secret_names ?? [],
      path: '/settings/secrets',
      linkText: t('projectBackup.reconnect.openSecrets', 'Open the secrets'),
    },
    {
      id: 'enter-again',
      title: t('projectBackup.reconnect.enterAgain', 'Values hidden from people, to enter again'),
      lines: reconnect.enter_again ?? [],
    },
    {
      id: 'secret-hosts',
      title: t('projectBackup.reconnect.secretHosts', 'Allowed hosts to set again'),
      hint: t('projectBackup.reconnect.secretHostsHint', 'The list is in the file, the value is not. Set these hosts on the secret again.'),
      lines: (reconnect.secret_hosts ?? []).map((entry) => `${entry.name}: ${entry.hosts.join(', ')}`),
      path: '/settings/secrets',
      linkText: t('projectBackup.reconnect.openSecrets', 'Open the secrets'),
    },
    {
      id: 'secrets-kept',
      title: t('projectBackup.reconnect.secretsKept', 'Secrets that the project already had'),
      hint: t('projectBackup.reconnect.secretsKeptHint', 'They were not changed.'),
      lines: reconnect.secrets_kept ?? [],
    },
    {
      id: 'hosts-missing',
      title: t('projectBackup.reconnect.hostsMissing', 'Secrets that need their allowed hosts'),
      hint: t('projectBackup.reconnect.hostsMissingHint', 'They came without a list of allowed hosts and have none until a person sets one.'),
      lines: reconnect.hosts_missing ?? [],
      path: '/settings/secrets',
      linkText: t('projectBackup.reconnect.openSecrets', 'Open the secrets'),
    },
  ];
  return [...groups, ...laterGroups(reconnect)].filter((group) => group.lines.length > 0);
}

function laterGroups(reconnect: ReconnectListOutput): Group[] {
  const groups: Group[] = [
    {
      id: 'models',
      title: t('projectBackup.reconnect.models', 'Models this platform does not have'),
      hint: t('projectBackup.reconnect.modelsHint', 'The agent uses the default model of the project until you choose another.'),
      lines: reconnect.models_missing ?? [],
      path: '/settings/model-configuration',
      linkText: t('projectBackup.reconnect.openModels', 'Open the AI providers'),
    },
    {
      id: 'switched-off',
      title: t('projectBackup.reconnect.switchedOff', 'Switched off until you switch them on'),
      hint: t('projectBackup.reconnect.webhooksHint', 'Use Regenerate on the webhook to see its new secret once.'),
      lines: switchedOffLine(reconnect),
      path: '/pipelines',
      linkText: t('projectBackup.reconnect.openPipelines', 'Open the pipelines'),
    },
    {
      id: 'needs-indexing',
      title: t('projectBackup.reconnect.needsIndexing', 'Toolkits that need indexing again'),
      lines: reconnect.needs_indexing ?? [],
      path: '/toolkits',
      linkText: t('projectBackup.reconnect.openToolkits', 'Open the toolkits'),
    },
    {
      id: 'pending-memory',
      title: t('projectBackup.reconnect.pendingMemory', 'Agent memory that waits for approval'),
      hint: t('projectBackup.reconnect.pendingMemoryHint', 'An agent does not read it before the owner of the agent approves it, on the Memory tab of the agent.'),
      lines: pendingLine(reconnect.pending_memory),
      path: '/agents',
      linkText: t('projectBackup.reconnect.openAgents', 'Open the agents'),
    },
    {
      id: 'disabled-memory',
      title: t('projectBackup.reconnect.disabledMemory', 'Personal memory that came back switched off'),
      hint: t('projectBackup.reconnect.disabledMemoryHint', 'A switched-off entry is not read into a chat. Turn on the entries you want.'),
      lines: disabledMemoryLine(reconnect.disabled_memory),
    },
    {
      id: 'members-not-found',
      title: t('projectBackup.reconnect.membersNotFound', 'People who were not found'),
      hint: t('projectBackup.reconnect.membersNotFoundHint', 'Nobody is created or invited by a restore. Invite them to the project if they need access.'),
      lines: reconnect.members_not_found ?? [],
      path: '/settings/users',
      linkText: t('projectBackup.reconnect.openUsers', 'Open the members'),
    },
  ];
  return groups;
}

function GroupLink({ group, projectId }: { readonly group: Group; readonly projectId: string | undefined }): ReactNode {
  if (group.path === undefined || group.linkText === undefined || projectId === undefined) return null;
  const href = appPageLink(`/${encodeURIComponent(projectId)}${group.path}`);
  if (href === null) return null;
  return (
    <Link href={href} variant="bodySmall" data-testid={`backup-reconnect-link-${group.id}`}>
      {group.linkText}
    </Link>
  );
}

export function ReconnectListView({ reconnect, projectId }: ReconnectListViewProps): ReactNode {
  const groups = groupsOf(reconnect);
  if (groups.length === 0) {
    return (
      <Typography variant="bodyMedium" data-testid="backup-reconnect-empty">
        {t('projectBackup.reconnect.empty', 'There is nothing to connect again.')}
      </Typography>
    );
  }
  return (
    <Box component="ul" sx={listSx} data-testid="backup-reconnect">
      {groups.map((group) => (
        <Box component="li" key={group.id} sx={itemSx} data-testid={`backup-reconnect-${group.id}`}>
          <Typography variant="labelMedium" component="div">
            {group.title}
          </Typography>
          {group.hint === undefined ? null : (
            <Typography variant="bodySmall" component="div" sx={mutedSx}>
              {group.hint}
            </Typography>
          )}
          <Box component="ul" sx={linesSx}>
            {group.lines.map((line) => (
              <Typography key={line} component="li" variant="bodySmall">
                {line}
              </Typography>
            ))}
          </Box>
          <GroupLink group={group} projectId={projectId} />
        </Box>
      ))}
    </Box>
  );
}

const listSx = { display: 'flex', flexDirection: 'column', gap: 2, margin: 0, padding: 0, listStyle: 'none' } as const;
const itemSx = { display: 'flex', flexDirection: 'column', gap: 0.5 } as const;
const linesSx = { margin: 0, paddingLeft: 3 } as const;
const mutedSx = { color: 'role.textMuted' } as const;
