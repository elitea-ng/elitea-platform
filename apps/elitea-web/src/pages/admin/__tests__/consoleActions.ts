/**
 * Test helpers for the actions of the console capability document (ADR-0059
 * decision 6, R4.9, issue 2623): serve a document whose items open as the
 * test needs and whose `actions` are the ones the test names. The console
 * reads no permission list, so a test that wants a narrower control disabled
 * leaves its action out of the document.
 */
import { readFileSync } from 'node:fs';
import { join } from 'node:path';

import { HttpResponse, http } from 'msw';

import type { AdminConsoleDocument } from '@/shared/api/generated/model';
import { server } from '@/test/setup';

import type { AdminConsoleAction } from '../api/adminConsoleApi';

const GOLDEN = join(process.cwd(), '../../services/elitea-main/internal/api/v2/adminaccess/testdata/console');

/** The server's document for a built-in role (`<role>.golden.json`). */
export function consoleGolden(role: string): AdminConsoleDocument {
  return JSON.parse(readFileSync(join(GOLDEN, `${role}.golden.json`), 'utf8')) as AdminConsoleDocument;
}

/**
 * Serves `GET /console/capabilities` as `base` (the super_admin document unless
 * given), with exactly `actions`.
 */
export function serveConsoleActions(
  actions: readonly AdminConsoleAction[],
  base: AdminConsoleDocument = consoleGolden('super_admin'),
): void {
  server.use(http.get('*/console/capabilities', () => HttpResponse.json({ ...base, actions: [...actions] })));
}
