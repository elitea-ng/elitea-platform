import { type ReactNode, useCallback, useMemo, useState } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { useQueryClient } from '@tanstack/react-query';
import { useNavigate, useParams, useSearch } from '@tanstack/react-router';

import { CreateToolkitToolTabBar, ToolkitForm, ToolkitTypeSelector, type ToolkitEditorDeps, toolkitEditorHooks, useToolkitCreate } from '@/features/toolkits';
import { getListToolkitInstancesQueryKey } from '@/shared/api/generated/toolkits/toolkits';
import { t } from '@/shared/i18n';
import { SearchParams } from '@/shared/lib/params';
import { safeReturnHref, withNewToolkitId } from '@/shared/lib/returnUrl';
import { usePageCrumbs } from '@/shared/ui/page-chrome';
import { PageToolbar, pageSx, useListSearchQuery } from '@/widgets/page-header';

import { useToolkitCredentialPickerSlot } from './lib/credentialPickerSlots';
import { useConnectorRefusal } from './lib/useConnectorRefusal';
import { useMcpLoadTools } from './lib/useMcpLoadTools';
import { SHAREPOINT_AUTH_MODALS } from './lib/sharepointAuthModals';
import { useSelectedProjectId } from './lib/useSelectedProjectId';
import { useProjectScopeIsTeam } from './lib/usePersonalProjectId';
import { CLEAN_VALIDATION, type EditToolDetail, type ToolkitValidationState } from './lib/toolkitFormTypes';

/**
 * The TYPE PICKER paints its own full-bleed filter band and divider
 * (`CategoryFilter`), so the page must not inset it — the baseline says the
 * same thing with `panelStyle={styles.emptyPanelStyle}` (`padding: 0 0`) while
 * no type is selected, and only pads the panel once the form is on screen.
 */
const selectorContentSx: SxProps<Theme> = { flex: 1, minHeight: 0, overflowY: 'auto' };
const contentSx: SxProps<Theme> = { flex: 1, minHeight: 0, overflowY: 'auto', padding: '1.5rem' };
const errorSx: SxProps<Theme> = { marginBottom: '1rem' };

export interface CreateToolkitDeps {
  /** Same `UseToolkitCreateMutation` shape as `useToolkitCreate()` (`features/toolkits`' `api/toolkits.ts`, the real generated `POST /elitea_core/tools/prompt_lib/{projectId}`) — injected only by tests or callers wrapping the write. */
  readonly createToolkit: ToolkitEditorDeps['createToolkit'];
}

export interface CreateToolkitProps {
  readonly isMCP?: boolean;
  readonly isApplication?: boolean;
  /**
   * OPTIONAL since Phase 1c. `createToolkit` is now a real generated
   * operation, so this page supplies `useToolkitCreate()` itself and callers
   * only pass `deps` to override it (tests, or a caller that needs to wrap
   * the write). It used to be required because no generated endpoint
   * existed — see the CORRECTION in `features/toolkits/api/toolkits.ts`.
   */
  readonly deps?: CreateToolkitDeps;
}

interface CreateToolkitRouteParams {
  readonly toolkitType?: string;
}

/** `ToolkitForm`'s `onSave` is a required prop, but this page always renders it with `hideOperationButtons` — see the module doc comment. */
function noopSave(): Promise<Readonly<Record<string, unknown>>> {
  return Promise.resolve({});
}

/** `toolkit_name`-flagged settings-key resolution — local duplicate of `SaveToolkitButton.tsx`'s `toolkitNameSettingsKey` (this same slice, not exported — its own budget is already at the §3.5 ceiling, see `features/toolkits/index.ts`'s own doc comment). */
function toolkitNameFromSettings(editToolDetail: EditToolDetail): string | undefined {
  const schema = editToolDetail.schema as { readonly properties?: Readonly<Record<string, { readonly toolkit_name?: boolean }>> } | undefined;
  const key = Object.keys(schema?.properties ?? {}).find((candidate) => schema?.properties?.[candidate]?.toolkit_name);
  return key === undefined ? undefined : (editToolDetail.settings?.[key] as string | undefined);
}

/**
 * Local duplicate of `CreateToolkitToolTabBar.tsx`'s `isPrebuildMcpType`
 * (`features/toolkits`, this same predicate) — not imported because that
 * symbol is not on the slice's public API and `features/toolkits/index.ts`
 * sits at its 20/20 §3.5 `slice-public-api` ceiling (its own budget-note
 * comment); deep imports are barred by `no-deep-slice-import`. Pre-built MCP
 * toolkit types are prefixed `mcp_`, while the bare `'mcp'` type means
 * "remote MCP", not pre-built.
 */
function isPrebuildMcpType(toolkitType: string | undefined): boolean {
  return typeof toolkitType === 'string' && toolkitType.startsWith('mcp_') && toolkitType !== 'mcp';
}

/**
 * Which detail route a successful create lands on — the baseline's
 * destination branch (`apps/elitea-ui/src/pages/Toolkits/
 * CreateToolkitToolTabBar.jsx:148-156`): pre-built `mcp_*` types go to the
 * MCP detail page even when created from `/toolkits/create`.
 */
export function createdEntityKind(isMCP: boolean, isApplication: boolean, toolkitType: string | undefined): 'mcp' | 'app' | 'toolkit' {
  if (isMCP || isPrebuildMcpType(toolkitType)) return 'mcp';
  return isApplication ? 'app' : 'toolkit';
}

function resolveCreateTitle(isApplication: boolean, isMCP: boolean): string {
  if (isApplication) return t('pages.toolkits.createToolkit.titleApplication', 'New Application');
  return isMCP ? t('pages.toolkits.createToolkit.titleMcp', 'New MCP') : t('pages.toolkits.createToolkit.titleToolkit', 'New Toolkit');
}

/** The type gallery's search, in the page toolbar. */
function resolveSearchPlaceholder(isApplication: boolean, isMCP: boolean): string {
  if (isApplication) return t('toolkits.toolkitTypeSelector.searchApplication', 'Search applications');
  return isMCP ? t('toolkits.toolkitTypeSelector.searchMcp', 'Search MCPs') : t('toolkits.toolkitTypeSelector.searchToolkit', 'Search toolkits');
}

/**
 * Ported from `apps/elitea-ui/src/pages/Toolkits/CreateToolkit.jsx` (274
 * lines) — ROUTE-027/028 `/toolkits/create[/:toolkitType]` (+ the
 * `/mcps/create[/:toolkitType]` sibling, `isMCP`; `/apps/create[/:appType]`
 * also renders this same baseline component with `isApplication` — see
 * below). Unit A4g.
 *
 * DISCLOSED DEVIATIONS:
 *  - **No ambient Formik context.** `editToolDetail`/`formValues` are
 *    explicit local state, matching every sibling `features/*`/`pages/*`
 *    port's "no Formik" convention this whole batch already established
 *    (`CreateApplication.tsx`'s own doc comment).
 *  - **The create mutation is real** (`POST /elitea_core/tools/prompt_lib/
 *    {projectId}` — `useToolkitCreate`, see `features/toolkits`' `api/
 *    toolkits.ts` Phase-1c CORRECTION), supplied by this page itself;
 *    `deps.createToolkit` remains only as a test/wrapper override. All three
 *    live routes (`src/routes/_shell/{toolkits,mcps,apps}/create.tsx`)
 *    render this page. On success the page REPLACES the create route with
 *    the created entity's detail route (`createdEntityKind` above — the
 *    baseline's `CreateToolkitToolTabBar.jsx:148-166` destination branch;
 *    replace so Back does not reopen a stale, still-dirty create form).
 *    The exception is the `ReturnUrl`/`SourceApplicationId` round trip
 *    (issue 3684): opened from an agent or pipeline's + Toolkit / + MCP
 *    "Create new", Save of a toolkit or MCP goes back to `return_url` with
 *    `?newToolkitId=`, which `features/agents/ui/ToolMenu.tsx` attaches (an
 *    application create keeps its own destination). Only an in-app
 *    `return_url` is honoured (`shared/lib/returnUrl`); anything else falls
 *    back to the detail route.
 *  - **The baseline's `CreateToolkitToolTabBar` save button used to fire a
 *    global `eventEmitter` event another component listened for.** The
 *    ALREADY-PORTED `CreateToolkitToolTabBar.tsx` (this same unit) dropped
 *    that indirection — its own doc comment: "The caller... owns: The
 *    actual save trigger and its network call." This page IS that caller —
 *    `handleSave` below builds the create-mutation body directly from
 *    `editToolDetail`/`formValues` and calls `deps.createToolkit`.
 *  - **`ToolkitForm`'s `formValues`/`formInitialValues`/`onSetFormField`
 *    track name/description separately from `editToolDetail`** (that
 *    component's own `editField`: name/description edits route through
 *    `onSetFormField`, everything else through `onChangeToolDetail` — see
 *    that file's own source). This page wires `onSetFormField` to update
 *    `formValues` state, unlike the ALREADY-LANDED `ToolkitEditor.tsx`'s
 *    create-mode body (`ToolkitEditorParts.tsx`'s `ToolkitEditorBody`),
 *    which does not pass `onSetFormField` at all — noted as an
 *    already-existing, out-of-this-unit's-current-change gap in that file,
 *    not repeated here since wiring it is a one-line addition.
 *  - **Custom-`create_url` iframe fallback DROPPED, real backend gap, not a
 *    porting shortcut.** The baseline's `toolSchema?.metadata?.interface?.
 *    create_url` (+ the sibling `EditToolkit.jsx`'s `app_url`) is the SAME
 *    class of "let this specific integration serve its own custom UI"
 *    mechanism `pages/apps/AppDetail.tsx`'s own `useAppDetail.ts` already
 *    found has NO backend support: `grep -rn "create_url\|app_url"
 *    --include="*.go" services/` (elitea-main) returns zero hits — the
 *    field is never populated by the Go backend this app talks to (same
 *    dead-legacy-plugin-runtime class as `custom_ui_route`/`ui_host`, see
 *    that hook's own doc comment for the full citation). The standard
 *    form/selector flow below is therefore the ONLY reachable path, not a
 *    narrowed one.
 *  - **GA event tracking** — dropped outright, same documented gap every
 *    other editor in this session gives (no analytics-event SDK exists).
 *  - **`isApplication` is accepted (and the title/copy branches on it) for
 *    baseline call-site parity** (the SAME component renders `/apps/create`
 *    in the baseline — `ProtectedRoutes.jsx:229-230`), but wiring the real
 *    `/apps/create` route to THIS page (vs. a separate `pages/apps`-owned
 *    page) is a decision for whoever owns route-to-page wiring / the `apps`
 *    domain (unit A6, already landed in batch 1) — not this unit's call to
 *    make unilaterally. Flagged, not silently re-architected.
 */
export function CreateToolkit({ isMCP = false, isApplication = false, deps }: CreateToolkitProps): ReactNode {
  const defaultCreateToolkit = useToolkitCreate();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const params = useParams({ strict: false }) as CreateToolkitRouteParams;
  const projectId = useSelectedProjectId();
  const connector = useConnectorRefusal(deps?.createToolkit ?? defaultCreateToolkit, projectId);
  // The create goes through a plain function, not the generated mutation hook,
  // so nothing told the list its rows were stale: the list the user returned to
  // showed the old page until a manual refresh (#2144). Wrapped here, not at the
  // call site, to keep `handleSave` inside its dependency budget.
  const createWithConnector = connector.wrapped;
  const createToolkitMutation = useCallback<typeof createWithConnector>(
    async (input) => {
      const created = await createWithConnector(input);
      void queryClient.invalidateQueries({ queryKey: getListToolkitInstancesQueryKey(input.projectId) }).catch(() => undefined);
      return created;
    },
    [createWithConnector, queryClient],
  );
  // #902: names the secret picker's CREATE entry after the project scope.
  const isTeamProject = useProjectScopeIsTeam(projectId);

  const [editToolDetail, setEditToolDetail] = useState<EditToolDetail | null>(null);
  const [formValues, setFormValues] = useState<Readonly<Record<string, unknown>>>({ type: params.toolkitType ?? '' });
  const [isDirty, setIsDirty] = useState(false);
  const [isCreating, setIsCreating] = useState(false);
  const [validation, setValidation] = useState<ToolkitValidationState>(CLEAN_VALIDATION);
  const [createError, setCreateError] = useState<unknown>(undefined);
  /**
   * #613. The server now refuses a save whose credential reference does not
   * resolve, and answers with per-field `settings_errors`. Without this
   * supplier the page swallowed that body whole: the catch below turned every
   * 400 into the one fixed banner string, and `ToolkitForm`'s server-error
   * channel had no producer anywhere in the app.
   */
  const saveValidation = toolkitEditorHooks.useToolkitSaveValidation();

  /*
   * #308 — the credential picker, supplied here for the same reason
   * `EditToolkit.tsx` supplies it: `features/toolkits` may not import
   * `features/credentials` (`no-sideways-features`), and this page may import
   * both. A toolkit being created needs a credential before its first save,
   * so this root cannot be skipped.
   *
   * `sharepointAuthModals` used to sit in a module-level constant. It moved
   * into this `useMemo` because the picker is hook-derived (it closes over
   * `projectId`) and both slots must travel in one object.
   */
  // #953: `isCreating: true` pre-selects the only saved credential here — see `credentialPickerSlots.tsx`'s doc comment (elitea_issues#4138 is why EditToolkit.tsx must not set this).
  const renderCredentialPicker = useToolkitCredentialPickerSlot(projectId, undefined, true);

  const handleSelectTool = useCallback((detail: EditToolDetail) => {
    setEditToolDetail(detail);
    setIsDirty(true);
  }, []);

  const handleSetFormInitialValues = useCallback((updater: (prev: Readonly<Record<string, unknown>>) => Readonly<Record<string, unknown>>) => {
    setFormValues(updater);
  }, []);

  const handleChangeToolDetail = useCallback(
    (updater: (prev: EditToolDetail | null) => EditToolDetail | null) => {
      setIsDirty(true);
      setEditToolDetail(updater);
      // The previous refusal described the PREVIOUS settings. Dropping it here
      // is what re-arms Save: `handleSave` below refuses to re-issue a request
      // whose recorded refusal is still on screen, so without this the gate
      // would stay latched shut on an error the user has already fixed.
      saveValidation.clearSaveErrors();
    },
    [saveValidation],
  );

  /**
   * The "Load Tools" wiring for a Remote or pre-built MCP toolkit. It has to be
   * built AFTER `handleChangeToolDetail`, which it writes the discovered tool
   * names through — see `./lib/useMcpLoadTools.tsx` for why the slot was inert
   * until now.
   */
  const mcpLoadTools = useMcpLoadTools({ projectId, editToolDetail, onChangeToolDetail: handleChangeToolDetail });
  const toolkitFormSlots = useMemo(
    () => ({
      sharepointAuthModals: SHAREPOINT_AUTH_MODALS,
      renderCredentialPicker,
      ...(mcpLoadTools !== undefined && { toolActionsExtra: mcpLoadTools, mcpAuthStatus: mcpLoadTools.mcpAuthStatus }),
    }),
    [renderCredentialPicker, mcpLoadTools],
  );

  const handleSetFormField = useCallback((field: string, value: unknown) => {
    setFormValues((prev) => ({ ...prev, [field]: value }));
  }, []);

  const handleClearEditTool = useCallback(() => {
    setEditToolDetail(null);
    setFormValues({ type: params.toolkitType ?? '' });
    setIsDirty(false);
    setValidation(CLEAN_VALIDATION);
  }, [params.toolkitType]);

  // Opened from an agent or pipeline's "Create new" (issue 3684): Save goes back there with the toolkit to attach.
  const search = useSearch({ strict: false }) as Readonly<Record<string, unknown>>;
  const returnHref = safeReturnHref(search[SearchParams.ReturnUrl]);
  const navigateToCreated = useCallback(
    (type: string, id: string) => {
      // An application id is not a toolkit id: the agent would attach whatever toolkit shares it.
      if (returnHref !== undefined && !isApplication) {
        void navigate({ href: withNewToolkitId(returnHref, id), replace: true });
        return;
      }
      const kind = createdEntityKind(isMCP, isApplication, type);
      if (kind === 'mcp') {
        void navigate({ to: '/mcps/$tab/$mcpId', params: { tab: 'all', mcpId: id }, replace: true });
      } else if (kind === 'app') {
        void navigate({ to: '/apps/$tab/$appId', params: { tab: 'all', appId: id }, replace: true });
      } else {
        void navigate({ to: '/toolkits/$tab/$toolkitId', params: { tab: 'all', toolkitId: id }, replace: true });
      }
    },
    [navigate, returnHref, isMCP, isApplication],
  );

  const handleSave = useCallback(async () => {
    if (projectId === undefined || editToolDetail?.type === undefined) return;
    // A refusal that is still on screen is not re-submitted: the body has not
    // changed, so the answer would not either. Any real edit drops it
    // (handleChangeToolDetail below), which is what re-arms Save.
    // A blank or over-limit name stops the save and shows on its field (#3779, #3777).
    // Only the name gates here: other required fields (a credential) are the server's call, as before.
    if (validation.nameInvalid === true || validation.overLimit === true) {
      validation.triggerValidation();
      return;
    }
    if (saveValidation.toolkitValidation.isError) return;
    setIsCreating(true);
    setCreateError(undefined);
    saveValidation.clearSaveErrors();
    try {
      const name = toolkitNameFromSettings(editToolDetail) ?? (formValues['name'] as string | undefined);
      const description = formValues['description'] as string | undefined;
      const created = await createToolkitMutation({
        projectId,
        type: editToolDetail.type,
        ...(name !== undefined ? { name } : {}),
        ...(description !== undefined ? { description } : {}),
        settings: editToolDetail.settings,
        meta: editToolDetail.meta,
      });
      // A successful create used to be silently discarded here — the form
      // stayed dirty and a second Save duplicated the toolkit. Baseline
      // parity (`CreateToolkitToolTabBar.jsx:148-166`): REPLACE the create
      // route with the created entity's detail route, so Back does not
      // reopen a stale create form, or back to the agent that asked for it
      // (issue 3684, see the module doc).
      setIsDirty(false);
      navigateToCreated(editToolDetail.type, String(created.id));
    } catch (error) {
      // A refusal that names fields is shown ON those fields; the generic
      // banner is kept for everything else (a 500, a dropped connection),
      // where there is no field to point at.
      setCreateError(saveValidation.reportSaveError(error) ? undefined : error);
    } finally {
      setIsCreating(false);
    }
  }, [projectId, editToolDetail, formValues, createToolkitMutation, navigateToCreated, saveValidation, validation]);

  // The page's name is the shell's crumb (`Toolkits ▸ New Toolkit`): the section crumb leads back to the list.
  usePageCrumbs([{ label: resolveCreateTitle(isApplication, isMCP) }]);
  const searchQuery = useListSearchQuery();

  return (
    <Box sx={pageSx}>
      {editToolDetail ? (
        <PageToolbar
          secondaryActions={
            <CreateToolkitToolTabBar
              toolkitType={editToolDetail.type}
              isDirty={isDirty && validation.overLimit !== true}
              isSaving={isCreating}
              isMCP={isMCP}
              isApplication={isApplication}
              onSave={() => void handleSave()}
              onClearEditTool={handleClearEditTool}
            />
          }
        />
      ) : (
        <PageToolbar search={{ placeholder: resolveSearchPlaceholder(isApplication, isMCP), 'data-testid': 'toolkit-type-search' }} />
      )}
      <Box sx={editToolDetail ? contentSx : selectorContentSx}>
        {createError !== undefined && connector.orFallback(
          <Typography role="alert" variant="bodyMedium" sx={errorSx}>
            {t('pages.toolkits.createToolkit.error', 'Failed to create the toolkit.')}
          </Typography>,
        )}
        {editToolDetail ? (
          <ToolkitForm
            editToolDetail={editToolDetail}
            onChangeToolDetail={handleChangeToolDetail}
            isEditing={false}
            isToolDirty={isDirty}
            hideConfigurationNameInput
            projectId={projectId}
            {...(isTeamProject === undefined ? {} : { isTeamProject })}
            formValues={formValues}
            formInitialValues={formValues}
            onSetFormField={handleSetFormField}
            hideOperationButtons
            isMCP={isMCP}
            onSave={noopSave}
            onValidationStateChange={setValidation}
            toolkitValidation={saveValidation.toolkitValidation}
            slots={toolkitFormSlots}
          />
        ) : (
          <ToolkitTypeSelector
            onSelectTool={handleSelectTool}
            setFormikInitialValues={handleSetFormInitialValues}
            isMCP={isMCP}
            isApplication={isApplication}
            searchQuery={searchQuery}
          />
        )}
      </Box>
    </Box>
  );
}
