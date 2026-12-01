/** Test kit for the additional folders' components: a render with a fake `AdditionalFoldersIpc` and a query client. */
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import type { ReactElement } from 'react';

import type { AdditionalFoldersIpc } from '@/shared/desktop/additionalFoldersIpc';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { AdditionalFoldersIpcProvider } from '../model/useAdditionalFolders';

export function renderWithFolders(ui: ReactElement, ipc: AdditionalFoldersIpc) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return renderWithTheme(
    <QueryClientProvider client={client}>
      <AdditionalFoldersIpcProvider ipc={ipc}>{ui}</AdditionalFoldersIpcProvider>
    </QueryClientProvider>,
  );
}
