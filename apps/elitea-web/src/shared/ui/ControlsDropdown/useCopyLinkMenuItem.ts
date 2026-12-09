import { useCallback, useEffect, useRef, useState } from 'react';

import { t } from '@/shared/i18n';
import { handleCopy } from '@/shared/lib/clipboard';
import { currentPageProjectLink } from '@/shared/lib/projectLink';

import type { ControlsDropdownItem } from './ControlsDropdown';

const COPIED_LABEL_DURATION_MS = 2500;

/**
 * The kebab menu's Copy link row: copies the page the reader is on, in
 * project `projectId`, and reads "Copied!" for a moment after.
 *
 * Written for the toolkit page (parity-review finding R3: the baseline's
 * `ToolkitsControls.jsx` builds it with `useCopyLinkMenu`) and lifted here
 * unchanged when the skill page needed the same row (issue 3399), so the two
 * pages cannot drift into two copies of one action.
 *
 * The link names the selected project (#2148): the page's own URL alone opens
 * in whatever project the reader has selected, not the one it was copied from.
 * `{origin}{basename}/{projectId}{path}` goes through the project switcher
 * route, which selects that project before the page opens.
 */
export function useCopyLinkMenuItem(projectId?: string): ControlsDropdownItem[] {
  const [copied, setCopied] = useState(false);
  const timeoutRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);

  useEffect(() => () => clearTimeout(timeoutRef.current), []);

  const onClick = useCallback(() => {
    void handleCopy(currentPageProjectLink(projectId));
    setCopied(true);
    clearTimeout(timeoutRef.current);
    timeoutRef.current = setTimeout(() => setCopied(false), COPIED_LABEL_DURATION_MS);
  }, [projectId]);

  const label = copied
    ? t('pages.toolkits.editToolkit.copyLinkCopied', 'Copied!')
    : t('pages.toolkits.editToolkit.copyLink', 'Copy link');
  return [{ key: 'copy-link', label, onClick }];
}
