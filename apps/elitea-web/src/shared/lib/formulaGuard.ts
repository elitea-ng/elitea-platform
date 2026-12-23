/**
 * Text that a spreadsheet must not run as a formula.
 *
 * A cell that starts with `=`, `+`, `-`, `@`, a tab or a carriage return is a
 * formula to a spreadsheet that opens or re-saves the file. Names, titles and
 * the text a model wrote are not ours, so such a value gets an apostrophe in
 * front. Every export that carries them uses this one rule.
 */
const FORMULA_LEAD = /^[=+\-@\t\r]/;

export function guardFormula(value: string): string {
  return FORMULA_LEAD.test(value) ? `'${value}` : value;
}
