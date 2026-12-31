/**
 * The parts of an agent take their spacing from the scale and their colours
 * from the theme roles (ADR-0062 stage 4).
 */
import { screen } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { renderWithTheme, spacingStep } from '@/shared/ui/lib/testTheme';
import { rulesOf } from '@/test/rulesOf';

import { renderWithRouterAndProject } from '../__tests__/testUtils';
import { AttachmentSwitch } from './AttachmentSwitch';
import { ToolCard } from './ToolCard';

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  vi.stubGlobal(
    'ResizeObserver',
    class {
      observe(): void {}
      unobserve(): void {}
      disconnect(): void {}
    },
  );
});

afterEach(() => {
  vi.unstubAllGlobals();
  resetGeneratedClient();
});

describe('the parts of an agent', () => {
  it('«Show variables» of a tool under the pointer is in the readable primary', () => {
    renderWithTheme(
      <ToolCard
        tool={{ id: '00000001-0000-4000-8001-000000000000', type: 'custom', settings: {}, variables: [{ name: 'TOKEN', value: 'abc' }] }}
        context={{ viewMode: 'Owner' }}
        disassociate={{ onDisassociateTool: vi.fn() }}
        variables={{ onChangeVariable: vi.fn() }}
        toolSelection={{ onSelectedToolsChange: vi.fn() }}
      />,
    );
    const hover = rulesOf(screen.getByText('Show variables').parentElement as Element)
      .split('}')
      .filter((rule) => rule.includes(':hover'));
    expect(hover.join('}')).toContain('color: var(--el-palette-role-primaryText)');
  });

  it('the label of the attachments and its hint stand half a step apart', async () => {
    renderWithRouterAndProject(<AttachmentSwitch checked={false} onCheckedChange={vi.fn()} />, undefined);
    expect(getComputedStyle(await screen.findByText('Attachments')).gap).toBe(spacingStep(0.5));
  });
});
