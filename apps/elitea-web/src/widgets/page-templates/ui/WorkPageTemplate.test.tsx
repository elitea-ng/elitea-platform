import { createRef } from 'react';

import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';
import type { SimpleBarInstance } from '@/shared/ui/ScrollableContainer';

import { WorkPageTemplate } from '..';

describe('WorkPageTemplate', () => {
  it('puts the zones in the order of a working screen', () => {
    const { container } = renderWithTheme(
      <WorkPageTemplate
        notice={<p>Notice.</p>}
        composer={<p>Composer.</p>}
        editor={<p>Editor.</p>}
        sidePanel={<p>Panel.</p>}
        overlays={<p>Dialog.</p>}
      >
        <p>Messages.</p>
      </WorkPageTemplate>,
    );
    expect(container.textContent).toBe('Notice.Messages.Composer.Editor.Panel.Dialog.');
  });

  it('scrolls the messages and not the composer', () => {
    const scrollRef = createRef<SimpleBarInstance>();
    renderWithTheme(
      <WorkPageTemplate composer={<p>Composer</p>} scrollRef={scrollRef}>
        <p>Messages</p>
      </WorkPageTemplate>,
    );
    const scroller = scrollRef.current?.getScrollElement();
    expect(scroller).toContainElement(screen.getByText('Messages'));
    expect(scroller).not.toContainElement(screen.getByText('Composer'));
  });

  it('keeps the greeting and the composer in one block in a new conversation', () => {
    renderWithTheme(
      <WorkPageTemplate centered composer={<p>Composer</p>}>
        <p>Greeting</p>
      </WorkPageTemplate>,
    );
    const block = screen.getByText('Greeting').parentElement;
    expect(block).toContainElement(screen.getByText('Composer'));
  });

  it.each([undefined, null, false])('leaves no empty zone for a composer and an editor that are %j', (nothing) => {
    const { container } = renderWithTheme(
      <WorkPageTemplate composer={nothing} editor={nothing}>
        <p>Messages</p>
      </WorkPageTemplate>,
    );
    const page = container.firstElementChild;
    expect(page?.children).toHaveLength(1);
    expect(page?.firstElementChild?.children).toHaveLength(1);
  });
});
