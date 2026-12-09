/**
 * The words of Settings › Privacy and the first-run notice (ADR-0058 §12,
 * E9.6): where error reports go, what a report holds, what it never holds,
 * and that the desktop's device signals are not reports. Kept short and in
 * the catalogue; one place, so the control and the notice say the same.
 */
import type { EffectiveTelemetryLevel, TelemetryHiddenReason } from '@elitea/client-core/telemetry';

import { t } from '@/shared/i18n';

/**
 * Where reports go. The organization's own server, unless the brand owner
 * configured a destination of its own (ADR-0052 build-time configuration):
 * no brand pack carries one yet, and `brandDestination` is the one slot it
 * will be read into.
 */
export function reportDestination(brandDestination?: string): string {
  if (brandDestination !== undefined && brandDestination !== '') {
    return t('features.clientTelemetry.destinationBrand', 'Error reports go to {{destination}}.', { destination: brandDestination });
  }
  return t('features.clientTelemetry.destination', 'Error reports go to your organization’s server, and nowhere else.');
}

/** What one report holds. */
export function sentItems(): readonly string[] {
  return [
    t('features.clientTelemetry.sent.errorClass', 'The kind of error'),
    t('features.clientTelemetry.sent.message', 'Its message, with addresses, tokens and personal folder names removed'),
    t('features.clientTelemetry.sent.version', 'The app version and the platform'),
    t('features.clientTelemetry.sent.route', 'The kind of page that was open, without its query or ids'),
    t('features.clientTelemetry.sent.reference', 'A support reference'),
    t('features.clientTelemetry.sent.breadcrumbs', 'A short list of the steps before the error'),
  ];
}

/** What a report never holds. */
export function neverSentItems(): readonly string[] {
  return [
    t('features.clientTelemetry.never.content', 'Conversation content'),
    t('features.clientTelemetry.never.paths', 'File paths inside your home folder'),
    t('features.clientTelemetry.never.screenshots', 'Screenshots'),
  ];
}

/** Device signals are security records, not reports (ADR-0058 decision 12). */
export function deviceSignalsNote(): string {
  return t(
    'features.clientTelemetry.deviceSignals',
    'This choice is about error reports only. When the desktop app refuses a tool your organization governs, it records that as a security event under your organization’s policy, whatever you choose here.',
  );
}

/** Why the control is not shown. */
export function hiddenReasonText(reason: TelemetryHiddenReason): string {
  if (reason === 'required') {
    return t('features.clientTelemetry.hidden.required', 'Your organization requires error reports, so this setting is decided by your organization.');
  }
  if (reason === 'forbidden') {
    return t('features.clientTelemetry.hidden.forbidden', 'Your organization has turned error reports off. Nothing is sent.');
  }
  return t('features.clientTelemetry.hidden.managed', 'This setting is managed on this device by your organization.');
}

/** A level as the control names it. */
export function levelLabel(level: EffectiveTelemetryLevel): string {
  if (level === 'errors') return t('features.clientTelemetry.level.errors', 'Errors');
  if (level === 'errors_and_performance') return t('features.clientTelemetry.level.errorsAndPerformance', 'Errors and performance');
  return t('features.clientTelemetry.level.off', 'Off');
}

/** The current state in one sentence (the first-run notice). */
export function currentLevelText(level: EffectiveTelemetryLevel): string {
  return level === 'off'
    ? t('features.clientTelemetry.state.off', 'Error reports are off. Nothing is sent until you turn them on in Settings › Privacy.')
    : t('features.clientTelemetry.state.on', 'Error reports are on. You can turn them off in Settings › Privacy.');
}
