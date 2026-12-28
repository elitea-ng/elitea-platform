import { act, renderHook } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { usePipelineAttachments } from './usePipelineAttachments';

function file(name: string): File {
  return new File(['content'], name, { type: 'text/plain' });
}

describe('usePipelineAttachments', () => {
  it('disableAttachments is true when internal_tools omits "attachments"', () => {
    const { result } = renderHook(() => usePipelineAttachments({ internalTools: ['internal_mcp'], versionId: '00000001-0000-4000-8001-000000000000' }));
    expect(result.current.disableAttachments).toBe(true);
  });

  it('disableAttachments is false when internal_tools includes "attachments"', () => {
    const { result } = renderHook(() =>
      usePipelineAttachments({ internalTools: ['internal_mcp', 'attachments'], versionId: '00000001-0000-4000-8001-000000000000' }),
    );
    expect(result.current.disableAttachments).toBe(false);
  });

  it('adds and deletes attachments when enabled', () => {
    const { result } = renderHook(() => usePipelineAttachments({ internalTools: ['attachments'], versionId: '00000001-0000-4000-8001-000000000000' }));

    act(() => result.current.onAttachFiles([file('a.txt'), file('b.txt')]));
    expect(result.current.attachments.map((f) => f.name)).toEqual(['a.txt', 'b.txt']);

    act(() => result.current.onDeleteAttachment(0));
    expect(result.current.attachments.map((f) => f.name)).toEqual(['b.txt']);
  });

  it('clears attachments as soon as attachments become disabled', () => {
    const { result, rerender } = renderHook(
      ({ internalTools }: { internalTools: readonly string[] }) => usePipelineAttachments({ internalTools, versionId: '00000001-0000-4000-8001-000000000000' }),
      { initialProps: { internalTools: ['attachments'] } },
    );

    act(() => result.current.onAttachFiles([file('a.txt')]));
    expect(result.current.attachments).toHaveLength(1);

    rerender({ internalTools: ['internal_mcp'] });
    expect(result.current.attachments).toHaveLength(0);
    expect(result.current.disableAttachments).toBe(true);
  });

  it('clears attachments when versionId changes', () => {
    const { result, rerender } = renderHook(
      ({ versionId }: { versionId: string }) => usePipelineAttachments({ internalTools: ['attachments'], versionId }),
      { initialProps: { versionId: '00000001-0000-4000-8001-000000000000' } },
    );

    act(() => result.current.onAttachFiles([file('a.txt')]));
    expect(result.current.attachments).toHaveLength(1);

    rerender({ versionId: '00000002-0000-4000-8001-000000000000' });
    expect(result.current.attachments).toHaveLength(0);
  });

  it('onClearAttachments empties the list directly', () => {
    const { result } = renderHook(() => usePipelineAttachments({ internalTools: ['attachments'], versionId: '00000001-0000-4000-8001-000000000000' }));
    act(() => result.current.onAttachFiles([file('a.txt')]));
    act(() => result.current.onClearAttachments());
    expect(result.current.attachments).toHaveLength(0);
  });
});
