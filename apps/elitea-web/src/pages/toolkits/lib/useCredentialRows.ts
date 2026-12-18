/**
 * The saved-configuration rows a credential picker offers, for one schema
 * section and one set of accepted configuration types.
 *
 * Port of the baseline's `useCredentialsData`
 * (`apps/elitea-ui/src/[fsd]/features/credentials/lib/hooks/
 * useCredentialsData.hooks.js`). It reads the same two sources the baseline
 * reads, in the same order:
 *
 *  1. the SELECTED project, with its shared rows (`include_shared=true`);
 *  2. the user's PERSONAL project, whose rows carry `private: true`.
 *
 * The personal query is skipped when the caller asks for public rows only, when
 * no personal project is known, and when the personal project IS the selected
 * one — each of those is a baseline branch, not a simplification. (The
 * baseline's fourth skip, the `vectorstorage` section, went with the pgvector
 * configuration type: no toolkit property references that section any more.)
 *
 * It lives in `pages/` because `features/toolkits` may not import
 * `features/credentials` (`no-sideways-features`) — see
 * `./credentialPicker.tsx` for the whole routing story.
 */
import { useCallback, useMemo } from 'react';

import { useRouter } from '@tanstack/react-router';

import type { Credential } from '@/entities/credential';
import { ConfigurationLists, normalizeCredentialPage } from '@/features/credentials';

import { usePersonalProjectId } from './usePersonalProjectId';

/** The baseline's own page size for this query (`useCredentialsData.hooks.js`: `pageSize: 500`, `sharedLimit: 500`) — a picker lists every row, it does not paginate. */
const PICKER_PAGE_SIZE = 500;

/**
 * One selectable row. Structurally assignable to `features/credentials`'
 * `CredentialOptionRow`, which is deliberately NOT re-exported from that
 * slice's barrel (its §3.5 20-symbol budget is full) — so the shape is
 * declared here and checked structurally at the `<CredentialsSelect>` call
 * site, the same technique `./sharepointAuthModals.tsx` already uses.
 */
export interface CredentialPickerRow {
  /**
   * The saved row's own id.
   *
   * The connection check needs it: every read path seals a stored secret as a
   * `{{secret.NAME}}` reference, so a credential can only be re-checked through
   * the SAVED-row route, which addresses the row by id and carries no body.
   */
  readonly id: string;
  readonly uuid?: string;
  readonly eliteaTitle: string;
  readonly isPrivate: boolean;
  readonly displayLabel: string;
  readonly type: string;
  /** The project the row itself belongs to — the test-connection call needs it, not the selected project. */
  readonly ownerProjectId: string | undefined;
  readonly data: Readonly<Record<string, unknown>>;
  /**
   * The in-app address of this credential's own configuration page (the
   * `/credentials/all/<id>` editor), and `undefined` when this project cannot
   * open it (a shared or personal row owned by another project).
   *
   * `CredentialOptionLabel` renders its "open in a new tab" action ONLY when
   * this is set. It used to carry the provider address the credential names
   * (`data.base_url`), so the action opened github.com instead of the
   * credential's configuration in Elitea (#2134). The prop keeps its name
   * because `CredentialOptionLabel` and `CredentialsSelect` forward it as is.
   */
  readonly credentialUrl?: string;
}

export interface UseCredentialRowsParams {
  readonly projectId: string | undefined;
  readonly section: string;
  /** The property's `configuration_types`. Empty means "accept every type". */
  readonly configurationTypes: readonly string[];
  readonly onlyPublic: boolean;
}

export interface UseCredentialRowsResult {
  readonly rows: readonly CredentialPickerRow[];
  readonly hasFetchedData: boolean;
  readonly isFetching: boolean;
  readonly refresh: () => void;
}

function readTitle(credential: Credential): string {
  const fromData = credential.data?.['title'];
  if (credential.eliteaTitle !== undefined && credential.eliteaTitle.trim() !== '') return credential.eliteaTitle;
  return typeof fromData === 'string' ? fromData : '';
}

/** `configuration.label || configuration.elitea_title || configuration.data?.title`, exactly as the baseline builds its option label. */
function readDisplayLabel(credential: Credential, eliteaTitle: string): string {
  if (credential.label !== undefined && credential.label.trim() !== '') return credential.label;
  return eliteaTitle;
}

/** Resolves the editor address of one row; kept apart so `toRows` stays under the complexity budget. */
type EditHref = (credentialId: string, ownerProjectId: string | undefined) => string | undefined;

function toRows(items: readonly Credential[], isPrivate: boolean, accepted: ReadonlySet<string>, editHref: EditHref): CredentialPickerRow[] {
  const rows: CredentialPickerRow[] = [];
  for (const item of items) {
    if (accepted.size > 0 && !accepted.has(item.type)) continue;
    const eliteaTitle = readTitle(item);
    // A row with no title cannot be selected: the value codec encodes the
    // empty string as "no selection", so such a row would silently clear the
    // field instead of picking anything.
    if (eliteaTitle === '') continue;
    const id = item.uid ?? item.id;
    const href = editHref(id, item.projectId);
    rows.push({
      id,
      ...(item.uuid !== undefined ? { uuid: item.uuid } : {}),
      eliteaTitle,
      isPrivate,
      displayLabel: readDisplayLabel(item, eliteaTitle),
      type: item.type,
      ownerProjectId: item.projectId,
      data: item.data ?? {},
      // Omitted rather than set to '' when this project cannot open the row:
      // the label renders the action on a truthy value, and an empty string
      // would open a new tab on nothing.
      ...(href !== undefined ? { credentialUrl: href } : {}),
    });
  }
  return rows;
}

export function useCredentialRows(params: UseCredentialRowsParams): UseCredentialRowsResult {
  const { projectId, section, configurationTypes, onlyPublic } = params;
  const personalProjectId = usePersonalProjectId();
  const router = useRouter();
  const editHref = useCallback<EditHref>(
    (credentialId, ownerProjectId) => {
      // The editor loads the row from the SELECTED project, so a row another
      // project owns (shared in, or personal) has no address here.
      if (ownerProjectId !== undefined && ownerProjectId !== projectId) return undefined;
      // `publicHref`: the row opens through `window.open`, which needs the router's base path (issue 3389).
      return router.buildLocation({ to: '/credentials/$tab/$credential_uid', params: { tab: 'all', credential_uid: credentialId } }).publicHref;
    },
    [router, projectId],
  );

  const wantsPersonalRows =
    !onlyPublic && personalProjectId !== undefined && personalProjectId !== projectId;

  const projectQuery = ConfigurationLists.usePage(
    { projectId: projectId ?? '', section, pageSize: PICKER_PAGE_SIZE, sharedLimit: PICKER_PAGE_SIZE, includeShared: true },
    { enabled: projectId !== undefined },
  );
  const personalQuery = ConfigurationLists.usePage(
    { projectId: personalProjectId ?? '', section, pageSize: PICKER_PAGE_SIZE, sharedLimit: PICKER_PAGE_SIZE, includeShared: true },
    { enabled: wantsPersonalRows },
  );

  const projectData = projectQuery.data;
  const personalData = personalQuery.data;

  const rows = useMemo(() => {
    const accepted = new Set(configurationTypes);
    const projectPage = projectData === undefined ? undefined : normalizeCredentialPage(projectData);
    const personalPage = wantsPersonalRows && personalData !== undefined ? normalizeCredentialPage(personalData) : undefined;
    return [
      ...toRows(projectPage?.items ?? [], false, accepted, editHref),
      ...toRows(projectPage?.shared?.items ?? [], false, accepted, editHref),
      ...toRows(personalPage?.items ?? [], true, accepted, editHref),
    ];
  }, [projectData, personalData, wantsPersonalRows, configurationTypes, editHref]);

  const refetchProject = projectQuery.refetch;
  const refetchPersonal = personalQuery.refetch;
  const refresh = useCallback(() => {
    void refetchProject();
    if (wantsPersonalRows) void refetchPersonal();
  }, [refetchProject, refetchPersonal, wantsPersonalRows]);

  // `hasFetchedData` gates the picker's own "no selection" placeholder and its
  // auto-select. It must stay FALSE while a query is still pending, or a
  // saved value renders as "not found" for one frame before the rows land.
  const hasFetchedData = projectId !== undefined && !projectQuery.isPending && (!wantsPersonalRows || !personalQuery.isPending);

  return {
    rows,
    hasFetchedData,
    isFetching: projectQuery.isFetching || (wantsPersonalRows && personalQuery.isFetching),
    refresh,
  };
}
