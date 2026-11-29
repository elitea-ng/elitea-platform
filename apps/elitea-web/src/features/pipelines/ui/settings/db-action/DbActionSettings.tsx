import type { ReactNode } from 'react';
import { useContext, useState } from 'react';

import Box from '@mui/material/Box';
import FormHelperText from '@mui/material/FormHelperText';
import Stack from '@mui/material/Stack';
import Typography from '@mui/material/Typography';

import { useListDbActionRuleNames } from '@/shared/api/generated/dbactions/dbactions';
import type { DbActionRuleName } from '@/shared/api/generated/model';
import { unwrapList } from '@/shared/api/unwrap';
import { t } from '@/shared/i18n';
import { InputBase } from '@/shared/ui/InputBase';
import { SingleSelect, type SingleSelectOption } from '@/shared/ui/SingleSelect';

import { RuntimeContractConstants } from '../../../lib/flow-editor/constants';
import { FlowEditorContext } from '../../../lib/flow-editor/flowEditorContext';
import { useSelectedProjectId } from '../../../lib/flow-editor/hooks/useSelectedProjectId';
import { BUILTIN_STATE_KEYS } from '../../../lib/graphAdmission.nodeReads';
import { extensionStrings, extensionText, orderedDeclaredChannels } from '../../../lib/graphExtensions.helpers';
import type { ExtensionSettingsProps } from '../../../lib/graphExtensions.types';
import { usePipelineYamlStore } from '../../../model/pipelineYamlStore';
import { StateChannelSelect } from '../graph-extensions/StateChannelSelect';
import { DbStatementsEditor } from './DbStatementsEditor';
import {
  MAX_DB_INLINE_ROWS,
  asRecord,
  deriveDbInputs,
  readDbStatements,
  writeDbStatements,
  type DbStatementDraft,
} from './dbAction.helpers';

const MODE_OPTIONS: readonly SingleSelectOption[] = [
  { value: 'read', label: 'Read (read-only transaction)' },
  { value: 'write', label: 'Write (atomic transaction + marker)' },
];

const READ_RESULT_MODE_OPTIONS: readonly SingleSelectOption[] = [
  { value: 'rows', label: 'Rows (inline list)' },
  { value: 'first_row', label: 'First row' },
  { value: 'scalar', label: 'Scalar' },
  { value: 'artifact', label: 'Artifact (JSONL)' },
];

const WRITE_RESULT_MODE_OPTIONS: readonly SingleSelectOption[] = [
  { value: 'affected_counts', label: 'Affected counts' },
];

const DB_OUTPUT_TYPES: readonly string[] = ['dict', 'str', 'list', 'number'];

function buildOperationOptions(ruleItems: readonly DbActionRuleName[], operation: string): SingleSelectOption[] {
  const hasCurrent = operation === '' || ruleItems.some((item) => item.name === operation);
  return [
    { value: '', label: t('pipelines.dbAction.selectOperation', 'Select a DB action rule') },
    ...(hasCurrent ? [] : [{ value: operation, label: operation }]),
    ...ruleItems.map((item) => ({
      value: item.name,
      label: item.enabled
        ? `${item.name} (${item.dialect}, ${item.mode})`
        : t('pipelines.dbAction.disabledRuleOption', '{{name}} (disabled)', { name: item.name }),
    })),
  ];
}

function parseBoundedInt(raw: string, min: number, max: number): number | 'empty' | 'invalid' {
  const trimmed = raw.trim();
  if (trimmed === '') return 'empty';
  const parsed = Number(trimmed);
  return Number.isSafeInteger(parsed) && parsed >= min && parsed <= max ? parsed : 'invalid';
}

interface ResultContractFieldsProps {
  readonly mode: 'read' | 'write';
  readonly result: Readonly<Record<string, unknown>>;
  readonly disabled: boolean;
  readonly onChange: (nextResult: Record<string, unknown>) => void;
}

function ResultContractFields({ mode, result, disabled, onChange }: ResultContractFieldsProps): ReactNode {
  const resultMode = extensionText(result['mode']) || (mode === 'write' ? 'affected_counts' : 'rows');
  const maxRows = typeof result['max_rows'] === 'number' ? result['max_rows'] : '';

  const patchResult = (patch: Record<string, unknown>): void => {
    const next: Record<string, unknown> = { ...result, ...patch };
    for (const [k, v] of Object.entries(next)) {
      if (v === undefined) delete next[k];
    }
    onChange(next);
  };

  const handleMaxRowsChange = (raw: string): void => {
    const parsed = parseBoundedInt(raw, 1, MAX_DB_INLINE_ROWS);
    if (parsed === 'empty') patchResult({ max_rows: undefined });
    else if (parsed !== 'invalid') patchResult({ max_rows: parsed });
  };

  return (
    <Stack spacing={1.5}>
      <Typography variant="labelSmall" color="text.secondary">
        {t('pipelines.dbAction.resultContract', 'Result contract')}
      </Typography>
      <SingleSelect
        label={t('pipelines.dbAction.resultMode', 'Result mode')}
        value={resultMode}
        disabled={disabled}
        options={mode === 'write' ? [...WRITE_RESULT_MODE_OPTIONS] : [...READ_RESULT_MODE_OPTIONS]}
        onChange={(value) =>
          patchResult(
            value === 'rows'
              ? { mode: value, max_rows: typeof result['max_rows'] === 'number' ? result['max_rows'] : MAX_DB_INLINE_ROWS }
              : { mode: value, max_rows: undefined },
          )
        }
      />
      {mode === 'read' && resultMode === 'rows' && (
        <InputBase
          size="small"
          fullWidth
          type="number"
          label={t('pipelines.dbAction.maxRows', 'Max rows')}
          value={maxRows}
          disabled={disabled}
          helperText={t('pipelines.dbAction.maxRowsHelp', '1 to 1000 inline rows (default 1000)')}
          onChange={(event) => handleMaxRowsChange(event.target.value)}
        />
      )}
    </Stack>
  );
}

function applyDbModeTransition(
  nextMode: string,
  statementsDraft: readonly DbStatementDraft[],
  resultMode: string,
  commitStatements: (next: readonly DbStatementDraft[]) => void,
  change: (key: string, value: unknown) => void,
): void {
  const resolved: 'read' | 'write' = nextMode === 'write' ? 'write' : 'read';
  change('mode', resolved);
  if (resolved === 'write') {
    change('result', { mode: 'affected_counts' });
    return;
  }
  if (statementsDraft.length > 1) commitStatements(statementsDraft.slice(0, 1));
  if (resultMode === 'affected_counts') {
    change('result', { mode: 'rows', max_rows: MAX_DB_INLINE_ROWS });
  }
}

function ruleSelectionFlags(
  ruleItems: readonly DbActionRuleName[],
  operation: string,
  mode: 'read' | 'write',
): { readonly selectedRule: DbActionRuleName | undefined; readonly isDisabledRule: boolean; readonly modeExceedsRule: boolean } {
  const selectedRule = ruleItems.find((item) => item.name === operation);
  return {
    selectedRule,
    isDisabledRule: selectedRule !== undefined && !selectedRule.enabled,
    modeExceedsRule: selectedRule !== undefined && mode === 'write' && selectedRule.mode === 'read',
  };
}

export function DbActionSettings({ node, disabled, change }: ExtensionSettingsProps): ReactNode {
  const projectId = useSelectedProjectId();
  const context = useContext(FlowEditorContext);
  const stateKeyOrder = usePipelineYamlStore((state) => state.stateKeyOrder);
  const rulesQuery = useListDbActionRuleNames(projectId ?? '', {
    query: { enabled: Boolean(projectId) },
  });

  const ruleItems = unwrapList<DbActionRuleName>(rulesQuery.data, 'DbActionSettings.ruleNames');
  const operation = extensionText(node['operation']);
  const mode: 'read' | 'write' = node['mode'] === 'write' ? 'write' : 'read';
  const output = extensionStrings(node['output'])[0] ?? '';
  const result = asRecord(node['result']);

  const externalStatements = readDbStatements(node['statements']);
  const externalKey = JSON.stringify(externalStatements);
  const [lastExternalKey, setLastExternalKey] = useState<string>(externalKey);
  const [statementsDraft, setStatementsDraft] = useState<readonly DbStatementDraft[]>(externalStatements);

  if (externalKey !== lastExternalKey) {
    setLastExternalKey(externalKey);
    setStatementsDraft(externalStatements);
  }

  const stateKeys = orderedDeclaredChannels(context?.yamlJsonObject ?? {}, stateKeyOrder).filter(
    (key) => !BUILTIN_STATE_KEYS.has(key) && !RuntimeContractConstants.isReservedStateKey(key),
  );

  const { selectedRule, isDisabledRule, modeExceedsRule } = ruleSelectionFlags(ruleItems, operation, mode);

  const commitStatements = (next: readonly DbStatementDraft[]): void => {
    setStatementsDraft(next);
    change('statements', writeDbStatements(next));
    change('input', deriveDbInputs(next));
  };

  const handleModeChange = (nextMode: string): void => {
    applyDbModeTransition(nextMode, statementsDraft, extensionText(result['mode']), commitStatements, change);
  };

  return (
    <Stack spacing={2} className="nodrag nopan nowheel" data-testid="pipelines-db-action-settings">
      <Typography variant="bodySmall">
        {t(
          'pipelines.dbAction.description',
          'Run parameterized SQL against a project DB action rule. Host, database, dialect, marker table, and credentials are managed under Settings → DB actions.',
        )}
      </Typography>

      <Box>
        <SingleSelect
          label={t('pipelines.dbAction.operation', 'Operation (rule name)')}
          value={operation}
          disabled={disabled}
          options={buildOperationOptions(ruleItems, operation)}
          onChange={(value) => change('operation', value)}
        />
        <FormHelperText>
          {isDisabledRule
            ? t('pipelines.dbAction.ruleDisabledWarning', 'This DB action rule is currently disabled in project settings.')
            : t('pipelines.dbAction.operationHelp', 'Only rule names, dialect, mode, and enabled status are exposed to pipeline authors.')}
        </FormHelperText>
      </Box>

      <Box>
        <SingleSelect
          label={t('pipelines.dbAction.mode', 'Execution mode')}
          value={mode}
          disabled={disabled}
          options={[...MODE_OPTIONS]}
          onChange={handleModeChange}
        />
        {modeExceedsRule && (
          <FormHelperText error>
            {t('pipelines.dbAction.modeExceedsRule', 'Selected rule only permits read mode; switch to read or pick a write rule.')}
          </FormHelperText>
        )}
      </Box>

      <DbStatementsEditor
        statements={statementsDraft}
        mode={mode}
        dialect={selectedRule?.dialect}
        stateKeys={stateKeys}
        disabled={disabled}
        onChange={commitStatements}
      />

      <ResultContractFields
        mode={mode}
        result={result}
        disabled={disabled}
        onChange={(nextResult) => change('result', nextResult)}
      />

      <StateChannelSelect
        label={t('pipelines.dbAction.output', 'Output state variable')}
        value={output}
        types={DB_OUTPUT_TYPES}
        disabled={disabled}
        change={(value) => change('output', value === '' ? [] : [value])}
      />
    </Stack>
  );
}
