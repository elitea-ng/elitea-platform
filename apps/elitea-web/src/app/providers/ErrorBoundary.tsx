import { Component, type ErrorInfo, type ReactNode } from 'react';

import { recentFailureIds, supportRefOf, traceIdOf } from '@/shared/api/supportRef';
import { t } from '@/shared/i18n';
import { handleCopy } from '@/shared/lib/clipboard';
import { reportClientError } from '@/shared/telemetry';

import { ErrorScreenSendReport } from './ErrorScreenSendReport';

export interface AppErrorBoundaryProps {
  children: ReactNode;
}

interface AppErrorBoundaryState {
  error: Error | null;
  /** Taken when the error is caught, so a later re-render keeps showing it. */
  supportRef?: string | undefined;
  /** The trace id beside the reference, when the failed request was traced (ADR-0058 E8.20). */
  traceId?: string | undefined;
}

/**
 * The app-wide render-error boundary (spec §3.2 "composition root ONLY";
 * §9.3 unit R2 task 4).
 *
 * A real React error boundary has to be a class component:
 * `getDerivedStateFromError`/`componentDidCatch` have no hook equivalent as
 * of React 19.2.8 (verified against the installed `react` package — no
 * `use*` export offers this; the React docs' own error-boundary reference
 * implementation is a class for the same reason). This is not a stopgap
 * pending a library; it is what "no placeholder logic" means for this task.
 *
 * Placement note (see `AppProviders.tsx` for the full nesting rationale):
 * this boundary sits OUTSIDE `BrandThemeProvider`/`I18nProvider`, so its
 * fallback markup deliberately does not depend on either — no `sx`, no
 * `theme.vars.*` read, NO custom inline styling at all (plain semantic HTML
 * only), the same posture `shared/config/ui/MissingEnvPage.tsx` already
 * takes for the config-gate case (that file, R-T9's own reference point, is
 * exactly this bare — see its header). This is also why the fallback carries
 * no `style` prop: R-T9 bans raw-px spacing everywhere, including here, and
 * a themed `theme.spacing(n)` is unavailable by design at this exact spot —
 * the browser's default block/heading/button spacing is what a
 * theme-independent fallback gets. Calling `t()` here is still correct even
 * though `I18nProvider` is mounted further down the tree: S8's `t()` reads
 * the configured i18next singleton directly (`shared/i18n/t.ts`) and works
 * with or without the React context provider being an ancestor.
 */
export class AppErrorBoundary extends Component<AppErrorBoundaryProps, AppErrorBoundaryState> {
  state: AppErrorBoundaryState = { error: null };

  static getDerivedStateFromError(error: Error): AppErrorBoundaryState {
    // The crash's own reference, else that of a request that failed just
    // before it: a render that throws on a failed response no longer holds
    // that response (ADR-0058 E8.13a). An older failure is not offered, so a
    // crash unrelated to any request never points at an unrelated one.
    const own = supportRefOf(error);
    if (own !== undefined) return { error, supportRef: own, traceId: traceIdOf(error) };
    const recent = recentFailureIds();
    return { error, supportRef: recent?.ref, traceId: recent?.traceId };
  }

  componentDidCatch(error: Error, errorInfo: ErrorInfo): void {
    console.error('[app/providers] AppErrorBoundary caught a render error', error, errorInfo);
    // The client error reporter (ADR-0058 E9.3): scrubbed, rate-limited, and
    // a no-op while the level is off or before a session configured it.
    reportClientError(error, { source: 'boundary', supportReference: this.state.supportRef });
  }

  private handleReload = (): void => {
    window.location.reload();
  };

  override render(): ReactNode {
    const { error, supportRef, traceId } = this.state;
    if (error !== null) {
      return (
        <main>
          <div role="alert">
            <h1>{t('app.errorBoundary.title', 'Something went wrong')}</h1>
            <p>
              {t(
                'app.errorBoundary.description',
                'An unexpected error occurred. Reloading the page usually fixes it.',
              )}
            </p>
          </div>
          {supportRef !== undefined && <SupportReferenceFallback supportRef={supportRef} traceId={traceId} />}
          <button type="button" onClick={this.handleReload}>
            {t('app.errorBoundary.reload', 'Reload')}
          </button>
          {/* Desktop only (ADR-0058 E9.4b): `MODE` is a build-time literal, so the web build drops it. */}
          {import.meta.env.MODE === 'desktop' && <ErrorScreenSendReport />}
        </main>
      );
    }
    return this.props.children;
  }
}

/** The reference, in the same plain markup as the rest of the fallback (no theme here). */
function SupportReferenceFallback({ supportRef, traceId }: { readonly supportRef: string; readonly traceId: string | undefined }): ReactNode {
  const copied = traceId === undefined ? supportRef : `${supportRef}\nTrace ID: ${traceId}`;
  return (
    <section data-testid="error-boundary-support-ref">
      <h2>{t('app.errorBoundary.supportDetails', 'Details for support')}</h2>
      <p>
        {t('app.errorBoundary.supportRef', 'Support reference: {{ref}}', { ref: supportRef })}
      </p>
      {traceId !== undefined && (
        <p data-testid="error-boundary-trace-id">{t('app.errorBoundary.traceId', 'Trace ID: {{id}}', { id: traceId })}</p>
      )}
      <p>{t('app.errorBoundary.supportHint', 'If this keeps happening, send this reference to your administrator.')}</p>
      <button type="button" onClick={() => { void handleCopy(copied); }}>
        {t('app.errorBoundary.copySupportRef', 'Copy reference')}
      </button>
    </section>
  );
}
