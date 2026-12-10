// elitea_issues #5107/#5922/#5987 — Save used to ignore `isDirty`. Extracted
// so this condition stays out of the page's own complexity budget.
//
// Issue 3439: the save bar now stays mounted through a background refetch, so
// it is disabled until the refetched data has arrived.
export function canSaveApplication(
  isValid: boolean,
  isSaving: boolean,
  isDirty: boolean,
  isFetching: boolean,
): boolean {
  return isValid && !isSaving && isDirty && !isFetching;
}

/**
 * The FIRST load of what the actions act on, not every fetch (issue 3439),
 * as `EditPipeline.tsx`'s `editorIsLoading` does for the pipeline editor.
 * Publish and Unpublish invalidate the agent query, and a raw `isFetching`
 * gate unmounted the actions during that refetch, taking
 * `EntityLifecycleControls` and its "This version is no longer published."
 * notice with it. A version that is still loading (one picked in the
 * selector) keeps them hidden: Publish, Unpublish and Share act on it.
 */
export function actionsAreLoading(isFetching: boolean, detail: unknown, activeVersion: unknown): boolean {
  return isFetching && (detail === undefined || activeVersion === undefined);
}
