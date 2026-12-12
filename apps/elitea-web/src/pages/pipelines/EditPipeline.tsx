import { useCallback, useMemo, useState, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';

import { useNavigate, useParams, useSearch } from '@tanstack/react-router';
import { FormProvider } from 'react-hook-form';

import { ConfigurationTab, resetPipelineDraft, usePipelineVersionSync } from '@/features/pipelines';
import type { AgentLlmSettings } from '@/shared/api/agentLlmSettings';
import { t } from '@/shared/i18n';
import { ViewMode } from '@/shared/lib/enums';
import { usePageCrumbs } from '@/shared/ui/page-chrome';
import { disarmUnsavedChangesNavBlocker, useUnsavedChangesNavBlocker } from '@/widgets/app-shell';
import { PageToolbar, pageSx } from '@/widgets/page-header';

import { pipelineDetailDisplayName, toVersionSummaries } from './lib/editPipelineMappers';
import { showPipelineActions, useEditPipelineAccess } from './lib/useEditPipelineAccess';
import {
  buildPipelineConfigurationTabSlots,
  PipelineConfigurationTabBoundary,
} from './lib/pipelineConfigurationTabSlots';
import { useRefetchPipelineAfterSave } from './lib/useRefetchPipelineAfterSave';
import { usePipelineChatAdapter } from './lib/usePipelineChatAdapter';
import { usePipelineChatSlotContext } from './lib/usePipelineChatSlotContext';
import { usePipelineEditorUser } from './lib/usePipelineEditorUser';
import { useCorrectUserNameInUrl } from './lib/useCorrectUserNameInUrl';
import { useEditPipelineConfigurationTabBridge } from './lib/useEditPipelineConfigurationTabBridge';
import { useEditPipelineData } from './lib/useEditPipelineData';
import { useEditPipelineEditorBridge } from './lib/useEditPipelineEditorBridge';
import { useEditPipelineForm } from './lib/useEditPipelineForm';
import { useEditPipelineVersionFields } from './lib/useEditPipelineVersionFields';
import { useIsVersionNotFound } from './lib/useIsVersionNotFound';
import { useSelectedProjectId } from './lib/useSelectedProjectId';
import { EditPipelineActions } from './ui/EditPipelineActions';
import { EditPipelineAlerts } from './ui/EditPipelineAlerts';
import { EditPipelineNotFound } from './ui/EditPipelineNotFound';
import { EditPipelineSaveBar } from './ui/EditPipelineSaveBar';
import { EditPipelineVersionBar } from './ui/EditPipelineVersionBar';

/**
 * The `||` lives here rather than inline in `EditPipeline` purely to keep
 * that component under the §3.5 oxlint cyclomatic-complexity budget (12) —
 * the same reason `./lib/useEditPipelineData.ts` splits half its body into
 * one-line helpers. Behaviour is exactly `useUnsavedChangesNavBlocker(
 * isFormDirty || isYamlDirty)`; see the call site for what each half means.
 * `isFormDirty` is `useEditPipelineForm`'s combined flag — the RHF fields AND
 * the model picker, which lives outside the form.
 */
function useEditPipelineNavBlocker(isFormDirty: boolean, isYamlDirty: boolean): boolean {
  const hasUnsavedEdits = isFormDirty || isYamlDirty;
  useUnsavedChangesNavBlocker(hasUnsavedEdits);
  // Returned for the save bar's Discard, which is enabled on the same edits (issue 3396).
  return hasUnsavedEdits;
}

/**
 * Whether the editor has nothing to show YET — as opposed to "a request is in
 * flight", which is what `isFetching` means and which is also true for a
 * background refetch.
 *
 * `ConfigurationTab` renders a spinner INSTEAD of the editor while its
 * `isFetching` is set, unmounting the whole canvas and both side panels. That
 * was harmless while nothing ever refetched; `useRefetchPipelineAfterSave`
 * made it happen after every save, and the cost was measured in a browser: the
 * editor blanked, both panels reopened, and their collapse states were gone.
 * TanStack keeps the previous `detail` while it revalidates, so this keeps the
 * first-load spinner and leaves a refetch invisible.
 *
 * A module-scope function rather than an inline `&&` for the same reason
 * `useEditPipelineNavBlocker` above is one: the page is at the §3.5
 * cyclomatic-complexity ceiling (12) and one more branch breaches it.
 */
function editorIsLoading(isFetching: boolean, detail: unknown): boolean {
  return isFetching && detail === undefined;
}

function resolvePipelineViewMode(isReadOnly: boolean) {
  return isReadOnly ? ViewMode.Public : ViewMode.Owner;
}

/** The editor's controls (versions, save/cancel, actions) in the page toolbar. */
const actionsSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', flexWrap: 'wrap', minWidth: 0, gap: '0.75rem' };
const contentSx: SxProps<Theme> = {
  flex: 1,
  minHeight: 0,
  overflowY: 'auto',
  padding: '1.5rem',
};

interface EditPipelineParams {
  readonly tab?: string;
  readonly agentId?: string;
  readonly version?: string;
}

interface EditPipelineSearch {
  readonly isFromCreation?: string;
}

function parseApplicationId(agentId: string | undefined): number | undefined {
  if (agentId === undefined || !/^\d+$/.test(agentId)) return undefined;
  return Number(agentId);
}

/**
 * Ported from `apps/elitea-ui/src/pages/Pipelines/EditPipeline.jsx` —
 * ROUTE-020 `/pipelines/:tab/:agentId` (+ optional `/:version`, ROUTE-069;
 * spec §8.1). Structurally the pipelines-domain mirror of
 * `pages/agents/EditApplication.tsx` — a Pipeline literally IS an
 * Application row, and this page fetches and saves through the same seam.
 *
 * The detail/version fetch (`useEditPipelineData`), the version-level form
 * state (`useEditPipelineVersionFields`) and the RHF form + imperative save
 * (`useEditPipelineForm`) all live in `./lib/`, split out purely to stay
 * under the §3.5 400-line and complexity-12 budgets.
 *
 * **The configuration form is real.** The left pane used to render
 * "Configuration form is not available yet", on the stated grounds that the
 * `features/agents` panels it needs were not on that slice's public API.
 * They were, and had been since the AGENT editor mounted them; see
 * `./ui/EditPipelineConfigurationPanel.tsx` for what it composes and for the
 * one section (EDITOR NOTES) that is still withheld because the backend
 * persists no `notes` field anywhere.
 *
 * **Composition notes, all measured rather than assumed:**
 *  - `ApplicationTabBar`/`ApplicationControls` were never promoted into an
 *    `entities/` slice (verified: no `entities/application-tab-bar`
 *    directory exists here). This page reuses `CreateApplicationTabBar` for
 *    save/discard, the same substitution `pages/agents/EditApplication.tsx`
 *    makes.
 *  - Nav-blocking-when-dirty is armed below off the RHF form, the
 *    version-level fields AND the flow editor's YAML — anything one of the
 *    three can lose, the guard has to see.
 *  - The flow GRAPH round-trips (#135): `usePipelineVersionSync` seeds the
 *    editor stores from this version's `instructions` YAML + stored
 *    `pipeline_settings`, and `useEditPipelineForm` reads the live graph
 *    back out through `usePipelineGraphDraft` on save.
 *
 * **Read-only (public-viewer) gating, save-failure feedback and the
 * detail-404 page**: the baseline's `useViewMode()` hides the write
 * affordances whenever the selected project is the public one
 * (`ApplicationTabBar.jsx:65`); `isPublicPipelinesProject` reproduces that
 * default. A failed save surfaces as an inline `role="alert"` banner (this
 * app has no toast infrastructure). A 404/400 on the detail fetch renders
 * the dedicated not-found page rather than an empty editor shell.
 */
export function EditPipeline(): ReactNode {
  const projectId = useSelectedProjectId();
  const params = useParams({ strict: false }) as EditPipelineParams;
  const search = useSearch({ strict: false }) as EditPipelineSearch;
  const applicationId = parseApplicationId(params.agentId);
  const requestedVersionId = params.version;

  const { detail, versions, activeVersion, isFetching, isError, isDetailNotFound, explicitVersionId } = useEditPipelineData(
    projectId,
    applicationId,
    requestedVersionId,
  );

  const versionSummaries = useMemo(() => toVersionSummaries(versions), [versions]);
  const isVersionMissing = useIsVersionNotFound({
    version: requestedVersionId,
    isFetching,
    isError,
    versions: versionSummaries,
    skip: search.isFromCreation === 'true',
  });

  useCorrectUserNameInUrl(detail?.name);

  // #135 (read half): parse this version's `instructions` YAML and its saved
  // `pipeline_settings` geometry into the two flow-editor stores `ConfigurationTab`
  // -> `EditorPanel` render from. Without this the standalone editor page always
  // started from an empty document — a stored pipeline's graph was never shown,
  // so a save could only ever have written an empty graph back.
  usePipelineVersionSync({
    isCreateMode: false,
    versionDetails: activeVersion,
    versionId: activeVersion?.id,
  });

  // The version-level fields the configuration form edits (welcome message,
  // chat starters' siblings, variables, step limit, modules, model, tags).
  // Held outside the RHF form because `applicationCreationSchema` validates
  // none of them; see that hook for why `instructions` is NOT among them.
  const versionFields = useEditPipelineVersionFields(activeVersion);
  const { form, handleSave, isSaving, saveError, isDirty, admissionRefused } = useEditPipelineForm(
    detail,
    activeVersion,
    projectId,
    applicationId,
    versionFields,
  );
  const editor = useEditPipelineEditorBridge(form, versionFields, activeVersion === undefined ? undefined : Number(activeVersion.id));
  const { setFieldValue, versionDetails } = useEditPipelineConfigurationTabBridge(activeVersion, form.setValue, versionFields);
  useRefetchPipelineAfterSave(isSaving, saveError, projectId, applicationId, explicitVersionId);
  // The real `ChatConversationAdapter`, and the signed-in user the test chat's
  // conversation names as its author — both page-owned because `pages/` is the
  // layer allowed to reach `entities/conversation`, `entities/participant` and
  // `widgets/chat-box` at once. See `./lib/pipelineConfigurationTabGaps.tsx`.
  const chatAdapter = usePipelineChatAdapter();
  const chatUser = usePipelineEditorUser();
  /*
   * #133 — this used to be a write-only `const [, setIsYamlDirty]`: the
   * flow editor reported its dirtiness and the page dropped it. It is now
   * half of the page's answer to "does this editor hold unsaved work?".
   * (It is still NOT a save gate — the save path carries the live graph
   * since #135, so blocking save on unsaved YAML would be actively wrong:
   * unsaved YAML is exactly what Save is for. A visible dirty-state
   * indicator is still unbuilt.)
   */
  const [isYamlDirty, setIsYamlDirty] = useState(false);

  /*
   * #133 — arm the app-wide unsaved-changes guard. `widgets/app-shell`'s
   * `NavBlockerDialog` + its TanStack `useBlocker` are mounted under every
   * page and work; nothing on the standalone `/pipelines` editors ever
   * raised the flag, so a nav-link click discarded the edit silently. This
   * closes the "nav-blocking-when-dirty is dropped" gap this file's header
   * used to disclose.
   *
   * DISCLOSED, and deliberately in the OVER-prompting direction: a
   * successful save clears the RHF half (`useEditPipelineForm` resets the
   * form) but NOT `isYamlDirty`, because `useIsPipelineYamlCodeDirty`
   * compares the live `yamlCode` against `initYamlCode`, and the save path
   * invalidates no GET-side query (`useSaveApplicationVersion`'s own doc
   * comment) so nothing re-seeds that baseline. A user who edited the
   * canvas and saved therefore still gets one "unsaved changes?" prompt on
   * their next nav-away. That is the fail-safe direction — the same one
   * `NavBlockerDialog`'s header argues for — and strictly better than the
   * silent data loss it replaces. The real fix is re-seeding the editor
   * stores from the save's response; that needs a `features/pipelines`
   * export this page does not have.
   */
  const hasUnsavedEdits = useEditPipelineNavBlocker(isDirty, isYamlDirty);

  // Old app: `useViewMode.js` — `viewMode` defaults to `ViewMode.Public`
  // whenever the currently selected project equals `PUBLIC_PROJECT_ID`.
  // `ApplicationTabBar.jsx:65` only renders the Save/Save-New-Version
  // buttons when `viewMode !== ViewMode.Public` — every viewer reaching
  // this page through this unit's own public-project tabs (`Latest`/
  // `MyLiked`/`Trending`/the public "Admin" `PrivatePipelinesList`, none of
  // which pass a `viewMode` override on navigation) is a read-only viewer
  // of someone else's public pipeline, not its owner.
  // Issue 3509: also read-only without `application.update` (a Viewer keeps the version selector and the menu).
  const access = useEditPipelineAccess(projectId);
  const isReadOnlyView = access.isReadOnly;
  const isEditorLoading = editorIsLoading(isFetching, detail);

  /*
   * Confirming the discard dialog now actually DROPS the draft and LEAVES
   * editing, mirroring `pages/agents/EditApplication.tsx`'s `handleDiscarded`.
   * Measured defect (the blocker in this page's twin, plus one worse half
   * here): Discard was `form.reset()` alone — but the save path reads the
   * LIVE graph (`usePipelineGraphDraft`) and the un-reset `llmSettings`, so
   * a later Save silently PERSISTED the discarded canvas/model edits, and
   * the user stayed on the edit page with no way out. The store resets run
   * BEFORE the navigation so the in-memory draft is gone even while this
   * page is still mounted; the disarm must precede the navigation or the
   * just-reset form's blocker prompts a second time.
   */
  const versionFieldsReset = versionFields.reset;
  const navigate = useNavigate();
  const handleDiscarded = useCallback(() => {
    resetPipelineDraft();
    versionFieldsReset();
    disarmUnsavedChangesNavBlocker();
    void navigate({ to: '/pipelines/$tab', params: { tab: params.tab ?? 'latest' } });
  }, [versionFieldsReset, navigate, params.tab]);

  const applyVersionField = versionFields.applyFieldChange;
  const handleModelSettingsChange = useCallback(
    (next: AgentLlmSettings) => {
      applyVersionField('version_details.llm_settings', next);
    },
    [applyVersionField],
  );
  // Everything the test-chat slot needs to name the pipeline it talks to.
  const chatSlotContext = usePipelineChatSlotContext({
    projectId,
    applicationId: params.agentId,
    detail,
    activeVersion,
    user: chatUser,
  });

  /*
   * The real configuration form, rendered into `ConfigurationTab`'s
   * configuration-form slot — the left panel, where the baseline puts it.
   *
   * NOT memoised, deliberately. `GeneralFormPanel`/`ChatPanel` call their
   * render props straight through and hold them in no dependency array, so a
   * fresh slots object costs one re-render of components that were going to
   * re-render anyway — while a `useMemo` over it would need every one of this
   * panel's nine inputs in its dependency array, which is both a §3.5 breach
   * and a list that silently goes stale.
   */
  const configurationTabSlots = buildPipelineConfigurationTabSlots(
    {
      projectId,
      applicationId,
      activeVersion,
      editor,
      versionFields,
      isEditorDisabled: isReadOnlyView || isFetching || access.isPending,
      isDirty,
      isReadOnly: isReadOnlyView,
      onModelSettingsChange: handleModelSettingsChange,
    },
    chatSlotContext,
  );

  // The page's name is the shell's crumb (`Pipelines ▸ My pipeline`).
  usePageCrumbs([{ label: detail ? pipelineDetailDisplayName(detail) : t('pages.pipelines.editPipeline.title', 'Pipeline') }]);

  // Both dead ends render from `./ui/EditPipelineNotFound.tsx` — same copy,
  // same keys; see that file for why they left this one.
  if (isDetailNotFound) return <EditPipelineNotFound kind="pipeline" />;
  if (isVersionMissing) return <EditPipelineNotFound kind="version" />;

  return (
    <FormProvider {...form}>
      <Box sx={pageSx}>
        <PageToolbar
          secondaryActions={
            <Box sx={actionsSx}>
              {/*
                The version bar: version dropdown, Set-as-default, Delete version
                and Save-As-Version. Rendered OUTSIDE the writer-only block below
                on purpose — a public viewer keeps the selector and loses only the
                write affordances, which is what `AgentVersionControls`' own
                `canSaveNewVersion` gate (and `ApplicationTabBar.jsx:65`) means.
              */}
              <EditPipelineVersionBar
                projectId={projectId}
                applicationId={applicationId}
                tab={params.tab}
                versions={versions}
                activeVersion={activeVersion}
                isReadOnly={isReadOnlyView || access.isPending}
                /* `isEditorLoading`, NOT `isFetching` — the same distinction, and
                   the same measured cost, that `editorIsLoading` above records for
                   the canvas. `useRefetchPipelineAfterSave` refetches the detail
                   after EVERY save, and while that request is in flight a raw
                   `isFetching` unmounted this whole header row: the version
                   selector, "Save As Version", Share/Fork and the Save bar all
                   left the screen and came back. Journey J16b measured the
                   consequence as a 30s wait for a "Save As Version" button that
                   was not in the document — an author who saves and then takes a
                   version sees the control they are reaching for disappear. */
                isFetching={isEditorLoading}
                versionFields={versionFields.fields}
              />
              {showPipelineActions(access, isEditorLoading) && (
                <>
                  {!isReadOnlyView && (
                    <EditPipelineSaveBar
                      onSave={handleSave}
                      canSave={form.formState.isValid && !isSaving}
                      isSaving={isSaving}
                      isDirty={hasUnsavedEdits}
                      onDiscarded={handleDiscarded}
                    />
                  )}
                  {/* Chat + kebab (Share, Fork, Export, Delete; Publish hidden) */}
                  <EditPipelineActions
                    applicationId={params.agentId}
                    detail={detail}
                    activeVersion={activeVersion}
                    projectId={projectId}
                    tab={params.tab}
                  />
                </>
              )}
            </Box>
          }
        />
        <Box sx={contentSx}>
          <EditPipelineAlerts isError={isError} admissionRefused={admissionRefused} saveError={saveError} />
          <PipelineConfigurationTabBoundary>
            <ConfigurationTab
              isFetching={isEditorLoading}
              isError={isError}
              applicationId={applicationId}
              pipelineName={detail ? pipelineDetailDisplayName(detail) : undefined}
              versionDetails={versionDetails}
              versions={versions}
              setFieldValue={setFieldValue}
              setYamlDirty={setIsYamlDirty}
              adapter={chatAdapter}
              viewMode={resolvePipelineViewMode(isReadOnlyView)}
              slots={configurationTabSlots}
            />
          </PipelineConfigurationTabBoundary>
        </Box>
      </Box>
    </FormProvider>
  );
}
