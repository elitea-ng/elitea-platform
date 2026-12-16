/**
 * What a transcript reads from its project, in one place: each restored
 * step's body on demand (`traceStepDetail.tsx`) and each thinking step's
 * model name from the model catalogue (`modelDisplayName.tsx`, issue 3913).
 * `ChatMessageList` mounts this once around the transcript.
 */
import type { ReactNode } from 'react';

import { ModelDisplayNameProvider } from './modelDisplayName';
import { TraceStepDetailProvider } from './traceStepDetail';

export function TranscriptProjectProviders({ projectId, children }: { readonly projectId?: string | undefined; readonly children: ReactNode }): ReactNode {
  return (
    <TraceStepDetailProvider projectId={projectId}>
      <ModelDisplayNameProvider projectId={projectId}>{children}</ModelDisplayNameProvider>
    </TraceStepDetailProvider>
  );
}
