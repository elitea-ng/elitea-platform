import { renderHook } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { useKeepReadyPlan } from './useKeepReadyPlan';

const schemas = {
  github: { properties: { selected_tools: { definition_tokens: { a: 1_500 } } } },
  jira: { properties: { selected_tools: { definition_tokens: { b: 1_000 } } } },
};

vi.mock('../../api/useToolkitTypeSchemas', () => ({ useToolkitTypeSchemas: () => ({ toolkitTypeSchemas: schemas }) }));
vi.mock('@/shared/api/runtimeCapabilities', () => ({ useRuntimeCapabilities: () => ({ internal_tool_tokens: { planner: 400 } }) }));

const tools = [
  { type: 'github', keep_ready: true, settings: { selected_tools: ['a'] } },
  { type: 'jira', keep_ready: true, settings: { selected_tools: ['b'] } },
  { type: 'github', settings: { selected_tools: ['a'] } },
];

describe('useKeepReadyPlan', () => {
  it('offers nothing when the page does not keep anything ready', () => {
    const { result } = renderHook(() => useKeepReadyPlan({ projectId: '1', tools, keepReady: undefined }));
    expect(result.current.modules).toBeUndefined();
    expect(result.current.toolkit(0)).toBeUndefined();
  });

  it('shows the server numbers and warns about the ones past a fifth of the model, in page order', () => {
    const { result } = renderHook(() =>
      useKeepReadyPlan({ projectId: '1', tools, keepReady: { modules: ['planner'], onModulesChange: vi.fn(), windowTokens: 10_000 } }),
    );
    // A fifth of 10,000 is 2,000: the first toolkit (1,500) fits, the second (1,000) does not, and neither does the module after it.
    expect(result.current.toolkit(0)).toEqual({ tokens: 1_500, doesNotFit: false });
    expect(result.current.toolkit(1)).toEqual({ tokens: 1_000, doesNotFit: true });
    expect(result.current.toolkit(2)?.doesNotFit).toBe(false);
    expect(result.current.modules?.tokens).toEqual({ planner: 400 });
    expect([...(result.current.modules?.doNotFit ?? [])]).toEqual(['planner']);
  });

  it('warns about nothing when the size of the model is not known', () => {
    const { result } = renderHook(() =>
      useKeepReadyPlan({ projectId: '1', tools, keepReady: { modules: ['planner'], onModulesChange: vi.fn(), windowTokens: undefined } }),
    );
    expect(result.current.toolkit(1)?.doesNotFit).toBe(false);
    expect(result.current.modules?.doNotFit.size).toBe(0);
  });
});
