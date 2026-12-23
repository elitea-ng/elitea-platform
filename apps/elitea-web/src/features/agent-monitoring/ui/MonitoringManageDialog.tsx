/**
 * Manage agents: tick the agents the project watches and save the list once.
 * The dialog refuses more than the limit and says how many to untick; the
 * server holds the limit too, for two people who save at the same moment.
 */
import type { ReactNode } from 'react';
import { useState } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import FormControlLabel from '@mui/material/FormControlLabel';
import LinearProgress from '@mui/material/LinearProgress';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { useListApplications } from '@/shared/api/generated/applications/applications';
import type { Application, MonitoringAgent } from '@/shared/api/generated/model';
import { unwrapListPage } from '@/shared/api/unwrap';
import { t } from '@/shared/i18n';
import { BaseCheckbox } from '@/shared/ui/BaseCheckbox';
import { BaseModal } from '@/shared/ui/BaseModal';
import { SimpleSearchBar } from '@/shared/ui/SimpleSearchBar';
import { wireId } from '@elitea/client-core/ids';

const PAGE_SIZE = 50;

export interface WatchListChange {
  readonly added: readonly number[];
  readonly removed: readonly number[];
}

export interface MonitoringManageDialogProps {
  readonly projectId: string;
  readonly watched: readonly MonitoringAgent[];
  readonly limit: number;
  readonly saving: boolean;
  readonly onSave: (change: WatchListChange) => void;
  readonly onClose: () => void;
}

interface Choice {
  readonly id: number;
  readonly name: string;
}

/** The watched agents first, then the others; a search shows its matches only. */
function choicesOf(watched: readonly MonitoringAgent[], rows: readonly Application[], searching: boolean): readonly Choice[] {
  const found = rows.map((row) => ({ id: wireId(row.id), name: row.name }));
  if (searching) return found;
  const known = new Set(watched.map((agent) => agent.application_id));
  return [...watched.map((agent) => ({ id: agent.application_id, name: agent.name })), ...found.filter((row) => !known.has(row.id))];
}

export function MonitoringManageDialog({ projectId, watched, limit, saving, onSave, onClose }: MonitoringManageDialogProps): ReactNode {
  const [ticked, setTicked] = useState<ReadonlySet<number>>(() => new Set(watched.map((agent) => agent.application_id)));
  const [search, setSearch] = useState('');
  const query = search.trim();
  const list = useListApplications(projectId, { agents_type: 'classic', limit: PAGE_SIZE + watched.length, ...(query === '' ? {} : { query }) });
  const { rows, total } = unwrapListPage<Application>(list.data, 'listApplications(monitoring picker)');
  const choices = choicesOf(watched, rows, query !== '');
  const over = ticked.size - limit;
  const before = new Set(watched.map((agent) => agent.application_id));
  const change: WatchListChange = {
    added: [...ticked].filter((id) => !before.has(id)),
    removed: [...before].filter((id) => !ticked.has(id)),
  };
  const toggle = (id: number): void => {
    const next = new Set(ticked);
    if (!next.delete(id)) next.add(id);
    setTicked(next);
  };
  return (
    <BaseModal
      open
      title={t('features.agentMonitoring.manage.title', 'Manage agents')}
      onClose={onClose}
      onConfirm={() => onSave(change)}
      data-testid="agent-monitoring-manage-dialog"
      actions={{
        confirmText: t('features.agentMonitoring.manage.save', 'Save'),
        confirming: saving,
        confirmDisabled: over > 0 || change.added.length + change.removed.length === 0,
      }}
      content={
        <Box sx={bodySx}>
          <Typography variant="bodyMedium">
            {t('features.agentMonitoring.manage.help', 'Pick the agents whose quality you want to follow. A project can monitor up to {{max}}. A new agent starts in Live mode.', { max: limit })}
          </Typography>
          <SimpleSearchBar
            value={search}
            onChange={setSearch}
            placeholder={t('features.agentMonitoring.manage.search', 'Search agents')}
            aria-label={t('features.agentMonitoring.manage.search', 'Search agents')}
            data-testid="agent-monitoring-manage-search"
          />
          {list.isFetching ? <LinearProgress /> : null}
          {list.isError ? (
            <Alert severity="error">{t('features.agentMonitoring.manage.loadError', 'The agents of the project could not be loaded.')}</Alert>
          ) : null}
          <Box sx={listSx}>
            {choices.map((choice) => (
              <FormControlLabel
                key={choice.id}
                data-testid={`agent-monitoring-choice-${choice.id}`}
                control={<BaseCheckbox checked={ticked.has(choice.id)} disabled={saving} onChange={() => toggle(choice.id)} />}
                label={choice.name}
              />
            ))}
          </Box>
          {list.isSuccess && choices.length === 0 ? (
            <Typography variant="bodySmall" color="role.textMuted">
              {t('features.agentMonitoring.manage.none', 'No agents match.')}
            </Typography>
          ) : null}
          {total > rows.length ? (
            <Typography variant="bodySmall" color="role.textMuted">
              {t('features.agentMonitoring.manage.more', 'Search to find the agents that are not listed.')}
            </Typography>
          ) : null}
          <Typography variant="bodySmall" color="role.textMuted" data-testid="agent-monitoring-manage-count">
            {t('features.agentMonitoring.manage.count', '{{count}} of {{max}} selected', { count: ticked.size, max: limit })}
          </Typography>
          {over > 0 ? (
            <Alert severity="warning" role="alert" data-testid="agent-monitoring-manage-over">
              {t('features.agentMonitoring.manage.over', 'A project can monitor at most {{max}} agents. Untick {{count}} to save.', { max: limit, count: over })}
            </Alert>
          ) : null}
        </Box>
      }
    />
  );
}

const bodySx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 1.5, pt: 2 };
const listSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', maxHeight: '40vh', overflow: 'auto', px: 1 };
