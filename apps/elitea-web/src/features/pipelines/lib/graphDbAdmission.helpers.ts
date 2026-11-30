import type { YamlPipelineNode } from './flow-editor/helpers/pipelineFlow.types';
import { dbStatementStateRefs } from './graphAdmission.nodeReads';
import type { AdmissionNode, GraphAdmissionIssue } from './graphAdmission.types';
import { admissionIssue, toStringList } from './graphAdmission.types';

const DB_OPERATION_PATTERN = /^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)*$/;
const DB_MODES = new Set(['read', 'write']);
const DB_READ_RESULT_MODES = new Set(['rows', 'first_row', 'scalar']);
const DB_PARAM_TYPES = new Set(['text', 'int8', 'numeric', 'bool', 'timestamptz', 'date', 'uuid', 'json']);
const MAX_DB_STATEMENTS = 16;
const MAX_DB_PARAMS_PER_STATEMENT = 100;
const MAX_DB_INLINE_ROWS = 1_000;
const FORBIDDEN_DB_NODE_KEYS = [
  'host',
  'port',
  'username',
  'password',
  'url',
  'dsn',
  'connection_string',
  'credential',
  'credentials',
  'configuration_id',
  'database',
  'database_name',
  'dialect',
  'marker_table',
] as const;

function scalarPreview(value: unknown): string {
  return typeof value === 'string' || typeof value === 'number' || typeof value === 'boolean' ? String(value) : '';
}

function forbiddenDbKeyIssues(node: AdmissionNode): readonly GraphAdmissionIssue[] {
  return FORBIDDEN_DB_NODE_KEYS
    .filter((forbidden) => Object.hasOwn(node.raw, forbidden))
    .map((forbidden) =>
      admissionIssue(
        'node.required-field',
        'db_action.rs',
        node.id,
        forbidden,
        '',
        `${forbidden}: belongs on the project DB action rule or SQL credential, never on the pipeline node.`,
      ),
    );
}

function dbStatementIssues(node: AdmissionNode, mode: string): readonly GraphAdmissionIssue[] {
  const raw = node.raw['statements'];
  if (!Array.isArray(raw) || raw.length === 0) {
    return [
      admissionIssue(
        'node.required-field',
        'db_action.rs',
        node.id,
        'statements',
        '',
        'statements: DB nodes require at least one parameterized SQL statement.',
      ),
    ];
  }
  const issues: GraphAdmissionIssue[] = [];
  if (mode === 'read' && raw.length !== 1) {
    issues.push(
      admissionIssue(
        'node.required-field',
        'db_action.rs',
        node.id,
        'statements',
        String(raw.length),
        'statements: read-mode DB nodes accept exactly one SQL statement.',
      ),
    );
  } else if (raw.length > MAX_DB_STATEMENTS) {
    issues.push(
      admissionIssue(
        'node.required-field',
        'db_action.rs',
        node.id,
        'statements',
        String(raw.length),
        `statements: DB nodes accept at most ${String(MAX_DB_STATEMENTS)} statements per write transaction.`,
      ),
    );
  }

  raw.forEach((entry, index) => {
    if (entry === null || typeof entry !== 'object' || Array.isArray(entry)) {
      issues.push(
        admissionIssue('node.required-field', 'db_action.rs', node.id, `statements[${String(index)}]`, '', 'statement must be an object with sql and optional params.'),
      );
      return;
    }
    const stmt = entry as Readonly<Record<string, unknown>>;
    const sql = stmt['sql'];
    if (typeof sql !== 'string' || sql.trim() === '') {
      issues.push(
        admissionIssue('node.required-field', 'db_action.rs', node.id, `statements[${String(index)}].sql`, '', 'sql: statement SQL cannot be empty.'),
      );
    }
    const params = stmt['params'];
    if (params !== undefined) {
      if (!Array.isArray(params)) {
        issues.push(
          admissionIssue('node.required-field', 'db_action.rs', node.id, `statements[${String(index)}].params`, '', 'params: must be a list of typed parameter bindings.'),
        );
      } else {
        if (params.length > MAX_DB_PARAMS_PER_STATEMENT) {
          issues.push(
            admissionIssue('node.required-field', 'db_action.rs', node.id, `statements[${String(index)}].params`, String(params.length), `params: at most ${String(MAX_DB_PARAMS_PER_STATEMENT)} parameters per statement.`),
          );
        }
        params.forEach((param, pIndex) => {
          if (param === null || typeof param !== 'object' || Array.isArray(param)) {
            issues.push(
              admissionIssue('node.required-field', 'db_action.rs', node.id, `statements[${String(index)}].params[${String(pIndex)}]`, '', 'param must specify from and type.'),
            );
            return;
          }
          const rec = param as Readonly<Record<string, unknown>>;
          if (typeof rec['from'] !== 'string' || rec['from'].trim() === '') {
            issues.push(
              admissionIssue('node.required-field', 'db_action.rs', node.id, `statements[${String(index)}].params[${String(pIndex)}].from`, '', 'from: select a pipeline state variable.'),
            );
          }
          if (typeof rec['type'] !== 'string' || !DB_PARAM_TYPES.has(rec['type'])) {
            issues.push(
              admissionIssue('node.required-field', 'db_action.rs', node.id, `statements[${String(index)}].params[${String(pIndex)}].type`, scalarPreview(rec['type']), 'type: must be text, int8, numeric, bool, timestamptz, date, uuid, or json.'),
            );
          }
        });
      }
    }
  });
  return issues;
}

function dbResultModeIssue(node: AdmissionNode, mode: string, resultMode: unknown): GraphAdmissionIssue | null {
  if (resultMode === undefined || resultMode === null) {
    return admissionIssue('node.required-field', 'db_action.rs', node.id, 'result.mode', '', 'result.mode: required when result is specified.');
  }
  if (mode === 'write') {
    return resultMode === 'affected_counts'
      ? null
      : admissionIssue('node.required-field', 'db_action.rs', node.id, 'result.mode', scalarPreview(resultMode), 'result.mode: write-mode DB nodes only support affected_counts.');
  }
  return typeof resultMode === 'string' && DB_READ_RESULT_MODES.has(resultMode)
    ? null
    : admissionIssue('node.required-field', 'db_action.rs', node.id, 'result.mode', scalarPreview(resultMode), 'result.mode: read-mode DB nodes support rows, first_row, or scalar.');
}

function dbMaxRowsIssue(
  node: AdmissionNode,
  mode: string,
  resultMode: unknown,
  maxRows: unknown,
): GraphAdmissionIssue | null {
  if (maxRows === undefined || maxRows === null) return null;
  if (mode !== 'read' || resultMode !== 'rows') {
    return admissionIssue(
      'node.required-field',
      'db_action.rs',
      node.id,
      'result.max_rows',
      scalarPreview(maxRows),
      'result.max_rows: only permitted for read-mode rows result.',
    );
  }
  const valid = typeof maxRows === 'number' && Number.isSafeInteger(maxRows) && maxRows >= 1 && maxRows <= MAX_DB_INLINE_ROWS;
  return valid
    ? null
    : admissionIssue('node.required-field', 'db_action.rs', node.id, 'result.max_rows', scalarPreview(maxRows), `result.max_rows: must be an integer between 1 and ${String(MAX_DB_INLINE_ROWS)}.`);
}

function dbResultIssues(node: AdmissionNode, mode: string): readonly GraphAdmissionIssue[] {
  const raw = node.raw['result'];
  if (raw === undefined || raw === null) return [];
  if (typeof raw !== 'object' || Array.isArray(raw)) {
    return [admissionIssue('node.required-field', 'db_action.rs', node.id, 'result', '', 'result: must be a mapping with mode.')];
  }
  const rec = raw as Readonly<Record<string, unknown>>;
  return [
    dbResultModeIssue(node, mode, rec['mode']),
    dbMaxRowsIssue(node, mode, rec['mode'], rec['max_rows']),
  ].filter((issue): issue is GraphAdmissionIssue => issue !== null);
}

/** `db_action.rs`: operation rule name, mode, parameterized statements, result contract, single output key, no connection/credentials. */
export function dbRequiredFields(node: AdmissionNode): readonly GraphAdmissionIssue[] {
  const issues: GraphAdmissionIssue[] = [];
  const op = node.raw['operation'];
  if (typeof op !== 'string' || !DB_OPERATION_PATTERN.test(op)) {
    issues.push(
      admissionIssue('node.required-field', 'db_action.rs', node.id, 'operation', scalarPreview(op), 'operation: select a project DB action rule (lowercase dotted identifier).'),
    );
  }
  const rawMode = node.raw['mode'];
  const mode = rawMode === undefined ? 'read' : rawMode;
  if (typeof mode !== 'string' || !DB_MODES.has(mode)) {
    issues.push(
      admissionIssue('node.required-field', 'db_action.rs', node.id, 'mode', scalarPreview(rawMode), 'mode: must be read or write.'),
    );
  }
  const effectiveMode = mode === 'write' ? 'write' : 'read';
  const rawInput = node.raw['input'];
  if (rawInput !== undefined && !Array.isArray(rawInput)) {
    issues.push(
      admissionIssue('node.required-field', 'db_action.rs', node.id, 'input', scalarPreview(rawInput), 'input: must be a list of state variable names.'),
    );
  }
  issues.push(...dbStatementIssues(node, effectiveMode));
  issues.push(...dbResultIssues(node, effectiveMode));

  const outputs = toStringList(node.raw.output);
  if (outputs.length !== 1) {
    issues.push(
      admissionIssue('node.required-field', 'db_action.rs', node.id, 'output', outputs.join(', '), 'output: DB nodes require exactly one output state variable.'),
    );
  }
  return [...issues, ...forbiddenDbKeyIssues(node)];
}

/** State keys referenced via `statements[*].params[*].from` on a DB node (5e-4 fan-out & C4 checks). */
export function dbReferencedStateKeys(node: YamlPipelineNode): readonly string[] {
  return dbStatementStateRefs(node).map((ref) => ref.target);
}
