import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, screen } from '@testing-library/react';
import { HttpResponse } from 'msw';
import type { ReactElement } from 'react';
import { vi } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { PipelineDraftDialog, type PipelineDraftDialogProps } from '../ui/PipelineDraftDialog';
import { SAVED_YAML } from './pipelineDraftFixtures';

/** The routes, props and steps the dialog tests share. */
export const BUILD_STREAM = '*/elitea_core/generate_pipeline_draft_stream/prompt_lib/:projectId';
export const BUILD_ONCE = '*/elitea_core/generate_pipeline_draft/prompt_lib/:projectId';
export const EDIT_STREAM = '*/elitea_core/edit_pipeline_draft_stream/prompt_lib/:projectId';
export const EDIT = { applicationId: 'a1', versionId: 'v1', savedInstructions: SAVED_YAML };

export const refusal = (status: number, code: string, extra: Record<string, unknown> = {}) => HttpResponse.json({ error: `refused ${code}`, code, ...extra }, { status });

export function renderDialog(props: Partial<PipelineDraftDialogProps> = {}): { onClose: ReturnType<typeof vi.fn>; onApplied: ReturnType<typeof vi.fn> } {
  const onClose = vi.fn();
  const onApplied = vi.fn();
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  renderWithTheme(
    (
      <QueryClientProvider client={queryClient}>
        <PipelineDraftDialog open onClose={onClose} onApplied={onApplied} projectId="p1" mode="build" {...props} />
      </QueryClientProvider>
    ) as ReactElement,
  );
  return { onClose, onApplied };
}

export function ask(text: string): void {
  fireEvent.change(screen.getByLabelText('Your request'), { target: { value: text } });
  fireEvent.click(screen.getByTestId('draft-generate'));
}
