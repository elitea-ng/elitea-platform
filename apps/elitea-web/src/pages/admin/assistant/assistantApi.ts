/**
 * REST client of the console assistant's panel (ADR-0064 section 4, issue
 * 3831). The routes are in `v2.yaml` (`openConsoleAssistantPanel`,
 * `closeConsoleAssistantPanel`, `startConsoleAssistantTurn`), so the calls come
 * from orval. The server decides every refusal; this file only names it.
 */
import {
  closeConsoleAssistantPanel,
  openConsoleAssistantPanel,
  startConsoleAssistantTurn,
} from '@/shared/api/generated/admin/admin';
import type { ConsoleAssistantPanel, ConsoleAssistantTurn } from '@/shared/api/generated/model';
import { EliteaApiError } from '@/shared/api/generated/mutator';
import { recentSignInRequest, type RecentSignInRequest } from '@/shared/api/auth/reauthentication';

/** Why the panel did not open or a turn did not start, as the server named it. */
export type AssistantRefusal =
  | { readonly kind: 'sign_in'; readonly request: RecentSignInRequest }
  | {
      readonly kind:
        | 'elevation_active'
        | 'sealed_session'
        | 'switched_off'
        | 'not_ready'
        | 'panel_closed'
        | 'turn_pending'
        | 'not_allowed'
        | 'unknown';
    };

const CODES: Readonly<Record<string, Exclude<AssistantRefusal['kind'], 'sign_in'>>> = {
  'admin_assistant.elevation_active': 'elevation_active',
  'admin_assistant.sealed_session': 'sealed_session',
  'admin_assistant.switched_off': 'switched_off',
  'admin_assistant.not_ready': 'not_ready',
  'admin_assistant.panel_closed': 'panel_closed',
  'admin_assistant.turn_pending': 'turn_pending',
  'admin.permission_not_held': 'not_allowed',
  'admin_mcp.plan_browser_only': 'not_allowed',
};

/** The refusal an error is, by the code in the server's answer; never by its text. */
export function assistantRefusal(error: unknown): AssistantRefusal {
  const request = recentSignInRequest(error);
  if (request !== null) return { kind: 'sign_in', request };
  if (error instanceof EliteaApiError && error.failure.kind === 'http') {
    const body = error.failure.body;
    const code = typeof body === 'object' && body !== null ? (body as { code?: unknown }).code : undefined;
    if (typeof code === 'string' && CODES[code] !== undefined) return { kind: CODES[code] };
    if (error.failure.status === 503) return { kind: 'not_ready' };
    // The last turn has no run yet: one turn at a time.
    if (error.failure.status === 409) return { kind: 'turn_pending' };
  }
  return { kind: 'unknown' };
}

function bodyOf<T extends { readonly status: number; readonly data: unknown }>(response: T, status: number): T['data'] {
  if (response.status !== status) throw new Error(`console assistant: unexpected status ${String(response.status)}`);
  return response.data;
}

/** The opened panel, and the server's own time of the answer (its date header) when it sent one. */
export async function openPanel(): Promise<{ readonly panel: ConsoleAssistantPanel; readonly serverNow: number | null }> {
  const response = await openConsoleAssistantPanel();
  const date = Date.parse(response.headers.get('date') ?? '');
  return { panel: bodyOf(response, 201) as ConsoleAssistantPanel, serverNow: Number.isFinite(date) ? date : null };
}

export async function startTurn(panelId: string, message: string): Promise<ConsoleAssistantTurn> {
  return bodyOf(await startConsoleAssistantTurn(panelId, { message }), 202) as ConsoleAssistantTurn;
}

/** Best effort: a panel that is not closed here ends by itself after fifteen minutes. */
export async function closePanel(panelId: string, keepalive = false): Promise<void> {
  try {
    await closeConsoleAssistantPanel(panelId, keepalive ? { keepalive: true } : undefined);
  } catch {
    // Handled (§3.6): the server ends the panel at its own time.
  }
}
