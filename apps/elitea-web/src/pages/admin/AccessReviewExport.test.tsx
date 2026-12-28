/**
 * The access review export control of the Access page (ADR-0059 R4.3, issue
 * 2549): it downloads the export for the chosen period, every set as JSON or
 * one set as CSV, saved as the server sent it, and says so when the server
 * refuses.
 */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { AccessReviewExport } from './AccessReviewExport';
import { renderAdminRoute } from './__tests__/testRouter';

/** The files saved: each anchor click with its filename and the blob's text. */
let saved: { name: string; blob: Blob | undefined }[] = [];
let lastBlob: Blob | undefined;

const EXPORT_PATH = '*/console/entitlements/access_review';

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  saved = [];
  lastBlob = undefined;
  vi.spyOn(URL, 'createObjectURL').mockImplementation((blob) => {
    lastBlob = blob as Blob;
    return 'blob:mock-url';
  });
  vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => undefined);
  vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (this: HTMLAnchorElement) {
    saved.push({ name: this.download, blob: lastBlob });
  });
});

afterEach(() => {
  resetGeneratedClient();
  vi.restoreAllMocks();
});

function setPeriod(from: string, to: string): void {
  fireEvent.change(screen.getByTestId('admin-access-review-from'), { target: { value: from } });
  fireEvent.change(screen.getByTestId('admin-access-review-to'), { target: { value: to } });
}

describe('AccessReviewExport', () => {
  it('downloads one set as CSV for the chosen period', async () => {
    let query: URLSearchParams | undefined;
    server.use(
      http.get(EXPORT_PATH, ({ request }) => {
        query = new URL(request.url).searchParams;
        return new HttpResponse('id,name\r\n42,usage-report\r\n', {
          headers: {
            'Content-Type': 'text/csv; charset=utf-8',
            'Content-Disposition': 'attachment; filename="access-review-tokens.csv"',
          },
        });
      }),
    );
    renderAdminRoute(<AccessReviewExport />);
    setPeriod('2026-01-01', '2026-01-31');
    fireEvent.change(screen.getByTestId('admin-access-review-choice'), { target: { value: 'tokens' } });
    await userEvent.setup().click(screen.getByTestId('admin-access-review-download'));

    await expect.poll(() => saved.length).toBe(1);
    expect(query?.get('format')).toBe('csv');
    expect(query?.get('sets')).toBe('tokens');
    expect(query?.get('from')).toBe('2026-01-01');
    // The last day is sent as it is: the server reads a date in `to` as included.
    expect(query?.get('to')).toBe('2026-01-31');
    expect(saved[0]?.name).toBe('access-review-tokens.csv');
  });

  it('downloads every set as JSON by default', async () => {
    let query: URLSearchParams | undefined;
    server.use(
      http.get(EXPORT_PATH, ({ request }) => {
        query = new URL(request.url).searchParams;
        // The bytes as the server streams them, with an int64 id past 2^53.
        return new HttpResponse('{"generated_at":"2026-02-01T08:00:00Z","tokens":[{"id":9007199254740993}]}', {
          headers: { 'Content-Type': 'application/json' },
        });
      }),
    );
    renderAdminRoute(<AccessReviewExport />);
    setPeriod('2026-03-01', '2026-03-31');
    await userEvent.setup().click(screen.getByTestId('admin-access-review-download'));

    await expect.poll(() => saved.length).toBe(1);
    expect(query?.get('format')).toBe('json');
    expect(query?.has('sets')).toBe(false);
    expect(query?.get('to')).toBe('2026-03-31');
    expect(saved[0]?.name).toBe('access-review.json');
    // Saved as received: never parsed and re-serialised.
    expect(await saved[0]?.blob?.text()).toBe('{"generated_at":"2026-02-01T08:00:00Z","tokens":[{"id":9007199254740993}]}');
  });

  it('refuses a period that ends before it starts', () => {
    renderAdminRoute(<AccessReviewExport />);
    setPeriod('2026-03-02', '2026-03-01');
    expect(screen.getByTestId('admin-access-review-download')).toBeDisabled();
  });

  it('says so when the server refuses', async () => {
    server.use(http.get(EXPORT_PATH, () => HttpResponse.json({ error: 'forbidden' }, { status: 403 })));
    renderAdminRoute(<AccessReviewExport />);
    await userEvent.setup().click(screen.getByTestId('admin-access-review-download'));
    expect(await screen.findByTestId('admin-access-review-error')).toBeInTheDocument();
    expect(saved).toHaveLength(0);
  });
});
