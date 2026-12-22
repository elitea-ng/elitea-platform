import type { ReactNode } from 'react';

/**
 * `null`, `undefined`, `false` and `''` render nothing in React. A shared component skips the element it would wrap
 * such a prop in, so a conditional prop (`description={canEdit && <Hint />}`) leaves no empty box and no extra gap.
 */
export function isEmptyNode(node: ReactNode): boolean {
  return node === null || node === undefined || node === false || node === '';
}
