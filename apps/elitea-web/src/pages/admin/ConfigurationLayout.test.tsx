/**
 * The two panes of Admin › Configuration. jsdom has no layout, so these tests
 * pin what causes the old defect (a selection that left the view where it was)
 * and the structure that keeps the list in view; only a picture proves the
 * form's first line is on screen at 1280x720.
 */
import { describe, expect, it, vi } from 'vitest';
import { render, screen } from '@testing-library/react';

import { CONFIGURATION_NARROW_QUERY, ConfigurationLayout, configurationLayoutSx, configurationNavSx } from './ConfigurationLayout';

function Layout({ activeId }: { readonly activeId: string | undefined }) {
  return (
    <ConfigurationLayout activeId={activeId} nav={<button type="button">list</button>}>
      <p>form</p>
    </ConfigurationLayout>
  );
}

describe('ConfigurationLayout', () => {
  it('brings the start of the form into view and focuses it when another section is chosen', () => {
    const scrollIntoView = vi.fn();
    window.HTMLElement.prototype.scrollIntoView = scrollIntoView;
    const { rerender } = render(<Layout activeId="a" />);
    expect(scrollIntoView).not.toHaveBeenCalled();
    rerender(<Layout activeId="banner" />);
    expect(scrollIntoView).toHaveBeenCalledWith({ block: 'start' });
    expect(screen.getByTestId('admin-configuration-form-pane')).toHaveFocus();
  });

  it('does not move anything for the first section the page picks by itself', () => {
    const scrollIntoView = vi.fn();
    window.HTMLElement.prototype.scrollIntoView = scrollIntoView;
    const { rerender } = render(<Layout activeId={undefined} />);
    rerender(<Layout activeId="a" />);
    expect(scrollIntoView).not.toHaveBeenCalled();
  });

  it('keeps the list in view beside the form, and stacks them in a narrow window', () => {
    expect(configurationNavSx).toMatchObject({ position: 'sticky', top: 0, overflowY: 'auto' });
    expect(configurationNavSx[CONFIGURATION_NARROW_QUERY]).toMatchObject({ position: 'static' });
    expect(configurationLayoutSx.gridTemplateColumns).toContain('minmax(0, 1fr)');
    expect(configurationLayoutSx[CONFIGURATION_NARROW_QUERY].gridTemplateColumns).toBe('minmax(0, 1fr)');
  });
});
