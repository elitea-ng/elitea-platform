import { screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { remToPx, renderWithTheme } from '../lib/testTheme';
import { Card, type CardProps, type CardSize } from '.';

/** Read emitted rules because jsdom does not apply hover or reduced-motion media queries. */
function rulesFor(element: Element) {
  const rules: { selector: string; style: CSSStyleDeclaration; media: string }[] = [];
  const visit = (list: CSSRuleList, media = '') => {
    for (const rule of Array.from(list)) {
      if (
        rule instanceof CSSStyleRule &&
        Array.from(element.classList).some((name) => rule.selectorText.startsWith(`.${name}`))
      ) {
        rules.push({ selector: rule.selectorText, style: rule.style, media });
      } else if (rule instanceof CSSMediaRule) {
        visit(rule.cssRules, rule.conditionText);
      }
    }
  };
  for (const sheet of Array.from(document.styleSheets)) visit(sheet.cssRules);
  return rules;
}

const step = (value: number) =>
  value === 0 ? '0px' : value === 1 ? 'var(--el-spacing)' : `calc(${value} * var(--el-spacing))`;

describe('Card', () => {
  it('renders the static surface without hover, a ring, a role, or a name', () => {
    renderWithTheme(
      <Card data-testid="card">
        <p>Content</p>
      </Card>,
    );
    const card = screen.getByTestId('card');
    const style = getComputedStyle(card);
    const surface = rulesFor(card).find(({ selector }) => !selector.includes(':'))?.style;
    expect(card.tagName).toBe('DIV');
    expect(card).not.toHaveAttribute('role');
    expect(card).not.toHaveAttribute('aria-label');
    expect(card).not.toHaveAttribute('aria-labelledby');
    expect(card).not.toHaveAttribute('tabindex');
    expect(card).not.toHaveAccessibleName();
    expect(style.background).toBe('var(--el-palette-background-card-default)');
    // jsdom misreads border and padding shorthands with CSS variables. Chromium checks their computed values in the stories.
    expect(surface?.getPropertyValue('border')).toBe('1px solid var(--el-palette-role-border)');
    expect(style.borderRadius).toBe('var(--el-shape-radiusLg)');
    expect(style.position).toBe('relative');
    expect(style.boxSizing).toBe('border-box');
    expect(style.display).toBe('flex');
    expect(style.flexDirection).toBe('column');
    expect(
      rulesFor(card)
        .find(({ selector }) => !selector.includes(':'))
        ?.style.getPropertyValue('padding'),
    ).toBe(step(2));
    expect(style.gap).toBe(step(1.5));
    expect(style.overflow).not.toBe('hidden');
    expect(style.cursor).not.toBe('pointer');
    expect(rulesFor(card).some(({ selector }) => /hover|focus-visible/.test(selector))).toBe(false);
  });

  it('renders interactive rest with the same fill and a hover border, shadow, and lift', () => {
    renderWithTheme(
      <Card interactive data-testid="card">
        Content
      </Card>,
    );
    const card = screen.getByTestId('card');
    const style = getComputedStyle(card);
    expect(style.background).toBe('var(--el-palette-background-card-default)');
    expect(
      rulesFor(card)
        .find(({ selector }) => !selector.includes(':'))
        ?.style.getPropertyValue('border'),
    ).toBe('1px solid var(--el-palette-role-border)');
    expect(style.transition).toBe(
      'border-color 200ms cubic-bezier(0.4, 0, 0.2, 1) 0ms,box-shadow 200ms cubic-bezier(0.4, 0, 0.2, 1) 0ms,transform 200ms cubic-bezier(0.4, 0, 0.2, 1) 0ms',
    );
    const hover = rulesFor(card).find(({ selector, media }) => selector.endsWith(':hover') && media === '');
    expect(hover?.style.getPropertyValue('border-color')).toBe('var(--el-palette-role-borderStrong)');
    expect(hover?.style.getPropertyValue('box-shadow')).toBe('var(--el-palette-background-card-hoverShadow)');
    expect(hover?.style.getPropertyValue('transform')).toBe('translateY(-1px)');
    expect(hover?.style.getPropertyValue('background')).toBe('');
    expect(rulesFor(card).some(({ selector }) => selector.includes(':focus-visible'))).toBe(false);
  });

  it('draws the focus ring on the card and removes only the target outline', () => {
    renderWithTheme(
      <Card interactive selected focusTarget="[data-card-open]" data-testid="card">
        <a href="#details" data-card-open>
          Open
        </a>
        <button type="button">Menu</button>
      </Card>,
    );
    const card = screen.getByTestId('card');
    const rules = rulesFor(card);
    const ring = rules.find(({ selector }) => selector.endsWith(':has(:is([data-card-open]):focus-visible)'));
    expect(ring?.style.getPropertyValue('outline')).toBe('0.125rem solid var(--el-palette-focus-ring)');
    expect(ring?.style.getPropertyValue('outline-offset')).toBe('0.125rem');
    const target = rules.find(({ selector }) => selector.endsWith(' :is([data-card-open]):focus-visible'));
    expect(target?.style.getPropertyValue('outline')).toBe('none');
    expect(rules.filter(({ selector }) => selector.includes('focus-visible'))).toHaveLength(2);
    expect(screen.getByRole('button', { name: 'Menu' })).not.toHaveAttribute('tabindex');
    expect(card).not.toHaveAttribute('aria-selected');
  });

  it('draws selected with the strong border role and an inset outline', () => {
    renderWithTheme(
      <Card interactive selected data-testid="card">
        <input type="checkbox" aria-label="Select card" defaultChecked />
      </Card>,
    );
    const card = screen.getByTestId('card');
    expect(
      rulesFor(card)
        .find(({ selector }) => !selector.includes(':'))
        ?.style.getPropertyValue('outline'),
    ).toBe('0.125rem solid var(--el-palette-role-borderStrong)');
    expect(getComputedStyle(card).outlineOffset).toBe('-2px');
    expect(screen.getByRole('checkbox', { name: 'Select card' })).toBeChecked();
    expect(card).not.toHaveAttribute('aria-selected');
  });

  it('dims disabled and emits no hover or transition', () => {
    renderWithTheme(
      <Card interactive disabled data-testid="card">
        <button type="button" disabled>
          Open
        </button>
      </Card>,
    );
    const card = screen.getByTestId('card');
    expect(getComputedStyle(card).opacity).toBe('0.5');
    expect(getComputedStyle(card).cursor).toBe('default');
    expect(getComputedStyle(card).transition).toBe('');
    expect(rulesFor(card).some(({ selector }) => selector.endsWith(':hover'))).toBe(false);
    expect(screen.getByRole('button', { name: 'Open' })).toBeDisabled();
    expect(card).not.toHaveAttribute('aria-disabled');
  });

  it('emits no focus ring and no target outline rule when disabled', () => {
    renderWithTheme(
      <Card interactive disabled focusTarget="[data-card-open]" data-testid="card">
        <button type="button" data-card-open disabled>
          Open
        </button>
      </Card>,
    );
    expect(rulesFor(screen.getByTestId('card')).some(({ selector }) => selector.includes('focus-visible'))).toBe(false);
  });

  it('reports a focusTarget that is not a valid selector, once, instead of dropping the ring silently', () => {
    const error = vi.spyOn(console, 'error').mockImplementation(() => undefined);
    try {
      const bad = '>> a';
      const { rerender } = renderWithTheme(
        <Card interactive focusTarget={bad} data-testid="card">
          Content
        </Card>,
      );
      rerender(
        <Card interactive focusTarget={bad} data-testid="card">
          Again
        </Card>,
      );
      expect(error).toHaveBeenCalledTimes(1);
      expect(String(error.mock.calls[0]?.[0])).toContain(`focusTarget "${bad}" is not a valid CSS selector`);
      error.mockClear();
      renderWithTheme(
        <Card interactive focusTarget="a, button" data-testid="ok">
          Content
        </Card>,
      );
      expect(error).not.toHaveBeenCalled();
    } finally {
      error.mockRestore();
    }
  });

  it('removes the transition and hover lift for reduced motion', () => {
    renderWithTheme(
      <Card interactive data-testid="card">
        Content
      </Card>,
    );
    const reduced = rulesFor(screen.getByTestId('card')).filter(
      ({ media }) => media === '(prefers-reduced-motion: reduce)',
    );
    expect(reduced.find(({ selector }) => !selector.endsWith(':hover'))?.style.getPropertyValue('transition')).toBe(
      'none',
    );
    expect(reduced.find(({ selector }) => selector.endsWith(':hover'))?.style.getPropertyValue('transform')).toBe(
      'none',
    );
  });

  it.each([0, 1.5, 2] as const)('pads its own content by %s spacing steps', (padding) => {
    renderWithTheme(
      <Card padding={padding} data-testid="card">
        Content
      </Card>,
    );
    expect(
      rulesFor(screen.getByTestId('card'))
        .find(({ selector }) => !selector.includes(':'))
        ?.style.getPropertyValue('padding'),
    ).toBe(step(padding));
  });

  it.each([0, 0.5, 1, 1.5, 2] as const)('spaces its own children by %s spacing steps', (gap) => {
    renderWithTheme(
      <Card gap={gap} data-testid="card">
        <span>Title</span>
        <span>Body</span>
      </Card>,
    );
    expect(getComputedStyle(screen.getByTestId('card')).gap).toBe(step(gap));
  });

  it.each(['12rem', '11rem', '100%', '18.75rem', '31.25rem', '14.25rem'] as const)(
    'passes the size %s to all size properties',
    (size) => {
      renderWithTheme(
        <Card size={{ width: size, maxWidth: size, height: size, minHeight: size }} data-testid="card">
          Content
        </Card>,
      );
      const style = getComputedStyle(screen.getByTestId('card'));
      for (const property of ['width', 'maxWidth', 'height', 'minHeight'] as const) {
        expect(style[property]).toBe(size === '100%' ? size : remToPx(size));
      }
    },
  );

  it.each(['div', 'article', 'section', 'li'] as const)('renders the requested %s element', (component) => {
    renderWithTheme(
      <Card {...({ component } as CardProps)} data-testid="card">
        <h3>Title</h3>
      </Card>,
    );
    expect(screen.getByTestId('card').tagName).toBe(component.toUpperCase());
    expect(screen.getByTestId('card')).not.toHaveAttribute('role');
    expect(screen.getByTestId('card')).not.toHaveAccessibleName();
  });

  it('keeps a selector list one condition and keeps focus-visible on each member', () => {
    renderWithTheme(
      <Card interactive focusTarget=" a, button " data-testid="card">
        Content
      </Card>,
    );
    const selectors = rulesFor(screen.getByTestId('card')).map(({ selector }) => selector);
    expect(selectors.some((selector) => selector.endsWith(':has(:is(a, button):focus-visible)'))).toBe(true);
    expect(selectors.some((selector) => selector.endsWith(' :is(a, button):focus-visible'))).toBe(true);
  });

  it('drops aria-labelledby on a plain div, which has no role to name', () => {
    const props = { 'aria-labelledby': 'card-title' } as unknown as CardProps;
    renderWithTheme(
      <Card {...props} data-testid="card">
        <h3 id="card-title">Resources</h3>
      </Card>,
    );
    expect(screen.getByTestId('card')).not.toHaveAttribute('aria-labelledby');
  });

  it('passes the caller title to a semantic article without naming another element', () => {
    renderWithTheme(
      <Card component="article" aria-labelledby="card-title">
        <h3 id="card-title">Resources</h3>
      </Card>,
    );
    expect(screen.getByRole('article', { name: 'Resources' })).toBeInTheDocument();
    expect(screen.getAllByRole('article')).toHaveLength(1);
  });

  it.each([undefined, '', '   ', null, false] as const)('omits a focus selector when it is %j', (focusTarget) => {
    renderWithTheme(
      <Card interactive focusTarget={focusTarget as unknown as string | undefined} data-testid="card">
        Content
      </Card>,
    );
    expect(rulesFor(screen.getByTestId('card')).some(({ selector }) => selector.includes('focus-visible'))).toBe(false);
  });

  it('uses the safe static form and default spacing when props are undefined at runtime', () => {
    const props = {
      interactive: undefined,
      selected: true,
      disabled: true,
      focusTarget: 'button',
      component: undefined,
    } as unknown as CardProps;
    renderWithTheme(
      <Card {...props} padding={undefined} gap={undefined} data-testid="card">
        Content
      </Card>,
    );
    const card = screen.getByTestId('card');
    const style = getComputedStyle(card);
    expect(card.tagName).toBe('DIV');
    expect(
      rulesFor(card)
        .find(({ selector }) => !selector.includes(':'))
        ?.style.getPropertyValue('padding'),
    ).toBe(step(2));
    expect(style.gap).toBe(step(1.5));
    expect(style.opacity).not.toBe('0.5');
    const base = rulesFor(card).find(({ selector }) => !selector.includes(':'));
    expect(base?.style.getPropertyValue('outline')).toBe('');
    expect(base?.style.getPropertyValue('outline-offset')).toBe('');
    expect(rulesFor(card).some(({ selector }) => /hover|focus-visible/.test(selector))).toBe(false);
    expect(rulesFor(card).some(({ style: rule }) => rule.cssText.includes('NaN'))).toBe(false);
  });

  it.each([null, false, ''])('renders no empty child wrapper for %j', (children) => {
    renderWithTheme(<Card data-testid="card">{children}</Card>);
    expect(screen.getByTestId('card')).toBeEmptyDOMElement();
  });

  it('limits the API and refuses interactive props on static cards', () => {
    // @ts-expect-error A static card has no focus target.
    const focus = <Card focusTarget="a">Content</Card>;
    const selected = (
      // @ts-expect-error A static card has no selection style.
      <Card interactive={false} selected>
        Content
      </Card>
    );
    // @ts-expect-error A static card has no disabled style.
    const disabled = <Card disabled>Content</Card>;
    // @ts-expect-error The card owns its styles.
    const sx = <Card sx={{ padding: 3 }}>Content</Card>;
    // @ts-expect-error The card owns its styles.
    const className = <Card className="surface">Content</Card>;
    // @ts-expect-error The control inside handles the action.
    const onClick = <Card onClick={() => {}}>Content</Card>;
    // @ts-expect-error Sizes use rem or 100%.
    const size: CardSize = '300px';
    // @ts-expect-error A plain div has no role to name.
    const named = <Card aria-labelledby="title">Content</Card>;
    expect([focus, selected, disabled, sx, className, onClick, size, named]).toHaveLength(8);
  });
});
