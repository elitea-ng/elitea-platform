/**
 * Issue 3559: the Chats caption scrolled away with the chat list, taking Search,
 * New folder, New chat and "⋯" with it. It now sticks to the top of the rail's
 * scroll region on an opaque surface, on the web rail and the desktop sidebar.
 */
import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { AppProviders } from '@/app/providers/AppProviders';

import { ChatsCaption } from '../ui/ChatsCaption';

/** The emotion style text of the element's own classes. */
function stylesOf(element: HTMLElement): string {
  const css = [...document.querySelectorAll('style')].map((style) => style.textContent ?? '').join('\n');
  return [...element.classList].map((name) => css.split('}').find((rule) => rule.includes(`.${name}`)) ?? '').join('\n');
}

function renderCaption(surface?: 'sideBar' | 'secondary'): HTMLElement {
  render(
    <AppProviders>
      <ChatsCaption open onToggle={() => undefined} onExpand={() => undefined} onNewChat={() => undefined} {...(surface !== undefined ? { surface } : {})} />
    </AppProviders>,
  );
  return screen.getByTestId('shell-chats-caption-bar');
}

describe('ChatsCaption (issue 3559)', () => {
  it('sticks to the top of the scroll region over the list', () => {
    const bar = renderCaption();
    expect(bar).toHaveStyle({ position: 'sticky', top: '0px', zIndex: '1' });
    expect(bar).toContainElement(screen.getByTestId('shell-chats-new'));
  });

  it('paints an opaque rail surface so the rows do not show through', () => {
    const web = renderCaption();
    expect(stylesOf(web)).toContain('var(--el-palette-background-sideBar)');
  });

  it('paints the desktop sidebar surface when asked', () => {
    const desktop = renderCaption('secondary');
    expect(stylesOf(desktop)).toContain('var(--el-palette-background-secondary)');
  });
});
