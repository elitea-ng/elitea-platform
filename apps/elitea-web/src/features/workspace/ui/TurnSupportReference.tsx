/**
 * The support details of a failed desktop turn (ADR-0058 E8.13b, issue 2450): the shared failure details the web chat
 * shows (`FailureReference`, E8.13a) with the platform's support reference of the call that failed, which the host
 * puts on its `error` event (`support_ref`), and Copy. A failure no platform answer named (a purely local one) shows
 * the error code, no reference line, and says why there is none.
 */
import { turnSupportRef } from '@/shared/desktop/turnError';
import { t } from '@/shared/i18n';
import { FailureReference } from '@/shared/ui/FailureReference';

import type { TurnErrorView } from '../model/failureEvents';

export function TurnSupportReference({ error }: { error: TurnErrorView }): React.JSX.Element {
  return (
    <FailureReference
      messageId=""
      code={error.code}
      supportRef={turnSupportRef(error)}
      executionId={error.execution_id}
      noSupportRefNote={t(
        'workspace.turnError.noSupportRef',
        'There is no support reference: no platform answer named this failure. Give your administrator the error code and the time it happened.',
      )}
    />
  );
}
