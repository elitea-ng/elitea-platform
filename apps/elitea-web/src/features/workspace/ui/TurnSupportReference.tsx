/**
 * The support details of a failed desktop turn (ADR-0058 E8.13b, issue 2450): the shared failure details the web chat
 * shows (`FailureReference`, E8.13a) with the platform's support reference of the call that failed, which the host
 * puts on its `error` event (`support_ref`), and Copy. A failure without one (a purely local failure, a cloud answer,
 * an older host) shows the error code, no reference line, and says that none is available.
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
        'No support reference is available for this failure. Give your administrator the error code, the execution ID when it is shown, and the time it happened.',
      )}
    />
  );
}
