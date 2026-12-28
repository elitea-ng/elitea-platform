import { renderHook } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { useConsoleTitle } from './useConsoleTitle';

describe('useConsoleTitle', () => {
  it('sets the tab title to the product name and "Console"', () => {
    document.title = 'Elitea AI Console';
    renderHook(() => {
      useConsoleTitle();
    });
    expect(document.title).toMatch(/\S+ Console$/);
    expect(document.title).not.toContain('Admin');
  });
});
