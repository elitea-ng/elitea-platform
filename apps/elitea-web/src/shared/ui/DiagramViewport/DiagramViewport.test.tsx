import { act, fireEvent, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '../lib/testTheme';
import { DiagramViewport } from '.';

function renderViewport() {
  renderWithTheme(
    <DiagramViewport label="Request flow" data-testid="viewport">
      <svg data-testid="diagram-svg" />
    </DiagramViewport>,
  );
  return {
    frame: screen.getByTestId('viewport'),
    surface: within(screen.getByTestId('viewport')).getByTestId('diagram-viewport'),
  };
}

const scaleOf = (frame: HTMLElement) => Number(frame.getAttribute('data-scale'));

describe('DiagramViewport (issue 3987)', () => {
  it('labels every toolbar button and the focusable surface', () => {
    const { surface } = renderViewport();
    for (const name of [/zoom in/i, /zoom out/i, /fit/i, /fullscreen/i]) {
      expect(screen.getByRole('button', { name })).toBeInTheDocument();
    }
    expect(surface).toHaveAttribute('tabindex', '0');
    expect(surface).toHaveAccessibleName('Request flow');
  });

  it('zooms in and out from the toolbar and shows the level', async () => {
    const user = userEvent.setup();
    const { frame } = renderViewport();
    await user.click(screen.getByRole('button', { name: /zoom in/i }));
    expect(scaleOf(frame)).toBeCloseTo(1.2);
    expect(screen.getByTestId('diagram-zoom-level')).toHaveTextContent('120%');
    await user.click(screen.getByRole('button', { name: /zoom out/i }));
    await user.click(screen.getByRole('button', { name: /zoom out/i }));
    expect(scaleOf(frame)).toBeCloseTo(1 / 1.2);
  });

  it('takes + - 0 and the arrows while focused', async () => {
    const user = userEvent.setup();
    const { frame, surface } = renderViewport();
    surface.focus();
    await user.keyboard('+');
    expect(scaleOf(frame)).toBeCloseTo(1.2);
    await user.keyboard('{ArrowLeft}');
    const content = within(surface).getByTestId('diagram-content');
    expect(content.style.transform).toContain('translate(');
    await user.keyboard('0');
    // Not laid out in jsdom: fit falls back to the identity view.
    expect(scaleOf(frame)).toBe(1);
    await user.keyboard('-');
    expect(scaleOf(frame)).toBeCloseTo(1 / 1.2);
  });

  it('zooms on Ctrl/⌘ + wheel and lets a plain wheel scroll the page', () => {
    const { frame, surface } = renderViewport();
    const plain = new WheelEvent('wheel', { deltaY: -100, bubbles: true, cancelable: true });
    surface.dispatchEvent(plain);
    expect(plain.defaultPrevented).toBe(false);
    expect(scaleOf(frame)).toBe(1);

    const withCtrl = new WheelEvent('wheel', { deltaY: -100, ctrlKey: true, bubbles: true, cancelable: true });
    fireEvent(surface, withCtrl);
    expect(withCtrl.defaultPrevented).toBe(true);
    return waitFor(() => {
      expect(scaleOf(frame)).toBeCloseTo(1.2);
    });
  });

  it('pans by dragging once zoomed in, not before', async () => {
    const user = userEvent.setup();
    const { frame, surface } = renderViewport();
    const content = within(surface).getByTestId('diagram-content');
    fireEvent.pointerDown(surface, { button: 0, pointerId: 1, clientX: 10, clientY: 10 });
    fireEvent.pointerMove(surface, { pointerId: 1, clientX: 60, clientY: 30 });
    expect(content.style.transform).toContain('translate(0px, 0px)');

    await user.click(screen.getByRole('button', { name: /zoom in/i }));
    expect(scaleOf(frame)).toBeGreaterThan(1);
    const before = content.style.transform;
    fireEvent.pointerDown(surface, { button: 0, pointerId: 2, clientX: 10, clientY: 10 });
    fireEvent.pointerMove(surface, { pointerId: 2, clientX: 60, clientY: 30 });
    fireEvent.pointerUp(surface, { pointerId: 2 });
    expect(content.style.transform).not.toBe(before);
    const after = content.style.transform;
    fireEvent.pointerMove(surface, { pointerId: 2, clientX: 200, clientY: 200 });
    expect(content.style.transform).toBe(after);
  });

  it('opens fullscreen in a dialog with the same toolbar, by button or f, and closes on Esc', async () => {
    const user = userEvent.setup();
    const { surface } = renderViewport();
    await user.click(screen.getByRole('button', { name: /^fullscreen/i }));
    const dialog = await screen.findByTestId('diagram-viewport-fullscreen');
    expect(within(dialog).getByRole('button', { name: /zoom in/i })).toBeInTheDocument();
    expect(within(dialog).getByTestId('diagram-svg')).toBeInTheDocument();
    await user.keyboard('{Escape}');
    await waitFor(() => {
      expect(screen.queryByTestId('diagram-viewport-fullscreen')).not.toBeInTheDocument();
    });

    surface.focus();
    await user.keyboard('f');
    const again = await screen.findByTestId('diagram-viewport-fullscreen');
    await user.click(within(again).getByRole('button', { name: /exit fullscreen/i }));
    await waitFor(() => {
      expect(screen.queryByTestId('diagram-viewport-fullscreen')).not.toBeInTheDocument();
    });
  });

  it('fits the diagram to the window when it opens fullscreen, and leaves the page copy at 100%', async () => {
    // jsdom lays nothing out: the viewport is 400 x 200 and the diagram 800 x 400, so it fits at 50%.
    const sizes = { clientWidth: 400, clientHeight: 200, offsetWidth: 800, offsetHeight: 400 };
    const saved = Object.entries(sizes).map(([name]) => [name, Object.getOwnPropertyDescriptor(HTMLElement.prototype, name)] as const);
    for (const [name, value] of Object.entries(sizes)) {
      Object.defineProperty(HTMLElement.prototype, name, { configurable: true, get: () => value });
    }
    try {
      const user = userEvent.setup();
      const { frame } = renderViewport();
      await user.click(screen.getByRole('button', { name: /^fullscreen/i }));
      const dialog = await screen.findByTestId('diagram-viewport-fullscreen');
      await waitFor(() => {
        expect(scaleOf(dialog)).toBe(0.5);
      });
      expect(scaleOf(frame)).toBe(1);
    } finally {
      for (const [name, descriptor] of saved) {
        if (descriptor === undefined) Reflect.deleteProperty(HTMLElement.prototype, name);
        else Object.defineProperty(HTMLElement.prototype, name, descriptor);
      }
    }
  });

  it('fits again when the viewport changes size, not only the diagram', async () => {
    const watched: Element[] = [];
    // Every observer is told, as a browser does: the dialog around the diagram watches its own content too.
    const callbacks: Array<() => void> = [];
    vi.stubGlobal(
      'ResizeObserver',
      class {
        constructor(callback: () => void) {
          callbacks.push(callback);
        }
        observe(element: Element): void {
          watched.push(element);
        }
        disconnect(): void {}
        unobserve(): void {}
      },
    );
    let viewportWidth = 400;
    const sizes: Record<string, () => number> = {
      clientWidth: () => viewportWidth,
      clientHeight: () => viewportWidth / 2,
      offsetWidth: () => 800,
      offsetHeight: () => 400,
    };
    const saved = Object.keys(sizes).map((name) => [name, Object.getOwnPropertyDescriptor(HTMLElement.prototype, name)] as const);
    for (const [name, value] of Object.entries(sizes)) {
      Object.defineProperty(HTMLElement.prototype, name, { configurable: true, get: value });
    }
    try {
      const user = userEvent.setup();
      renderViewport();
      await user.click(screen.getByRole('button', { name: /^fullscreen/i }));
      const dialog = await screen.findByTestId('diagram-viewport-fullscreen');
      await waitFor(() => {
        expect(scaleOf(dialog)).toBe(0.5);
      });
      expect(watched.length).toBeGreaterThanOrEqual(2);
      viewportWidth = 800; // the viewport grows to the size of the diagram
      act(() => {
        for (const callback of callbacks) callback();
      });
      await waitFor(() => {
        expect(scaleOf(dialog)).toBe(1);
      });
    } finally {
      vi.unstubAllGlobals();
      for (const [name, descriptor] of saved) {
        if (descriptor === undefined) Reflect.deleteProperty(HTMLElement.prototype, name);
        else Object.defineProperty(HTMLElement.prototype, name, descriptor);
      }
    }
  });
});
