/** What the roles tests of the settings screens share: a render with a query client, and the reading of a rule by its nearest element. */
import type { ReactElement } from 'react';

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import type { RenderResult } from '@testing-library/react';
import { expect } from 'vitest';

import { renderWithTheme, spacingStep } from '@/shared/ui/lib/testTheme';
import { rulesOf } from '@/test/rulesOf';

export const PROJECT = '00000007-0000-4000-8001-000000000000';

const ROLES = {
  bg: 'var(--el-palette-role-bg)',
  border: 'var(--el-palette-role-border)',
  danger: 'var(--el-palette-role-danger)',
  text: 'var(--el-palette-role-text)',
  textMuted: 'var(--el-palette-role-textMuted)',
};

/** Written in full above: the brand-pack gate reads the sources, and a name put together from parts is unknown to it. */
export const role = (name: keyof typeof ROLES): string => ROLES[name];

export function renderSettings(ui: ReactElement): RenderResult {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  return renderWithTheme(<QueryClientProvider client={queryClient}>{ui}</QueryClientProvider>);
}

const SIDES = ['top', 'right', 'bottom', 'left'];

/**
 * The value a rule of the element states for the property. Read from the rule: jsdom does not give the sides of a `calc()`
 * padding. Four sides with a zero among them come back as one `padding`, so a side is also looked for there.
 */
function stated(element: Element, property: string): string | undefined {
  // A rule for «this element after another one» (the content of a dialog under its title) is not the element's own.
  const css = rulesOf(element).replace(/[^{}]*\+[^{}]*\{[^}]*\}/g, '');
  const last = (name: string): string | undefined => [...css.matchAll(new RegExp(`(?<![-\\w])${name}: ([^;]+);`, 'g'))].at(-1)?.[1];
  const side = SIDES.indexOf(/^padding-(\w+)$/.exec(property)?.[1] ?? '');
  const values = side < 0 ? undefined : last('padding')?.match(/calc\(.*?\)\)|var\(.*?\)|\S+/g);
  return last(property) ?? values?.[side] ?? values?.[side % 2] ?? values?.[0];
}

/** `paddingX` and `paddingY` are the two sides of an axis, as `px` and `py` of the theme. */
function longhands(wanted: Record<string, number | string>): Record<string, string> {
  const entries = Object.entries(wanted).flatMap(([key, value]) => {
    const text = typeof value === 'number' ? spacingStep(value) : value;
    if (key === 'paddingX') return [['padding-left', text], ['padding-right', text]];
    if (key === 'paddingY') return [['padding-top', text], ['padding-bottom', text]];
    return [[key.replace(/[A-Z]/g, (letter) => `-${letter.toLowerCase()}`), text]];
  });
  return Object.fromEntries(entries) as Record<string, string>;
}

/**
 * The nearest element, from `start` up, that states ALL the named properties has these values. A number is a step of the
 * spacing scale. The element is chosen by the names only, so a wrong value fails here and is not looked for further up.
 */
export function expectBox(start: Element | null | undefined, wanted: Record<string, number | string>): Element {
  const rules = longhands(wanted);
  let box = start ?? null;
  while (box !== null && Object.keys(rules).some((property) => stated(box as Element, property) === undefined)) box = box.parentElement;
  expect(box, `no element states ${Object.keys(rules).join(', ')}`).not.toBeNull();
  const found = box as Element;
  expect(Object.fromEntries(Object.keys(rules).map((property) => [property, stated(found, property)]))).toEqual(rules);
  return found;
}
