/**
 * The key actions of the "Search and web providers" panel (#4199): which
 * provider's key dialog is open, the connection test verdicts, and the three
 * writes with the reason the dangerous-action dialog collects.
 */
import { useState } from 'react';

import { t } from '@/shared/i18n';

import { configFailureReason } from './api/adminConfigurationApi';
import {
  useDeleteAdminWebProviderKey,
  useSetAdminWebProviderKey,
  useTestAdminWebProviderKey,
  type WebProvider,
  type WebProviderTestResult,
} from './api/adminWebProvidersApi';
import { useAdminDangerousConfirm } from './useAdminDangerousConfirm';
import { useAdminWritable } from './adminWriteAccess';
import { ADMIN_ITEM } from './adminItemIds';
import { webProviderDeleteRequest, webProviderSetRequest } from './webProviderDangerous';

type TestResults = Readonly<Record<string, WebProviderTestResult>>;

/** The verdicts without one provider's, so a new test does not sit under the last answer. */
function withoutResult(results: TestResults, type: string): TestResults {
  return Object.fromEntries(Object.entries(results).filter(([key]) => key !== type));
}

function failedTest(failure: unknown): WebProviderTestResult {
  return {
    success: false,
    message: configFailureReason(failure) ?? t('pages.admin.webProviders.testFailed', 'The test could not be run.'),
  };
}

export function useWebProviderKeyActions() {
  const access = useAdminWritable(ADMIN_ITEM.providersModels);
  const setKey = access.guard(useSetAdminWebProviderKey());
  const removeKey = access.guard(useDeleteAdminWebProviderKey());
  const testKey = access.guard(useTestAdminWebProviderKey());
  const confirm = useAdminDangerousConfirm();
  const [editing, setEditing] = useState<WebProvider | undefined>(undefined);
  const [results, setResults] = useState<TestResults>({});

  const openKeyDialog = (provider: WebProvider) => {
    setKey.reset();
    setEditing(provider);
  };
  const askRemove = (provider: WebProvider) =>
    confirm.ask({
      ...webProviderDeleteRequest(provider.label),
      run: (reason) => removeKey.mutate({ type: provider.type, reason }),
    });
  const runTest = (provider: WebProvider) => {
    setResults((current) => withoutResult(current, provider.type));
    testKey.mutate(provider.type, {
      onSuccess: (result) => setResults((current) => ({ ...current, [provider.type]: result })),
      onError: (failure) => setResults((current) => ({ ...current, [provider.type]: failedTest(failure) })),
    });
  };
  const submitKey = (apiKey: string) => {
    if (editing === undefined) return;
    const provider = editing;
    confirm.ask({
      ...webProviderSetRequest(provider.label, provider.key_set),
      run: (reason) =>
        setKey.mutate(
          { type: provider.type, apiKey, reason },
          {
            onSuccess: () => {
              setEditing(undefined);
              // The mutation keeps its variables, and the key is one of them.
              setKey.reset();
            },
          },
        ),
    });
  };
  const closeKeyDialog = () => {
    setKey.reset();
    setEditing(undefined);
  };

  return {
    canWriteKeys: access.writable,
    editing,
    closeKeyDialog,
    setKeyError: setKey.error,
    removeKeyError: removeKey.error,
    testingType: testKey.isPending ? testKey.variables : undefined,
    results,
    dialog: confirm.dialog,
    openKeyDialog,
    askRemove,
    runTest,
    submitKey,
  };
}
