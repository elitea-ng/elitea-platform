import { act, renderHook, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { useToolkitEditorNotice } from './ToolkitEditorNotice';

function setup() {
  const hook = renderHook(() => useToolkitEditorNotice());
  return hook;
}

describe('the notice of a saved toolkit', () => {
  it('confirms a save with no warning in one sentence', () => {
    const hook = setup();
    act(() => hook.result.current.saved([]));
    renderWithTheme(<>{hook.result.current.view}</>);
    expect(screen.getByText('Toolkit saved.')).toBeInTheDocument();
  });

  // Fails without the change: a save never said that a secret does not allow the host.
  it('names the secret and the host when the saved toolkit points a secret at another host', () => {
    const hook = setup();
    act(() => hook.result.current.saved([{ secret: 'JIRA_TOKEN', host: 'other.example.org' }]));
    renderWithTheme(<>{hook.result.current.view}</>);
    expect(
      screen.getByText(/The secret JIRA_TOKEN does not allow the host other\.example\.org/),
    ).toBeInTheDocument();
  });

  it('counts the hosts when there are several', () => {
    const hook = setup();
    act(() =>
      hook.result.current.saved([
        { secret: 'A', host: 'a.example.org' },
        { secret: 'B', host: 'b.example.org' },
      ]),
    );
    renderWithTheme(<>{hook.result.current.view}</>);
    expect(screen.getByText(/2 hosts are not allowed by their secrets, for example a\.example\.org by A/)).toBeInTheDocument();
  });
});
