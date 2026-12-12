/** The composer's orchestrator-mode toggle: on for each conversation opened, none on the agents page. */
import { useCallback, useEffect, useState } from 'react';

export function useOrchestratorModeState(conversationUuid: string | undefined, isAgentsPage: boolean | undefined) {
  const [enabled, setEnabled] = useState(true);
  useEffect(() => {
    setEnabled(true);
  }, [conversationUuid]);
  const onToggle = useCallback(() => setEnabled((prev) => !prev), []);
  return isAgentsPage ? { enabled: undefined, binding: undefined } : { enabled, binding: { enabled, onToggle } };
}
