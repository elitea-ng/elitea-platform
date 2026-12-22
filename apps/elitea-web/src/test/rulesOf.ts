/** The CSS of every emitted rule whose selector names one of the element's classes. */
export function rulesOf(element: Element): string {
  // A whole class token: `.css-a` must not match `.css-ab`.
  const classes = Array.from(element.classList, (name) => new RegExp(`\\.${name}(?![\\w-])`));
  let css = '';
  for (const sheet of Array.from(document.styleSheets)) {
    for (const rule of Array.from(sheet.cssRules)) {
      const selector = 'selectorText' in rule ? (rule as CSSStyleRule).selectorText : '';
      if (classes.some((name) => name.test(selector))) css += (rule as CSSStyleRule).cssText;
    }
  }
  return css;
}
