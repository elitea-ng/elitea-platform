/**
 * Whether the first-run notice about error reports was shown on this device
 * (ADR-0058 E9.6): once, after the first sign-in. One stored flag; storage
 * that cannot be read counts as not shown, and one that cannot be written
 * shows the notice again next time rather than never.
 */
import { createStorage } from '@/shared/lib/storage';

const NOTICE_KEY = 'telemetry.noticeShown';

export function wasNoticeShown(): boolean {
  try {
    return createStorage('local').get(NOTICE_KEY) === '1';
  } catch {
    return false;
  }
}

export function markNoticeShown(): void {
  try {
    createStorage('local').set(NOTICE_KEY, '1');
  } catch {
    // Not stored: the notice is shown again after the next sign-in.
  }
}
