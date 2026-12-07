/**
 * Uncaught errors and unhandled promise rejections go to the reporter too
 * (issue 2460): a render error is caught by the boundaries, everything else
 * reaches `window`. Returns an uninstall (tests).
 */
import { reportClientError } from './runtime';

export function installGlobalErrorReporting(target: Window = window): () => void {
  const onError = (event: ErrorEvent): void => {
    reportClientError(event.error ?? event.message, { source: 'window' });
  };
  const onRejection = (event: PromiseRejectionEvent): void => {
    reportClientError(event.reason, { source: 'rejection' });
  };
  target.addEventListener('error', onError);
  target.addEventListener('unhandledrejection', onRejection);
  return () => {
    target.removeEventListener('error', onError);
    target.removeEventListener('unhandledrejection', onRejection);
  };
}
