import { useEffect } from 'react';

import { buttonBaseClasses } from '@mui/material/ButtonBase';
import { inputBaseClasses } from '@mui/material/InputBase';
import { sliderClasses } from '@mui/material/Slider';

/**
 * Hover, keyboard focus and press, drawn without a pointer or a keyboard.
 *
 * Each CSS rule of the document with `:hover`, `:active` or a focus selector
 * is copied once, and that part of the selector becomes an attribute. A state
 * grid (`Page.tsx`) sets the attribute on the one element that a pointer or
 * the Tab key reaches in a cell. No other story has these attributes, so the
 * copies change nothing outside the foundation pages.
 *
 * A cell holds in `data-drawn-target` the selector of its element when that is
 * not the first control. Rules inside `@media` are not copied: `@media (hover: none)` would
 * remove the hover look.
 */
const HOVER = 'data-drawn-hover';
const ACTIVE = 'data-drawn-active';
const FOCUS = 'data-drawn-focus';
const FOCUS_VISIBLE = 'data-drawn-focus-visible';
const FOCUS_WITHIN = 'data-drawn-focus-within';
/** On a cell: the selector of the element that the states are drawn on. */
export const TARGET = 'data-drawn-target';

const FOCUS_SELECTOR = new RegExp(
  `:focus-visible|\\.${buttonBaseClasses.focusVisible}|:focus-within|:focus(?![-\\w])`,
  'g',
);
const FOCUS_ATTRIBUTE: Readonly<Record<string, string>> = {
  ':focus-visible': FOCUS,
  ':focus': FOCUS,
  ':focus-within': FOCUS_WITHIN,
  [`.${buttonBaseClasses.focusVisible}`]: FOCUS_VISIBLE,
};

/** Each state with the attribute that stands for it. */
export const STATES: readonly (readonly [RegExp, (match: string) => string])[] = [
  [FOCUS_SELECTOR, (match) => FOCUS_ATTRIBUTE[match] ?? FOCUS],
  [/:hover/g, () => HOVER],
  [/:active/g, () => ACTIVE],
];

const BUTTON_BASE = `.${buttonBaseClasses.root}`;
const INPUT_BASE = `.${inputBaseClasses.root}`;
const CONTROL = `${BUTTON_BASE}, a[href], button, input:not([type=hidden]), textarea, [role=tab], [role=slider], [role=combobox], [role=button]`;
const TEXT_INPUT =
  'textarea:not([aria-hidden]), input:not([type]):not([aria-hidden]), input[type=text]:not([aria-hidden]), input[type=search]';
const DISABLED = `.${buttonBaseClasses.disabled}, :disabled, [aria-disabled=true]`;

/** Splits a selector list at its top-level commas: `a:hover:not(.x, .y)` is one selector. */
export function splitSelectors(list: string): string[] {
  const parts: string[] = [];
  let depth = 0;
  let start = 0;
  for (let i = 0; i < list.length; i++) {
    const char = list.charAt(i);
    if (char === '(' || char === '[') depth++;
    else if (char === ')' || char === ']') depth--;
    else if (char === ',' && depth === 0) {
      parts.push(list.slice(start, i).trim());
      start = i + 1;
    }
  }
  parts.push(list.slice(start).trim());
  return parts;
}

/** The selectors of the rule with a state in them, the state replaced by its attribute. */
export function drawnSelector(selectorText: string, state: RegExp, attributeOf: (match: string) => string): string {
  return splitSelectors(selectorText)
    .filter((selector) => selector.search(state) >= 0)
    .map((selector) => selector.replace(state, (match) => `[${attributeOf(match)}]`))
    .join(', ');
}

/**
 * Puts the copy directly after its original. An attribute weighs as much as a
 * pseudo-class or a class, so the cascade is the one a real state meets.
 */
function insertCopy(sheet: CSSStyleSheet, index: number, rule: CSSStyleRule, selector: string): void {
  if (selector === '') return;
  try {
    sheet.insertRule(`${selector} { ${rule.style.cssText} }`, index + 1);
  } catch {
    // The browser refuses a selector that has no meaning with an attribute, for example on a pseudo-element.
  }
}

const copied = new WeakSet<CSSRule>();

/** Each sheet is read from its last rule up, so a copy put after a rule never moves a rule still to be read. */
function copyStateRules(): void {
  for (const sheet of Array.from(document.styleSheets)) {
    const rules = readRules(sheet);
    for (let index = rules.length - 1; index >= 0; index--) {
      const rule = rules[index];
      if (!(rule instanceof CSSStyleRule) || copied.has(rule)) continue;
      copied.add(rule);
      for (const [state, attributeOf] of STATES) {
        insertCopy(sheet, index, rule, drawnSelector(rule.selectorText, state, attributeOf));
      }
    }
  }
}

/** The rules of a sheet; none for a sheet of another origin, which the browser does not let a page read. */
function readRules(sheet: CSSStyleSheet): CSSRule[] {
  try {
    return Array.from(sheet.cssRules);
  } catch {
    return [];
  }
}

/** Keeps the copies up to date while the page is shown: emotion adds a rule when a component first renders. */
export function usePseudoStates(): void {
  useEffect(() => {
    let frame = 0;
    const schedule = () => {
      cancelAnimationFrame(frame);
      frame = requestAnimationFrame(copyStateRules);
    };
    const observer = new MutationObserver(schedule);
    observer.observe(document.head, { childList: true, subtree: true, characterData: true });
    schedule();
    return () => {
      observer.disconnect();
      cancelAnimationFrame(frame);
    };
  }, []);
}

/** The element the cell names; none when it names no element, or when the element is not drawn yet. */
function namedTarget(cell: Element): Element | null {
  const selector = cell.getAttribute(TARGET);
  return selector === null ? null : cell.querySelector(selector);
}

/** The element a pointer is on in a cell: the named one, the input of a field, the first control, or the first child. */
function pointerTarget(cell: Element): Element | null {
  // A field is hovered on its input, also when its action buttons come first in the page.
  return namedTarget(cell) ?? cell.querySelector(INPUT_BASE) ?? cell.querySelector(CONTROL) ?? cell.firstElementChild;
}

/** Sets the attribute on the element and on each element around it, up to the cell. */
function markUpTo(cell: Element, target: Element, attribute: string): void {
  cell.querySelectorAll(`[${attribute}]`).forEach((element) => element.removeAttribute(attribute));
  for (
    let element: Element | null = target;
    element && element !== cell.parentElement;
    element = element.parentElement
  ) {
    element.setAttribute(attribute, '');
  }
}

function markPointer(cell: Element, attribute: string): void {
  const target = pointerTarget(cell);
  // MUI takes the pointer away from a disabled control, so its cell shows it as it is.
  if (target?.matches(DISABLED)) return;
  if (target && !target.hasAttribute(attribute)) markUpTo(cell, target, attribute);
}

function markFocus(cell: Element): void {
  // A field is focused on its text input, also when its action buttons come first in the page.
  const first = namedTarget(cell) ?? cell.querySelector(TEXT_INPUT) ?? cell.querySelector(CONTROL);
  // A disabled control takes no keyboard focus, so its cell shows it as it is.
  if (!first || first.matches(DISABLED)) return;
  // The browser focuses the hidden input of a switch, checkbox, radio or slider; MUI marks the visible part around it.
  const focused = (first.matches(BUTTON_BASE) ? first.querySelector('input:not([type=hidden])') : null) ?? first;
  if (focused.hasAttribute(FOCUS)) return;
  cell.querySelectorAll(`[${FOCUS}]`).forEach((element) => element.removeAttribute(FOCUS));
  cell.querySelectorAll(`[${FOCUS_VISIBLE}]`).forEach((element) => element.removeAttribute(FOCUS_VISIBLE));
  focused.setAttribute(FOCUS, '');
  (first.closest(`.${sliderClasses.thumb}`) ?? first).setAttribute(FOCUS_VISIBLE, '');
  markUpTo(cell, focused, FOCUS_WITHIN);
}

/** Time for a part that renders after the grid (a drawer, a menu) to name its element. */
const LATE_RENDER_MS = 300;

/** A `ref` for a cell of a state grid: marks the element of the cell, and again after a late render. */
function markCell(mark: (cell: Element) => void) {
  return (cell: HTMLElement | null) => {
    if (!cell) return undefined;
    mark(cell);
    const timer = setTimeout(() => mark(cell), LATE_RENDER_MS);
    return () => clearTimeout(timer);
  };
}

export const markHover = markCell((cell) => markPointer(cell, HOVER));
export const markPressed = markCell((cell) => markPointer(cell, ACTIVE));
export const markKeyboardFocus = markCell(markFocus);
