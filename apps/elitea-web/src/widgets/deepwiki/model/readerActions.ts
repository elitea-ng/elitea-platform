/**
 * What the reader may do beyond reading (issue 3994), handed down from the
 * workspace without threading props through every reader layer: open a
 * cited range in the code peek (L1), and write the open page again (L7).
 *
 * Each action is undefined where it is not offered: a toolkit with no
 * repository source has no peek; an older version, or a run already going,
 * has no regenerate.
 */
import { createContext, useContext } from 'react';

import type { WikiCitation } from '../lib/citationMarkup';

export interface ReaderActions {
  /** Open a file citation in the code peek. */
  readonly peek?: ((citation: WikiCitation) => void) | undefined;
  /** Write the page with this object key again, in the newest version. */
  readonly regenerate?: ((pageKey: string) => void) | undefined;
  /**
   * Why this wiki cannot regenerate one page (no stored plan, an artifact
   * folder): the control is shown disabled with it, rather than hidden.
   */
  readonly regenerateUnavailable?: string | undefined;
}

const NONE: ReaderActions = {};

export const ReaderActionsContext = createContext<ReaderActions>(NONE);

export function useReaderActions(): ReaderActions {
  return useContext(ReaderActionsContext);
}
