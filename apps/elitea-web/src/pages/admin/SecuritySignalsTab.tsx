/**
 * Console › Security signals › Signals (ADR-0058 decision 9, E5.4a, issue
 * 2406): the Signals tab of the item, at `/security/signals/list`. The
 * signal open in the drawer is the `signal` search parameter, so a reload
 * or a shared address reopens it and the filters stay while one opens.
 *
 * `/security/signals/<id>`, the link shape of a security notification
 * (`features/notifications/lib/securitySignal.ts`, the server's bell link and
 * the mobile app's), opens the same tab with that signal
 * (`AdminSecuritySignalRedirect`).
 */
import type { ReactNode } from 'react';

import { Navigate, useNavigate, useParams, useSearch } from '@tanstack/react-router';

import { NO_SECURITY_SIGNAL_FILTERS, type SecuritySignalFilters } from './api/securitySignalListApi';
import { SecuritySignalList } from './SecuritySignalList';

/** The Signals tab's route path inside the console. */
export const SIGNALS_TAB_PATH = '/security/signals/list';

/** A signal event id is a UUID; anything else opens nothing. */
const SIGNAL_ID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

/** The search parameter's signal id, or null when it is absent or not a signal id. */
export function selectedSignal(raw: unknown): string | null {
  return typeof raw === 'string' && SIGNAL_ID.test(raw) ? raw : null;
}

/** Where the tab goes with `signalId` open (or none). */
function signalLocation(signalId: string | null) {
  return { to: SIGNALS_TAB_PATH as never, search: (signalId === null ? {} : { signal: signalId }) as never };
}

/** The filter keys as query parameters of the tab's address (`f_<key>`), beside `signal`. */
const FILTER_KEYS = Object.keys(NO_SECURITY_SIGNAL_FILTERS) as (keyof SecuritySignalFilters)[];

/** The filters an address carries; a key it does not carry is empty. */
export function filtersFromSearch(search: string): SecuritySignalFilters {
  const params = new URLSearchParams(search);
  const read = (key: keyof SecuritySignalFilters): string => (params.get(`f_${key}`) ?? '').slice(0, 128);
  return Object.fromEntries(FILTER_KEYS.map((key) => [key, read(key)])) as unknown as SecuritySignalFilters;
}

/**
 * Mirrors the filters into the address without navigating (`replaceState`),
 * so Back from a page the drawer links to, or a reload, restores them. Every
 * other parameter is kept.
 */
function writeFilters(filters: SecuritySignalFilters): void {
  const params = new URLSearchParams(window.location.search);
  for (const key of FILTER_KEYS) {
    if (filters[key] === '') params.delete(`f_${key}`);
    else params.set(`f_${key}`, filters[key]);
  }
  const query = params.toString();
  window.history.replaceState(window.history.state, '', `${window.location.pathname}${query ? `?${query}` : ''}`);
}

export function AdminSecuritySignalsTab(): ReactNode {
  const search: { readonly signal?: unknown } = useSearch({ strict: false });
  const navigate = useNavigate();
  return (
    <SecuritySignalList
      selectedId={selectedSignal(search.signal)}
      initialFilters={filtersFromSearch(window.location.search)}
      onFiltersChange={writeFilters}
      onSelect={(signalId) => void navigate({ ...signalLocation(null), search: withSignal(window.location.search, signalId) as never })}
    />
  );
}

/**
 * The tab's search with `signalId` open (or none), keeping the filters of the
 * live address: `writeFilters` changes it without the router, so the router's
 * own copy of the search may not hold them yet.
 */
export function withSignal(search: string, signalId: string | null): Record<string, string> {
  const params = new URLSearchParams(search);
  const kept = Object.fromEntries(FILTER_KEYS.flatMap((key) => {
    const value = params.get(`f_${key}`);
    return value === null || value === '' ? [] : [[`f_${key}`, value]];
  }));
  return signalId === null ? kept : { ...kept, signal: signalId };
}

/** `/security/signals/<id>`: the Signals tab with that signal open, replacing the history entry. */
export function AdminSecuritySignalRedirect(): ReactNode {
  const params: { readonly signalId?: string } = useParams({ strict: false });
  return <Navigate {...signalLocation(selectedSignal(params.signalId))} replace />;
}
