import type { ReactNode } from 'react';

import AddIcon from '@mui/icons-material/Add';
import DeleteOutlineIcon from '@mui/icons-material/DeleteOutlineOutlined';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import IconButton from '@mui/material/IconButton';
import Stack from '@mui/material/Stack';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { SingleSelect, type SingleSelectOption } from '@/shared/ui/SingleSelect';

import {
  DB_PARAM_TYPE_VALUES,
  MAX_DB_PARAMS_PER_STATEMENT,
  MAX_DB_STATEMENTS,
  type DbParamDraft,
  type DbParamTypeValue,
  type DbStatementDraft,
} from './dbAction.helpers';

interface DbStatementsEditorProps {
  readonly statements: readonly DbStatementDraft[];
  readonly mode: 'read' | 'write';
  readonly dialect?: 'postgres' | 'mysql' | undefined;
  readonly stateKeys: readonly string[];
  readonly disabled: boolean;
  readonly onChange: (next: readonly DbStatementDraft[]) => void;
}

const PARAM_TYPE_OPTIONS: readonly SingleSelectOption[] = DB_PARAM_TYPE_VALUES.map((value) => ({
  value,
  label: value,
}));

function buildStateOptions(stateKeys: readonly string[], current: string): SingleSelectOption[] {
  const hasCurrent = current === '' || stateKeys.includes(current);
  return [
    { value: '', label: t('pipelines.dbAction.selectState', 'Select state') },
    ...(hasCurrent ? [] : [{ value: current, label: current }]),
    ...stateKeys.map((key) => ({ value: key, label: key })),
  ];
}

interface ParamRowProps {
  readonly index: number;
  readonly stmtIndex: number;
  readonly param: DbParamDraft;
  readonly dialect?: 'postgres' | 'mysql' | undefined;
  readonly stateKeys: readonly string[];
  readonly disabled: boolean;
  readonly onUpdate: (patch: Partial<DbParamDraft>) => void;
  readonly onRemove: () => void;
}

function ParamRow({
  index,
  stmtIndex,
  param,
  dialect,
  stateKeys,
  disabled,
  onUpdate,
  onRemove,
}: ParamRowProps): ReactNode {
  const placeholderLabel = dialect === 'mysql' ? `? (#${String(index + 1)})` : `$${String(index + 1)}`;
  return (
    <Stack
      direction="row"
      spacing={1}
      sx={{ alignItems: 'center' }}
      data-testid={`pipelines-db-stmt-${String(stmtIndex)}-param-${String(index)}`}
    >
      <Typography variant="labelSmall" color="text.secondary" sx={{ minWidth: '2rem' }}>
        {placeholderLabel}
      </Typography>
      <Box sx={{ flex: 1, minWidth: 0 }}>
        <SingleSelect
          label={t('pipelines.dbAction.paramState', 'State variable')}
          value={param.from}
          disabled={disabled}
          options={buildStateOptions(stateKeys, param.from)}
          onChange={(value) => onUpdate({ from: value })}
        />
      </Box>
      <Box sx={{ width: '8rem' }}>
        <SingleSelect
          label={t('pipelines.dbAction.paramType', 'Type')}
          value={param.type}
          disabled={disabled}
          options={[...PARAM_TYPE_OPTIONS]}
          onChange={(value) => onUpdate({ type: value as DbParamTypeValue })}
        />
      </Box>
      <IconButton
        size="small"
        disabled={disabled}
        aria-label={t('pipelines.dbAction.removeParam', 'Remove parameter')}
        onClick={onRemove}
      >
        <DeleteOutlineIcon fontSize="small" />
      </IconButton>
    </Stack>
  );
}

export function DbStatementsEditor({
  statements,
  mode,
  dialect,
  stateKeys,
  disabled,
  onChange,
}: DbStatementsEditorProps): ReactNode {
  const canAddStatement = mode === 'write' && statements.length < MAX_DB_STATEMENTS;
  const sqlPlaceholder =
    dialect === 'mysql'
      ? t('pipelines.dbAction.sqlPlaceholderMysql', 'SELECT * FROM orders WHERE batch_id = ?')
      : t('pipelines.dbAction.sqlPlaceholderPostgres', 'SELECT * FROM orders WHERE batch_id = $1');

  const updateStatement = (index: number, next: DbStatementDraft): void => {
    onChange(statements.map((stmt, idx) => (idx === index ? next : stmt)));
  };

  const removeStatement = (index: number): void => {
    if (statements.length <= 1) return;
    onChange(statements.filter((_, idx) => idx !== index));
  };

  const addStatement = (): void => {
    if (!canAddStatement) return;
    onChange([...statements, { sql: '', params: [] }]);
  };

  return (
    <Stack spacing={1.5} data-testid="pipelines-db-statements-editor">
      <Stack direction="row" sx={{ justifyContent: 'space-between', alignItems: 'center' }}>
        <Typography variant="labelSmall" color="text.secondary">
          {t('pipelines.dbAction.statements', 'SQL statements')}
        </Typography>
        {canAddStatement && (
          <Button
            size="small"
            startIcon={<AddIcon fontSize="small" />}
            disabled={disabled}
            data-testid="pipelines-db-add-statement"
            onClick={addStatement}
          >
            {t('pipelines.dbAction.addStatement', 'Add statement')}
          </Button>
        )}
      </Stack>

      {statements.map((stmt, sIndex) => (
        <Stack
          key={sIndex}
          spacing={1}
          sx={{
            p: 1.5,
            borderRadius: ({ vars }) => vars.shape.radiusMd,
            border: ({ vars }) => `0.0625rem solid ${vars.palette.border.lines}`,
          }}
          data-testid={`pipelines-db-statement-${String(sIndex)}`}
        >
          <Stack direction="row" sx={{ justifyContent: 'space-between', alignItems: 'center' }}>
            <Typography variant="labelSmall" color="text.secondary">
              {t('pipelines.dbAction.statementHeading', 'Statement {{index}}', { index: sIndex + 1 })}
            </Typography>
            {mode === 'write' && statements.length > 1 && (
              <IconButton
                size="small"
                disabled={disabled}
                aria-label={t('pipelines.dbAction.removeStatement', 'Remove statement')}
                onClick={() => removeStatement(sIndex)}
              >
                <DeleteOutlineIcon fontSize="small" />
              </IconButton>
            )}
          </Stack>

          <TextField
            size="small"
            fullWidth
            multiline
            minRows={3}
            maxRows={8}
            label={t('pipelines.dbAction.sqlLabel', 'Parameterized SQL')}
            placeholder={sqlPlaceholder}
            value={stmt.sql}
            disabled={disabled}
            helperText={
              dialect === 'mysql'
                ? t('pipelines.dbAction.sqlHelpMysql', 'Use ? placeholders bound strictly to typed parameters below.')
                : t('pipelines.dbAction.sqlHelpPostgres', 'Use $1, $2, … placeholders bound strictly to typed parameters below.')
            }
            onChange={(event) => updateStatement(sIndex, { ...stmt, sql: event.target.value })}
          />

          <Stack spacing={1}>
            <Stack direction="row" sx={{ justifyContent: 'space-between', alignItems: 'center' }}>
              <Typography variant="labelSmall" color="text.secondary">
                {t('pipelines.dbAction.parameters', 'Bound parameters')}
              </Typography>
              {stmt.params.length < MAX_DB_PARAMS_PER_STATEMENT && (
                <Button
                  size="small"
                  startIcon={<AddIcon fontSize="small" />}
                  disabled={disabled}
                  data-testid={`pipelines-db-add-param-${String(sIndex)}`}
                  onClick={() =>
                    updateStatement(sIndex, {
                      ...stmt,
                      params: [...stmt.params, { from: '', type: 'text' }],
                    })
                  }
                >
                  {t('pipelines.dbAction.addParam', 'Add parameter')}
                </Button>
              )}
            </Stack>

            {stmt.params.map((param, pIndex) => (
              <ParamRow
                key={pIndex}
                index={pIndex}
                stmtIndex={sIndex}
                param={param}
                dialect={dialect}
                stateKeys={stateKeys}
                disabled={disabled}
                onUpdate={(patch) =>
                  updateStatement(sIndex, {
                    ...stmt,
                    params: stmt.params.map((row, rIdx) => (rIdx === pIndex ? { ...row, ...patch } : row)),
                  })
                }
                onRemove={() =>
                  updateStatement(sIndex, {
                    ...stmt,
                    params: stmt.params.filter((_, rIdx) => rIdx !== pIndex),
                  })
                }
              />
            ))}
          </Stack>
        </Stack>
      ))}
    </Stack>
  );
}
