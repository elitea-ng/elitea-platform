/**
 * Fixtures and steps the tests of the governed agent pages share (issue
 * 4133): records in the contract's shape, the console level, the signed-in
 * operator, and a recorder of every write the page sends.
 */
import { fireEvent, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http, type JsonBodyType } from 'msw';

import type { AgentIdentityBinding, CredentialUseGrant, Mandate } from '@/shared/api/generated/model';
import { server } from '@/test/setup';

export const BINDING_ID = '0193d0a1-0000-7000-8000-000000000001';
export const GRANT_ID = '0193d0a1-0000-7000-8000-000000000002';
export const MANDATE_ID = '0193d0a1-0000-7000-8000-000000000003';
export const REFERENCE_ID = '0193d0a1-0000-7000-8000-000000000004';
export const TARGET_ID = '0193d0a1-0000-7000-8000-000000000005';
export const EXTERNAL_ID = '0193d0a1-0000-7000-8000-000000000006';
export const DIGEST = 'ab'.repeat(32);

const DATES = { created_at: '2026-12-01T09:00:00Z', updated_at: '2026-12-02T09:00:00Z' };

export const BINDING: AgentIdentityBinding = {
  id: BINDING_ID,
  tenant_project_id: '00000007-0000-4000-8001-000000000000',
  application_id: '00000031-0000-4000-8001-000000000000',
  application_version_id: '00000004-0000-4000-8001-000000000000',
  definition_digest: DIGEST,
  computed_definition_digest: DIGEST,
  mode: 'dedicated_agent',
  external_agent_identity_id: EXTERNAL_ID,
  workload_identity: '',
  state: 'proposed',
  revocation_epoch: 0,
  policy_revision_id: 'rev-1',
  proposed_by: '12',
  approved_by: null,
  ...DATES,
};

export const GRANT: CredentialUseGrant = {
  id: GRANT_ID,
  tenant_project_id: '00000007-0000-4000-8001-000000000000',
  agent_binding_id: BINDING_ID,
  toolkit_id: '00000055-0000-4000-8001-000000000000',
  credential_reference_id: REFERENCE_ID,
  target_binding_id: TARGET_ID,
  capabilities: ['use'],
  operation_scopes: ['jira.issue.read'],
  resource_scopes: [],
  obligations: [],
  state: 'proposed',
  epoch: 0,
  expires_at: null,
  proposed_by: '12',
  approved_by: null,
  ...DATES,
};

export const MANDATE: Mandate = {
  id: MANDATE_ID,
  tenant_project_id: '00000007-0000-4000-8001-000000000000',
  kind: 'autonomous',
  agent_binding_id: BINDING_ID,
  subject_user_id: null,
  delegation_id: null,
  operation_scopes: ['jira.issue.read'],
  resource_scopes: [],
  not_before: '2026-12-01T09:00:00Z',
  expires_at: '2027-01-01T09:00:00Z',
  state: 'proposed',
  revocation_epoch: 0,
  policy_revision_id: 'rev-1',
  issued_by: '12',
  approved_by: null,
  ...DATES,
};

interface OperatorWindow {
  admin_ui_config?: { user_id?: string };
}

/** Signs the operator in as a user id, or clears it. */
export function signInAs(userId: string | undefined): void {
  const target = window as unknown as OperatorWindow;
  if (userId === undefined) delete target.admin_ui_config;
  else target.admin_ui_config = { user_id: userId };
}

export interface Write {
  readonly path: string;
  readonly body: unknown;
}

/** Records every POST under `/console/<pattern>` and answers `answer` with `status`. */
export function recordWrites(pattern: string, answer: JsonBodyType = {}, status = 200): Write[] {
  const writes: Write[] = [];
  server.use(
    http.post(pattern, async ({ request }) => {
      const text = await request.text();
      writes.push({
        path: decodeURIComponent(new URL(request.url).pathname),
        body: text === '' ? undefined : JSON.parse(text),
      });
      return HttpResponse.json(answer, { status });
    }),
  );
  return writes;
}

/** Serves a list, and records the query string of each read. */
export function serveList(pattern: string, rows: readonly JsonBodyType[]): URLSearchParams[] {
  const reads: URLSearchParams[] = [];
  server.use(
    http.get(pattern, ({ request }) => {
      reads.push(new URL(request.url).searchParams);
      return HttpResponse.json({ rows });
    }),
  );
  return reads;
}

export function refuseList(pattern: string, status: number, error: string): void {
  server.use(http.get(pattern, () => HttpResponse.json({ error }, { status })));
}

/** Sets a text field, or a select's native input, by test id. */
export function setField(testId: string, value: string): void {
  fireEvent.change(screen.getByTestId(testId), { target: { value } });
}

/** A datetime-local value one day from now. */
export function tomorrow(): string {
  const at = new Date(Date.now() + 86_400_000);
  const pad = (part: number): string => String(part).padStart(2, '0');
  return `${at.getFullYear()}-${pad(at.getMonth() + 1)}-${pad(at.getDate())}T${pad(at.getHours())}:${pad(at.getMinutes())}`;
}

export interface ChoiceRow {
  readonly id: string;
  readonly name: string;
  readonly detail?: string;
}

/**
 * Serves a picker read the way the server does: the rows whose name holds `q`,
 * `limit` of them from `offset`, and `has_more` when others follow. Returns
 * the query string of every read.
 */
export function serveChoices(pattern: string, rows: readonly ChoiceRow[] | ((params: URLSearchParams) => readonly ChoiceRow[])): URLSearchParams[] {
  const reads: URLSearchParams[] = [];
  server.use(
    http.get(pattern, ({ request }) => {
      const params = new URL(request.url).searchParams;
      reads.push(params);
      const q = (params.get('q') ?? '').toLowerCase();
      const limit = Number(params.get('limit') ?? 25);
      const offset = Number(params.get('offset') ?? 0);
      const found = (typeof rows === 'function' ? rows(params) : rows).filter((row) => row.name.toLowerCase().includes(q));
      return HttpResponse.json({ rows: found.slice(offset, offset + limit), has_more: offset + limit < found.length });
    }),
  );
  return reads;
}

/** Opens the picker with this test id and chooses the option with this name. */
export async function pick(testId: string, name: RegExp | string): Promise<void> {
  await userEvent.click(screen.getByTestId(testId));
  await userEvent.click(await screen.findByRole('option', { name }));
}
