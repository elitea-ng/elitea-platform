export type DbParamTypeValue =
  | 'text'
  | 'int8'
  | 'numeric'
  | 'bool'
  | 'timestamptz'
  | 'date'
  | 'uuid'
  | 'json';

export const DB_PARAM_TYPE_VALUES: readonly DbParamTypeValue[] = [
  'text',
  'int8',
  'numeric',
  'bool',
  'timestamptz',
  'date',
  'uuid',
  'json',
];

export const MAX_DB_STATEMENTS = 16;
export const MAX_DB_PARAMS_PER_STATEMENT = 100;
export const MAX_DB_INLINE_ROWS = 1_000;

export interface DbParamDraft {
  readonly from: string;
  readonly type: DbParamTypeValue;
}

export interface DbStatementDraft {
  readonly sql: string;
  readonly params: readonly DbParamDraft[];
}

export function asRecord(value: unknown): Readonly<Record<string, unknown>> {
  return value !== null && typeof value === 'object' && !Array.isArray(value)
    ? (value as Readonly<Record<string, unknown>>)
    : {};
}

function isDbParamType(value: unknown): value is DbParamTypeValue {
  return typeof value === 'string' && (DB_PARAM_TYPE_VALUES as readonly string[]).includes(value);
}

export function readDbStatements(raw: unknown): DbStatementDraft[] {
  if (!Array.isArray(raw) || raw.length === 0) {
    return [{ sql: '', params: [] }];
  }
  return raw.map((entry) => {
    const rec = asRecord(entry);
    const sql = typeof rec['sql'] === 'string' ? rec['sql'] : '';
    const rawParams = Array.isArray(rec['params']) ? rec['params'] : [];
    const params: DbParamDraft[] = rawParams.map((p) => {
      const pRec = asRecord(p);
      return {
        from: typeof pRec['from'] === 'string' ? pRec['from'] : '',
        type: isDbParamType(pRec['type']) ? pRec['type'] : 'text',
      };
    });
    return { sql, params };
  });
}

export function writeDbStatements(statements: readonly DbStatementDraft[]): Record<string, unknown>[] {
  return statements.map((stmt) => {
    const params = stmt.params
      .filter((p) => p.from.trim() !== '')
      .map((p) => ({ from: p.from.trim(), type: p.type }));
    return params.length > 0 ? { sql: stmt.sql, params } : { sql: stmt.sql };
  });
}

export function deriveDbInputs(statements: readonly DbStatementDraft[]): string[] {
  const seen = new Set<string>();
  const ordered: string[] = [];
  for (const stmt of statements) {
    for (const param of stmt.params) {
      const name = param.from.trim();
      if (name !== '' && !seen.has(name)) {
        seen.add(name);
        ordered.push(name);
      }
    }
  }
  return ordered;
}
