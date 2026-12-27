/**
 * The words of the console assistant's panel, one plain sentence for each
 * refusal the server gives (ADR-0064 section 4, issue 3831). Each is said from
 * the server's code (`assistantRefusal`), never from its text.
 */
import { t } from '@/shared/i18n';

import type { AssistantRefusal } from './assistantApi';

export function refusalSentence(refusal: AssistantRefusal): string {
  switch (refusal.kind) {
    case 'elevation_active':
      return t(
        'pages.admin.assistant.refusal.elevationActive',
        'The console assistant is not available while an elevation is running.',
      );
    case 'sealed_session':
      return t(
        'pages.admin.assistant.refusal.sealedSession',
        'The console assistant is not available in this session. It cannot be used in an emergency access session.',
      );
    case 'switched_off':
      return t('pages.admin.assistant.refusal.switchedOff', 'The console assistant is switched off.');
    case 'not_ready':
      return t(
        'pages.admin.assistant.refusal.notReady',
        'The console assistant is not ready yet. Try again in a moment.',
      );
    case 'panel_closed':
      return t('pages.admin.assistant.refusal.panelClosed', 'This panel is closed. Open it again to go on.');
    case 'turn_pending':
      return t('pages.admin.assistant.refusal.turnPending', 'The console assistant is still starting your last question. Wait a moment and ask again.');
    case 'not_allowed':
      return t('pages.admin.assistant.refusal.notAllowed', 'Your account may not use the console assistant.');
    case 'sign_in':
    case 'unknown':
      return t('pages.admin.assistant.refusal.unknown', 'The console assistant could not be reached. Try again.');
  }
}
