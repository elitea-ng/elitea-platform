import { useCallback, useState } from 'react';

import { eliteaFetch } from '@/shared/api/generated/mutator';
import { triggerBlobDownload } from '@/shared/lib/download';

import { useSelectedProjectId } from './useSelectedProjectId';

/** @public */
export interface ExportToolkitParams {
  readonly toolkitId: string | undefined;
  readonly name: string | undefined;
  readonly onError?: (error: unknown) => void;
}

export interface ExportToolkit {
  /** Reads the export document and saves it as a file. Does nothing while the toolkit id is unknown. */
  readonly exportToolkit: () => void;
  readonly isExporting: boolean;
}

interface ExportToolkitResponse {
  readonly data: unknown;
}

/**
 * `GET /elitea_core/export_toolkit/prompt_lib/{projectId}/{id}` — no
 * generated endpoint exists for this route, so this calls the SAME
 * `eliteaFetch` primitive every generated endpoint wrapper calls internally,
 * with a hand-built relative URL. The answer is plain JSON, so `eliteaFetch`
 * is the right primitive; `shared/lib/download.ts`'s `exportMarkdown` hand-rolls
 * a raw `fetch()` only because its answer is a markdown blob.
 */
async function fetchToolkitExport(projectId: string, id: string): Promise<unknown> {
  const result = await eliteaFetch<ExportToolkitResponse>(`/elitea_core/export_toolkit/prompt_lib/${projectId}/${id}`, { method: 'GET' });
  return result.data;
}

/**
 * The toolkit page's Export, as an action a menu row calls. It was an icon
 * button on the page; the page's More actions menu holds it now (#4978), so
 * the action comes without a button.
 *
 * Ported from `apps/elitea-ui/src/pages/Toolkits/ExportToolkitButton.jsx` and
 * the toolkit branch of `pages/Common/Components/useExport.js`. The document
 * is the one the server writes, without credentials. It exports from the
 * caller's selected project (a public-project toolkit would need an explicit
 * project, which no caller supplies). `useToast()` is replaced by `onError`;
 * there is no analytics event (no SDK exists in this app).
 */
export function useExportToolkit({ toolkitId, name, onError }: ExportToolkitParams): ExportToolkit {
  const projectId = useSelectedProjectId();
  const [isExporting, setIsExporting] = useState(false);

  const run = useCallback(async () => {
    if (projectId === undefined || toolkitId === undefined) return;
    setIsExporting(true);
    try {
      const data = await fetchToolkitExport(projectId, toolkitId);
      const blob = new Blob([JSON.stringify(data, null, 2)], { type: 'application/json' });
      triggerBlobDownload(blob, `${name ?? toolkitId}.json`);
    } catch (error) {
      onError?.(error);
    } finally {
      setIsExporting(false);
    }
  }, [projectId, toolkitId, name, onError]);

  return { exportToolkit: () => void run(), isExporting };
}
