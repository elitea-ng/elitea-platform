import { render, screen, waitFor } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { useScrollAccess } from './useScrollAccess';

function Area({ focusable = false, disabled = false }: { readonly focusable?: boolean; readonly disabled?: boolean }) {
  const access = useScrollAccess('Roles', true);
  return (
    <div ref={access.ref} data-testid="area" {...access.props}>
      {focusable || disabled ? (
        <button type="button" disabled={disabled}>
          go
        </button>
      ) : (
        <span>text</span>
      )}
    </div>
  );
}

function size(element: HTMLElement, scroll: number, client: number): void {
  Object.defineProperty(element, 'scrollHeight', { configurable: true, value: scroll });
  Object.defineProperty(element, 'clientHeight', { configurable: true, value: client });
}

describe('useScrollAccess', () => {
  it('gives a scrolling area with nothing focusable a tab stop and a name', async () => {
    const proto = HTMLElement.prototype;
    Object.defineProperty(proto, 'scrollHeight', { configurable: true, get: () => 500 });
    Object.defineProperty(proto, 'clientHeight', { configurable: true, get: () => 100 });
    render(<Area />);
    await waitFor(() => expect(screen.getByTestId('area')).toHaveAttribute('tabindex', '0'));
    expect(screen.getByRole('region', { name: 'Roles' })).toBe(screen.getByTestId('area'));
    Reflect.deleteProperty(proto, 'scrollHeight');
    Reflect.deleteProperty(proto, 'clientHeight');
  });

  it('adds no tab stop where the content does not scroll', () => {
    render(<Area />);
    size(screen.getByTestId('area'), 100, 100);
    expect(screen.getByTestId('area')).not.toHaveAttribute('tabindex');
  });

  it('adds no tab stop where the content is focusable itself', async () => {
    const proto = HTMLElement.prototype;
    Object.defineProperty(proto, 'scrollHeight', { configurable: true, get: () => 500 });
    Object.defineProperty(proto, 'clientHeight', { configurable: true, get: () => 100 });
    render(<Area focusable />);
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(screen.getByTestId('area')).not.toHaveAttribute('tabindex');
    Reflect.deleteProperty(proto, 'scrollHeight');
    Reflect.deleteProperty(proto, 'clientHeight');
  });

  it('counts a disabled control as nothing to reach, so the area gets its stop', async () => {
    const proto = HTMLElement.prototype;
    Object.defineProperty(proto, 'scrollHeight', { configurable: true, get: () => 500 });
    Object.defineProperty(proto, 'clientHeight', { configurable: true, get: () => 100 });
    render(<Area disabled />);
    await waitFor(() => expect(screen.getByTestId('area')).toHaveAttribute('tabindex', '0'));
    Reflect.deleteProperty(proto, 'scrollHeight');
    Reflect.deleteProperty(proto, 'clientHeight');
  });

  it('watches an area that mounts after the first render', async () => {
    const proto = HTMLElement.prototype;
    Object.defineProperty(proto, 'scrollHeight', { configurable: true, get: () => 500 });
    Object.defineProperty(proto, 'clientHeight', { configurable: true, get: () => 100 });
    function Late({ show }: { readonly show: boolean }) {
      const access = useScrollAccess('Late');
      return show ? <div ref={access.ref} data-testid="late" {...access.props} /> : <p>loading</p>;
    }
    const view = render(<Late show={false} />);
    view.rerender(<Late show />);
    await waitFor(() => expect(screen.getByTestId('late')).toHaveAttribute('aria-label', 'Late'));
    Reflect.deleteProperty(proto, 'scrollHeight');
    Reflect.deleteProperty(proto, 'clientHeight');
  });

  it('leaves the name out when it has none', async () => {
    const proto = HTMLElement.prototype;
    Object.defineProperty(proto, 'scrollHeight', { configurable: true, get: () => 500 });
    Object.defineProperty(proto, 'clientHeight', { configurable: true, get: () => 100 });
    function Nameless() {
      const access = useScrollAccess(undefined);
      return <div ref={access.ref} data-testid="nameless" {...access.props} />;
    }
    render(<Nameless />);
    await waitFor(() => expect(screen.getByTestId('nameless')).toHaveAttribute('tabindex', '0'));
    expect(screen.getByTestId('nameless')).not.toHaveAttribute('aria-label');
    Reflect.deleteProperty(proto, 'scrollHeight');
    Reflect.deleteProperty(proto, 'clientHeight');
  });
});
