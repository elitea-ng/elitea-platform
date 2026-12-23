/**
 * The picker that adds an agent to the watch list: a search over the
 * project's agents, the same way the team editor finds them. Agents already
 * watched are left out of the options.
 */
import type { ReactNode, SyntheticEvent } from 'react';
import { useState } from 'react';

import Autocomplete from '@mui/material/Autocomplete';
import TextField from '@mui/material/TextField';

import { useListApplications } from '@/shared/api/generated/applications/applications';
import type { Application } from '@/shared/api/generated/model';
import { unwrapListPage } from '@/shared/api/unwrap';
import { t } from '@/shared/i18n';
import { useDebounce } from '@/shared/lib/useDebounce';

const PICKER_PAGE_SIZE = 50;
const SEARCH_DELAY_MS = 250;

export interface MonitoringAgentPickerProps {
  readonly projectId: string;
  readonly watchedIds: ReadonlySet<number>;
  readonly disabled: boolean;
  readonly onPick: (agent: Application) => void;
}

export function MonitoringAgentPicker({ projectId, watchedIds, disabled, onPick }: MonitoringAgentPickerProps): ReactNode {
  const [input, setInput] = useState('');
  const search = useDebounce(input.trim(), SEARCH_DELAY_MS);
  const params = { agents_type: 'classic', limit: PICKER_PAGE_SIZE + watchedIds.size, ...(search === '' ? {} : { query: search }) };
  const list = useListApplications(projectId, params, { query: { enabled: projectId !== '' } });
  const { rows } = unwrapListPage<Application>(list.data, 'listApplications(monitoring picker)');
  const options = rows.filter((agent) => !watchedIds.has(Number(agent.id)));

  const pick = (_event: SyntheticEvent, agent: Application | null): void => {
    if (agent === null) return;
    setInput('');
    onPick(agent);
  };

  return (
    <Autocomplete<Application>
      size="small"
      fullWidth
      options={options}
      value={null}
      inputValue={input}
      onInputChange={(_event, value, reason) => {
        if (reason !== 'reset') setInput(value);
      }}
      onChange={pick}
      disabled={disabled}
      loading={list.isFetching}
      filterOptions={(all) => all}
      getOptionLabel={(agent) => agent.name}
      isOptionEqualToValue={(option, value) => option.id === value.id}
      noOptionsText={t('features.agentMonitoring.picker.none', 'No agents match.')}
      loadingText={t('features.agentMonitoring.picker.loading', 'Loading agents…')}
      renderOption={({ key: _byName, ...props }, agent) => (
        <li key={agent.id} {...props} data-testid={`agent-monitoring-add-${agent.id}`}>
          {agent.name}
        </li>
      )}
      renderInput={(inputParams) => (
        <TextField
          {...inputParams}
          label={t('features.agentMonitoring.picker.label', 'Watch an agent')}
          placeholder={t('features.agentMonitoring.picker.placeholder', 'Search the project\'s agents')}
          slotProps={{
            ...inputParams.slotProps,
            htmlInput: { ...inputParams.slotProps.htmlInput, 'data-testid': 'agent-monitoring-add' },
          }}
        />
      )}
    />
  );
}
