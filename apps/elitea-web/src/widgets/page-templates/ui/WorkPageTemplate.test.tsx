import { createRef } from 'react';

import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';
import type { SimpleBarInstance } from '@/shared/ui/ScrollableContainer';

import { WorkPageTemplate, type WorkPageTemplateProps } from '..';

describe('WorkPageTemplate', () => {
  it('puts the zones in the order of a working screen', () => {
    const { container } = renderWithTheme(
      <WorkPageTemplate
        notice={<p>Notice.</p>}
        composer={<p>Composer.</p>}
        footnote={<p>Footnote.</p>}
        editor={<p>Editor.</p>}
        sidePanel={<p>Panel.</p>}
        overlays={<p>Dialog.</p>}
      >
        <p>Messages.</p>
      </WorkPageTemplate>,
    );
    expect(container.textContent).toBe('Notice.Messages.Composer.Footnote.Editor.Panel.Dialog.');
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

  it('keeps the composer, with its draft and focus, when the first message comes and when the editor opens', async () => {
    const page = (props: Partial<WorkPageTemplateProps>) => (
      <WorkPageTemplate composer={<input aria-label="Message" />} {...props}>
        <p>Content</p>
      </WorkPageTemplate>
    );
    const { rerender } = renderWithTheme(page({ centered: true }));
    const composer = screen.getByRole('textbox', { name: 'Message' });
    await userEvent.type(composer, 'Draft');
    // The same space at its sides in both, so it does not change its width with the first message.
    const row = composer.parentElement?.parentElement;
    const sideSpace = row ? getComputedStyle(row).paddingLeft : '';
    expect(sideSpace).not.toBe('');

    for (const props of [{ centered: false }, { editor: <p>Editor</p> }]) {
      rerender(page(props));
      expect(screen.getByRole('textbox', { name: 'Message' })).toBe(composer);
      expect(composer).toHaveValue('Draft');
      expect(composer).toHaveFocus();
      expect(row && getComputedStyle(row).paddingLeft).toBe(sideSpace);
    }
  });

  it.each([undefined, null, false, ''])('leaves no empty zone for a composer and an editor that are %j', (nothing) => {
    const { container } = renderWithTheme(
      <WorkPageTemplate composer={nothing} editor={nothing}>
        <p>Messages</p>
      </WorkPageTemplate>,
    );
    const page = container.firstElementChild;
    expect(page?.children).toHaveLength(1);
    const conversation = page?.firstElementChild;
    expect(conversation?.children).toHaveLength(1);
    // The messages alone: no empty row for the composer under them.
    expect(conversation?.firstElementChild?.children).toHaveLength(1);
  });
});
