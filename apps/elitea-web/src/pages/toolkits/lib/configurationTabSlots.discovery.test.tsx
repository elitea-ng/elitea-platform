/**
 * The toolkit page's Auto-discovery switch (ADR-0080, #5029): the slot bag the
 * page hands `ConfigurationTab` renders the switch for the saved toolkit, shows
 * what the toolkit stores, and renders nothing before the toolkit is loaded.
 */
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderHook, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import type { ToolkitInstance } from '@/shared/api/generated/model';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { useConfigurationTabSlots } from './configurationTabSlots';

const PROJECT = '00000007-0000-4000-8001-000000000000';
const TOOLKIT = '00000007-0000-4000-8001-0000000000c1';

function detail(discoveryOff: boolean | undefined): ToolkitInstance {
  return {
    id: TOOLKIT, type: 'github', name: 'kit', description: '', settings: {}, meta: {}, created_at: '2026-12-31T00:00:00Z',
    author_id: PROJECT, ...(discoveryOff === undefined ? {} : { discovery_off: discoveryOff }),
  };
}

function slotFor(toolkit: ToolkitInstance | undefined, withProject = true) {
  const { result } = renderHook(() =>
    useConfigurationTabSlots({ renderCredentialPicker: undefined, mcpLoadTools: undefined, projectId: withProject ? PROJECT : undefined, detail: toolkit }),
  );
  return result.current.renderDiscoverySwitch;
}

function show(render: (() => React.ReactNode) | undefined) {
  renderWithTheme(<QueryClientProvider client={new QueryClient()}>{render?.()}</QueryClientProvider>);
}

describe('the toolkit page slot for Auto-discovery', () => {
  it('shows the switch on for a toolkit that stores no value', () => {
    show(slotFor(detail(undefined)));
    expect(screen.getByRole('switch', { name: 'Auto-discovery' })).toBeChecked();
    expect(screen.getByTestId('item-discovery-toolkit')).toBeInTheDocument();
  });

  it('shows the switch off for a toolkit that is switched out', () => {
    show(slotFor(detail(true)));
    expect(screen.getByRole('switch', { name: 'Auto-discovery' })).not.toBeChecked();
  });

  it('shows nothing before the toolkit is loaded or without a project', () => {
    show(slotFor(undefined));
    show(slotFor(detail(false), false));
    expect(screen.queryByRole('switch', { name: 'Auto-discovery' })).toBeNull();
  });
});
