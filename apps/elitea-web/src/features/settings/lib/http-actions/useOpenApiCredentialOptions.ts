/**
 * Options for the HTTP action rule's credential picker: "None" (0) plus the
 * project's `openapi` configurations, read through the generated
 * `listConfigurations` client. A rule whose stored id is not in the page
 * (deleted, or past the 200-row page) keeps an option of its own so the
 * select never silently shows "None" for a rule that has a credential.
 */
import { useMemo } from 'react';

import { useListConfigurations } from '@/shared/api/generated/configurations/configurations';
import type { ConfigurationListResponse } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import type { SingleSelectOption } from '@/shared/ui/SingleSelect';
import { shortId } from '@/shared/ui/IdText';

const OPENAPI_PARAMS = { type: ['openapi'], limit: 200 };

export function useOpenApiCredentialOptions(projectId: string, enabled: boolean, currentId: string | null): SingleSelectOption[] {
  const query = useListConfigurations(projectId, OPENAPI_PARAMS, { query: { enabled: !!projectId && enabled } });
  const body = query.data?.data as ConfigurationListResponse | undefined;

  return useMemo(() => {
    const options: SingleSelectOption[] = [
      { value: '', label: t('entities.httpActionRule.form.credentialNone', 'None') },
      ...(body?.items ?? []).flatMap((row) => (row.id === undefined ? [] : [{ value: row.id, label: row.label || row.elitea_title || row.type }])),
    ];
    if (currentId !== null && !options.some((option) => option.value === currentId)) {
      options.push({ value: currentId, label: shortId(currentId) });
    }
    return options;
  }, [body, currentId]);
}
