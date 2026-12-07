/**
 * Uncaught errors and unhandled promise rejections go to the reporter too
 * (issue 2460): a render error is caught by the boundaries, everything else
 * reaches `window`. Returns an uninstall (tests).
 *
 * Routine browser noise is not an error of the app and would spend the
 * per-minute and per-page-load budget before a real one: a cancelled request
 * or stream (`AbortError`), the ResizeObserver loop notice, and a
 * cross-origin script's opaque "Script error.". Those are skipped.
 */
import { reportClientError } from './runtime';

const RESIZE_OBSERVER_LOOP = /^ResizeObserver loop (completed with undelivered notifications|limit exceeded)/;

/** Whether `value` (an error, a rejection reason or an event message) is routine noise. */
export function isRoutineNoise(value: unknown): boolean {
  if (value instanceof Error || (typeof DOMException !== 'undefined' && value instanceof DOMException)) {
    if (value.name === 'AbortError') return true;
    return RESIZE_OBSERVER_LOOP.test(value.message);
  }
  if (typeof value === 'string') return value === 'Script error.' || value === 'Script error' || RESIZE_OBSERVER_LOOP.test(value);
  return false;
}

export function installGlobalErrorReporting(target: Window = window): () => void {
  const onError = (event: ErrorEvent): void => {
    const value: unknown = event.error ?? event.message;
    if (isRoutineNoise(value)) return;
    reportClientError(value, { source: 'window' });
  };
  const onRejection = (event: PromiseRejectionEvent): void => {
    const reason: unknown = event.reason;
    if (isRoutineNoise(reason)) return;
    reportClientError(reason, { source: 'rejection' });
  };
  target.addEventListener('error', onError);
  target.addEventListener('unhandledrejection', onRejection);
  return () => {
    target.removeEventListener('error', onError);
    target.removeEventListener('unhandledrejection', onRejection);
  };
}
