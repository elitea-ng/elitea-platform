/**
 * A picker that chooses a project, agent, version or toolkit by name (issue
 * 4133), with a search that the server answers a page at a time. It replaces
 * a field in which an operator typed an id. The value is the chosen row (or
 * none); the caller reads its `id`.
 *
 * The list shows the name, and one short word when the row has one (the
 * status of a version, the type of a toolkit). When more rows match, the last
 * entry of the list loads the next page, so a long list is never cut without
 * saying so.
 */
import { useRef, useState, type ReactNode } from 'react';

import Autocomplete from '@mui/material/Autocomplete';
import TextField from '@mui/material/TextField';

import { t } from '@/shared/i18n';
import { useDebounce } from '@/shared/lib/useDebounce';

import { useGovernanceChoices, sourceIsReady, type ChoiceSource, type GovernanceChoice } from './api/governanceChoicesApi';

/** The row that loads the next page. It is never a value. */
const MORE: GovernanceChoice = { id: '\u0000more', name: '' };
const SEARCH_DELAY_MS = 250;

export interface GovernanceChoicePickerProps {
  readonly source: ChoiceSource;
  readonly value: GovernanceChoice | null;
  readonly label: string;
  readonly testId: string;
  /** What to say while the source is incomplete (for example, the project is not chosen yet). */
  readonly waitingFor?: string;
  readonly required?: boolean;
  readonly onChange: (choice: GovernanceChoice | null) => void;
}

function optionLabel(choice: GovernanceChoice): string {
  return choice.name === '' ? choice.id : choice.name;
}

function helperText(failed: boolean, empty: boolean, waiting: string | undefined, ready: boolean): string | undefined {
  if (!ready) return waiting;
  if (failed) return t('pages.admin.agentGovernance.picker.failed', 'The list could not be loaded. You may lack the right to read it.');
  if (empty) return t('pages.admin.agentGovernance.picker.empty', 'Nothing matches. Type a part of the name.');
  return undefined;
}

export function GovernanceChoicePicker({ source, value, label, testId, waitingFor, required = true, onChange }: GovernanceChoicePickerProps): ReactNode {
  const [text, setText] = useState('');
  const [open, setOpen] = useState(false);
  // "Show more" loads a page and leaves the list open.
  const keepOpen = useRef(false);
  const search = useDebounce(text.trim(), SEARCH_DELAY_MS);
  const ready = sourceIsReady(source);
  const choices = useGovernanceChoices(source, search);
  const options: readonly GovernanceChoice[] = choices.hasMore ? [...choices.rows, MORE] : choices.rows;
  const empty = ready && !choices.loading && !choices.failed && choices.rows.length === 0;
  return (
    <Autocomplete<GovernanceChoice, false, false, false>
      size="small"
      fullWidth
      disabled={!ready}
      open={open}
      onOpen={() => setOpen(true)}
      onClose={() => {
        if (keepOpen.current) {
          keepOpen.current = false;
          return;
        }
        setOpen(false);
      }}
      options={options}
      value={value}
      loading={choices.loading || choices.loadingMore}
      loadingText={t('pages.admin.agentGovernance.picker.loading', 'Loading…')}
      noOptionsText={t('pages.admin.agentGovernance.picker.empty', 'Nothing matches. Type a part of the name.')}
      // The server searched already: a second filter would hide rows it matched.
      filterOptions={(all) => all}
      getOptionLabel={optionLabel}
      isOptionEqualToValue={(option, chosen) => option.id === chosen.id}
      onInputChange={(_event, next, reason) => {
        if (reason === 'input') setText(next);
        if (reason === 'clear') setText('');
      }}
      onChange={(_event, next) => {
        if (next === MORE) {
          keepOpen.current = true;
          choices.loadMore();
          return;
        }
        setText('');
        onChange(next);
      }}
      renderOption={(props, option) => {
        const { key, ...rest } = props;
        if (option === MORE) {
          return (
            <li key={key} {...rest} data-testid={`${testId}-more`}>
              {t('pages.admin.agentGovernance.picker.more', 'Show more')}
            </li>
          );
        }
        return (
          <li key={key} {...rest}>
            {option.detail === undefined || option.detail === '' ? option.name : `${option.name} (${option.detail})`}
          </li>
        );
      }}
      renderInput={(params) => (
        <TextField
          {...params}
          required={required}
          label={label}
          helperText={helperText(choices.failed, empty && text === '', waitingFor, ready)}
          error={ready && choices.failed}
          slotProps={{
            ...params.slotProps,
            htmlInput: { ...params.slotProps.htmlInput, 'data-testid': testId },
          }}
        />
      )}
    />
  );
}
