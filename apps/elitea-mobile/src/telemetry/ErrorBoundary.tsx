import type { ErrorBoundaryProps } from 'expo-router';
import { Component, useEffect, type ReactNode } from 'react';

import { StatusScreen } from '@/components/StatusScreen';
import { reportError } from '@/telemetry/appReporter';
import { SendReportControl } from '@/telemetry/SendReportControl';
import type { ErrorSource } from '@/telemetry/reporter';
import { Button } from '@/ui';

/**
 * Render error boundaries (ADR-0058 E9.5): a render crash reaches the
 * reporter (which sends it only at the level the policy and the person
 * allow), and the person gets a plain screen with "Try again" instead of a
 * blank app. No new design: the app's neutral status screen.
 *
 * - `TelemetryErrorBoundary`: the class boundary at the root layout.
 * - `RouteErrorBoundary`: the `ErrorBoundary` the root layout and the
 *   signed-in route group export, which expo-router renders for an error in
 *   one of their screens (the root one covers sign-in, connect and every
 *   other route outside the group).
 */

export const CRASH_TITLE = 'Something went wrong';
export const CRASH_BODY = 'This screen could not be shown. Try again; if it keeps happening, restart the app.';
export const CRASH_RETRY = 'Try again';

type Report = (error: unknown, source: ErrorSource) => Promise<void> | void;

export function CrashScreen({ onRetry }: { onRetry: () => void }) {
  return (
    <StatusScreen title={CRASH_TITLE} body={CRASH_BODY}>
      <Button testID="crash-retry" title={CRASH_RETRY} variant="tonal" onPress={onRetry} />
      {/* ADR-0058 E9.14: hand the kept report to the administrator, after seeing it. */}
      <SendReportControl layout="screen" />
    </StatusScreen>
  );
}

interface BoundaryProps {
  children: ReactNode;
  /** The reporter (tests); the app's by default. */
  report?: Report;
}

export class TelemetryErrorBoundary extends Component<BoundaryProps, { failed: boolean }> {
  state = { failed: false };

  static getDerivedStateFromError(): { failed: boolean } {
    return { failed: true };
  }

  componentDidCatch(error: unknown): void {
    void (this.props.report ?? reportError)(error, 'render');
  }

  private retry = () => this.setState({ failed: false });

  render(): ReactNode {
    return this.state.failed ? <CrashScreen onRetry={this.retry} /> : this.props.children;
  }
}

/** expo-router's route error boundary: reports the error once, then offers expo-router's retry. */
export function RouteErrorBoundary({ error, retry, report = reportError }: ErrorBoundaryProps & { report?: Report }) {
  useEffect(() => {
    void report(error, 'render');
  }, [error, report]);
  return <CrashScreen onRetry={() => void retry()} />;
}
