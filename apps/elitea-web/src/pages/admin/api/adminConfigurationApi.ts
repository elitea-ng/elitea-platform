/**
 * REST client for the admin CONFIGURATION surface — unit A14, issue #200.
 *
 * Three calls: the section list, one section's values, and the save. The
 * reference client (`admin_ui`'s `configurationApi.js`) declares fifteen; the
 * other twelve drive legacy-runtime administration — plugin reload, remote
 * plugin YAML, plugin updates, runtime log tailing, maintenance splash — and
 * there is nothing here to call. They are not declared in this module at all,
 * and the sections that would have used them render the server's own reason
 * instead. See `../Configuration.tsx`.
 *
 * Not generated: `orval` builds from `v2.yaml`, which does not describe the
 * admin-panel routes. Handwritten in the same shape as `./adminSchedulesApi.ts`.
 *
 * The wire contract mirrors the Go handler in
 * `services/elitea-main/internal/api/v2/admin/config_values.go`, which in turn
 * keeps the legacy path, modes and body keys
 * (`legacy/plugins/admin/api/v2/plugin_config_values.py`) so the existing
 * admin_ui client speaks to the same endpoint unchanged.
 *
 * ## What is reused
 *
 * `EliteaApiError`/`eliteaFetch` and the failure-reason reader pattern from
 * `./adminSchedulesApi.ts`. Nothing else: a different endpoint, a different
 * payload shape, its own query-key namespace.
 */
import { useMutation, useQuery, useQueryClient, type UseMutationResult, type UseQueryResult } from '@tanstack/react-query';

import { EliteaApiError, eliteaFetch } from '@/shared/api/generated/mutator';
import { unwrapBody } from '@/shared/api/unwrap';

import { reasonFields, type AdminReason, type DangerousActionKey } from '../adminDangerousAction';
import { CONSOLE_MODE } from '@/shared/config/consoleBase';

/** Only `administration` may read or write configuration, server-side as in the legacy API. */
const ADMIN_MODE = CONSOLE_MODE;

const SCHEMAS_URL = `/console/plugin_config_schemas/${ADMIN_MODE}`;

function sectionValuesUrl(sectionId: string): string {
  return `/console/plugin_config_values/${ADMIN_MODE}/${encodeURIComponent(sectionId)}`;
}

/**
 * One field of a section, as the server declares it.
 *
 * This is a subset of what the schema carries. `sync_targets`/`_is_sync_target`
 * are still omitted — they describe fanning a value out to a second runtime
 * instance, which has no meaning here — and declaring them would imply this page
 * honours them.
 *
 * The `enum_source` family USED to be omitted for the same reason, on the
 * grounds that its endpoint answered 501 because "the toolkit registry is a
 * legacy-runtime surface". That stopped being true: `plugin_config_suggestions`
 * now reads the digest-pinned SDK toolkit snapshot, and the Guardrails section's
 * fields declare all three of these.
 */
export interface AdminConfigField {
  readonly key: string;
  readonly type: string;
  readonly title: string;
  readonly description?: string;
  /**
   * The small title this field sits under when its section is long (issue 4788).
   * Fields that follow each other and share a group show it once.
   */
  readonly group?: string;
  /** The grid this field is a cell of: its name, row, column and the help of its row, shown as a small line under the row's name. */
  readonly table?: { readonly name: string; readonly row: string; readonly column: string; readonly help?: string };
  readonly format?: string;
  readonly enum?: readonly string[];
  readonly default?: unknown;
  /** The element type of an `array` field, when the schema declares one. */
  readonly items?: { readonly type?: string; readonly format?: string; readonly enum?: readonly string[] };
  /** The name each value of `enum`, or of the items' `enum`, shows in the form. */
  readonly enum_labels?: Readonly<Record<string, string>>;
  /** Values of a closed list that stay chosen, each with the reason. */
  readonly enum_locked?: Readonly<Record<string, string>>;
  /**
   * The value shape of an `object` field — the two guardrail tool maps declare
   * `{type: 'array', items: {type: 'string'}}`.
   *
   * Without it an object field has no editable shape and falls through to the
   * unsupported row, which is the correct answer for an object whose values
   * could be anything.
   */
  readonly additionalProperties?: {
    readonly type?: string;
    readonly items?: { readonly type?: string };
  };
  /** Suggestion source for a scalar or array field's values (`toolkit_names`). */
  readonly enum_source?: string;
  /** Suggestion source for an object field's KEYS (`toolkit_names`). */
  readonly enum_source_keys?: string;
  /** Suggestion source for an object field's VALUES (`toolkit_tools`). */
  readonly enum_source_values?: string;
  /**
   * The FIELD-level twin of the section-level reason — unit A14's Features page.
   *
   * A section is the wrong granularity when one control inside a working section
   * has nothing behind it: `agent_publishing` enforces its block switch and its
   * whitelist for real and feeds its categories to the Agents Hub, and only
   * `publish_validation_rules` is inert. Withholding the whole section would
   * have taken three working controls away to disclose one broken one.
   *
   * The server refuses a write to such a field with a 400 naming it, so this is
   * presentation of a fact the endpoint enforces, never the enforcement itself.
   */
  readonly unavailable_reason?: string;
  /** Renders the field only while another field in the same section holds a value. */
  readonly visible_when?:
    | { readonly field: string; readonly value: unknown }
    | ReadonlyArray<{ readonly field: string; readonly value: unknown }>;
}

/**
 * One section of `GET /console/plugin_config_schemas/console`.
 *
 * `unavailable_reason` is the load-bearing member. The server decides which
 * sections this deployment can serve, because that is a fact about the
 * deployment and a page that decided it locally would drift from what the
 * endpoints actually do — the value endpoints answer 501 with this exact string.
 */
export interface AdminConfigSection {
  readonly id: string;
  readonly title: string;
  readonly description?: string;
  readonly fields?: readonly AdminConfigField[];
  readonly unavailable_reason?: string;
  /**
   * A server-stated fact about this deployment that the operator should see
   * above the form, e.g. how the cloud executor's storage encryption at rest
   * was established ("attested by operator" vs reported by the backend).
   * Not editable here: it reflects the deployment, not a stored value.
   */
  readonly notice?: string;
  /**
   * The dedicated surface that really holds this section's data, when one
   * exists — `'mcp_prebuilt_servers'` for the MCP catalogue.
   *
   * Server-declared, for the reason `page` is: a client that keyed a bespoke
   * editor on `id === 'mcp_servers'` would go on rendering it after the server
   * moved or withdrew the surface. Keying on the server's own word means the
   * server decides, and a client that does not recognise the value falls back
   * to rendering `unavailable_reason` — which is why that field STAYS set on a
   * managed section.
   */
  readonly managed_surface?: string;
  /**
   * Which admin page renders this section — `'agent_policies'`, or absent for
   * Configuration (the Features page is gone, #4201).
   *
   * Server-declared, and that is the point. The reference keeps this in TWO
   * client-side lists that must stay each other's exact complement. A section
   * added on the server would appear on Configuration, or on both, depending on
   * which list was updated. Declaring it once, next to the fields, is the same
   * correction #217 made when it moved `service_descriptors` out of the
   * client's section list. Placement only: who may read the section is its
   * `access`, whatever page shows it.
   */
  readonly page?: string;
  /** The heading of the Agent rules page the section is listed under. */
  readonly group?: string;
  /** The console area of the section (R0.5), which Configuration groups by (R3.7, issue 2538). */
  readonly access?: { readonly area?: string };
  /** `read` when the server would refuse the caller's save (R3.7); the PUT refuses either way. */
  readonly level?: 'read' | 'write';
}

/** The value of `page` for the sections the Agent rules page owns. */
export const ADMIN_CONFIG_PAGE_AGENT_POLICIES = 'agent_policies';

/**
 * What a section shows next to its values (the server's `status`): the
 * Delegation section's pending count and report-window hint (ADR-0044
 * Amendment 1, A1.3).
 */
export interface AdminConfigStatus {
  readonly pending?: number;
  readonly legacy?: number;
  readonly stale?: number;
  readonly mode?: string;
  readonly mode_stored?: boolean;
  readonly report_window_days?: number;
}

/** The GET body. Not exported: no call site outside this module reads it. */
interface AdminConfigValues {
  readonly values: Readonly<Record<string, unknown>>;
  readonly status?: AdminConfigStatus;
}

/** One section's stored values, and the status the server shows next to them. */
export interface AdminConfigSectionData {
  readonly values: Readonly<Record<string, unknown>>;
  readonly status: AdminConfigStatus | undefined;
}

/**
 * One query-key namespace, declared once.
 *
 * The save invalidates `adminConfigKeys.all`, so a key built ad hoc at a call
 * site would be a cache the write never refreshes — the read/write key-namespace
 * split that made saved data look absent in #132.
 */
const adminConfigKeys = {
  all: ['admin', 'configuration'] as const,
  schemas: () => ['admin', 'configuration', 'schemas'] as const,
  values: (sectionId: string) => ['admin', 'configuration', 'values', sectionId] as const,
};

/**
 * The server's own explanation of a refusal, when it gave one.
 *
 * It carries more weight on this page than on a listing: every one of the
 * server's refusals here is actionable and specific — a link scheme that would
 * execute in a reader's browser, a key the schema does not declare, a section
 * this deployment cannot serve — and collapsing them into "Failed to save" would
 * discard the only sentence that says which.
 *
 * A 401 does not arrive here (a 403 does, since issue 93):
 * `shared/api/http.ts` routes a 401 into the
 * single-flight re-auth path and reports `kind: 'auth'`, which carries no body.
 */
export function configFailureReason(error: unknown): string | undefined {
  if (!(error instanceof EliteaApiError)) return undefined;
  const failure = error.failure;
  if (failure.kind !== 'http') return undefined;
  const body = failure.body;
  if (typeof body !== 'object' || body === null) return undefined;
  const reason = (body as { error?: unknown }).error;
  return typeof reason === 'string' && reason !== '' ? reason : undefined;
}

/**
 * The field a 400 refusal names (`{"error": …, "field": "password"}`), so an
 * editor can show the reason on that control rather than above the form.
 */
export function configFailureField(error: unknown): string | undefined {
  if (!(error instanceof EliteaApiError)) return undefined;
  const failure = error.failure;
  if (failure.kind !== 'http') return undefined;
  const body = failure.body;
  if (typeof body !== 'object' || body === null) return undefined;
  const field = (body as { field?: unknown }).field;
  return typeof field === 'string' && field !== '' ? field : undefined;
}

/** The HTTP status of a failure, when it had one. Distinguishes 501 from 4xx. */
export function configFailureStatus(error: unknown): number | undefined {
  if (!(error instanceof EliteaApiError)) return undefined;
  const failure = error.failure;
  return failure.kind === 'http' ? failure.status : undefined;
}

/** `GET /console/plugin_config_schemas/console`. */
export function useAdminConfigSections(
  options: { enabled?: boolean } = {},
): UseQueryResult<readonly AdminConfigSection[], Error> {
  return useQuery({
    queryKey: adminConfigKeys.schemas(),
    enabled: options.enabled ?? true,
    // A caller who holds no section's permission is refused, and asking again does not change the answer.
    retry: (count, error) => configFailureStatus(error) !== 403 && count < 2,
    queryFn: async (): Promise<readonly AdminConfigSection[]> => {
      // `eliteaFetch` resolves the transport envelope, not the body; peeling it
      // by hand at a call site is what R-A6 exists to prevent, and forgetting to
      // peel it at all is #132's silent empty state.
      const body = unwrapBody(await eliteaFetch<unknown>(SCHEMAS_URL)) as
        | { sections?: AdminConfigSection[] }
        | undefined;
      return body?.sections ?? [];
    },
  });
}

/**
 * `GET /console/plugin_config_values/console/{section}`.
 *
 * `enabled` is false for a section the server declared unavailable. Fetching it
 * anyway would spend a request to be told 501 — and, worse, would put a failed
 * query behind a pane that already knows why it is empty, so the page would show
 * a load error over an explanation.
 */
export function useAdminConfigValues(
  sectionId: string | undefined,
  enabled: boolean,
): UseQueryResult<AdminConfigSectionData, Error> {
  return useQuery({
    ...adminConfigValuesQuery(sectionId ?? ''),
    enabled: enabled && sectionId !== undefined && sectionId !== '',
  });
}

/**
 * The values query of one section, as options: `useAdminConfigValues` for a
 * page that shows one section, `useQueries` for the Agent rules page that
 * shows a group of them. One query key either way, so a save refreshes both.
 */
function adminConfigValuesQuery(sectionId: string) {
  return {
    queryKey: adminConfigKeys.values(sectionId),
    queryFn: async (): Promise<AdminConfigSectionData> => {
      const body = unwrapBody(await eliteaFetch<unknown>(sectionValuesUrl(sectionId))) as
        | AdminConfigValues
        | undefined;
      return { values: body?.values ?? {}, status: body?.status };
    },
  };
}

export interface AdminConfigSave {
  readonly sectionId: string;
  readonly values: Readonly<Record<string, unknown>>;
  /** The dialog's reason of a save of the Maintenance section (R3.8b, issue 2614) or of one that widens Agentic Administration. */
  readonly reason?: AdminReason;
}

/** The action table key of a Maintenance save: its marked outcome, turning the mode on. */
export const MAINTENANCE_ON_ACTION: DangerousActionKey =
  'PUT /api/v2/console/plugin_config_values/console/{plugin} maintenance:on';

/** The action table keys of a save of the Agentic Administration section that widens it. */
export const AGENTIC_WIDEN_ACTION: DangerousActionKey =
  'PUT /api/v2/console/plugin_config_values/console/{plugin} agentic_administration:widen';
/** The action table key of a save of the Coding clients section that widens it. */
export const CODING_CLIENTS_WIDEN_ACTION: DangerousActionKey =
  'PUT /api/v2/console/plugin_config_values/console/{plugin} coding_clients:widen';
/** The action table key of a save of the Project backups section that turns a switch on. */
export const PROJECT_BACKUPS_WIDEN_ACTION: DangerousActionKey =
  'PUT /api/v2/console/plugin_config_values/console/{plugin} project_backups:widen';
/** The action table key of a save of the Secrets settings that turns the requirement of allowed hosts off. */
export const SECRET_HOSTS_OFF_ACTION: DangerousActionKey =
  'PUT /api/v2/console/plugin_config_values/console/{plugin} default_secrets:off';
export const AGENTIC_WIDEN_CRITICAL_ACTION: DangerousActionKey =
  'PUT /api/v2/console/plugin_config_values/console/{plugin} agentic_administration:widen_critical';

/** The action a section's reason is given for. */
function reasonActionOf(sectionId: string): DangerousActionKey {
  switch (sectionId) {
    case 'agentic_administration':
      return AGENTIC_WIDEN_ACTION;
    case 'coding_clients':
      return CODING_CLIENTS_WIDEN_ACTION;
    case 'project_backups':
      return PROJECT_BACKUPS_WIDEN_ACTION;
    case 'default_secrets':
      return SECRET_HOSTS_OFF_ACTION;
    default:
      return MAINTENANCE_ON_ACTION;
  }
}

/**
 * `PUT /console/plugin_config_values/console/{section}`.
 *
 * Sends only the keys the operator changed. The server applies exactly what it
 * is given and leaves the rest alone, so saving one card cannot blank another —
 * and a smaller body is a smaller surface for the validator to refuse over a
 * field nobody touched.
 */
export function useSaveAdminConfigValues(): UseMutationResult<void, Error, AdminConfigSave> {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ sectionId, values, reason }: AdminConfigSave) =>
      putSectionValues(
        sectionId,
        values,
        reason === undefined ? {} : reasonFields(reasonActionOf(sectionId), reason),
      ),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: adminConfigKeys.all });
    },
  });
}

/**
 * The same save, for a section that never asks a reason: every section of the
 * Agent rules page (#4201). A separate hook, because the one above is the
 * one that CAN send a reason and a caller of it must show the dialog
 * (`__tests__/dangerousAction.guard.test.ts`); this one cannot, so the group
 * save needs none.
 */
export function useSaveAdminPolicyValues(): UseMutationResult<void, Error, Omit<AdminConfigSave, 'reason'>> {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ sectionId, values }: Omit<AdminConfigSave, 'reason'>) => putSectionValues(sectionId, values, {}),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: adminConfigKeys.all });
    },
  });
}

async function putSectionValues(
  sectionId: string,
  values: Readonly<Record<string, unknown>>,
  extra: Readonly<Record<string, unknown>>,
): Promise<void> {
  await eliteaFetch<unknown>(sectionValuesUrl(sectionId), {
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ values, ...extra }),
  });
}
