import { screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme, spacingStep } from '@/shared/ui/lib/testTheme';

import WorkspaceIsReady from './WorkspaceIsReady';

describe('WorkspaceIsReady', () => {
  it('paints the text in the text role on the background role, and spaces the logo on the scale', () => {
    renderWithTheme(<WorkspaceIsReady onJumpIn={vi.fn()} />);
    const title = screen.getByText(/workspace is ready!$/);
    const left = title.parentElement as HTMLElement;
    const banner = left.parentElement?.parentElement as HTMLElement;
    expect(getComputedStyle(title).color).toBe('var(--el-palette-role-text)');
    expect(getComputedStyle(left).gap).toBe(spacingStep(1.5));
    expect(getComputedStyle(banner).backgroundColor).toBe('var(--el-palette-role-bg)');
  });
});
