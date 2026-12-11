import { useEffect, useState } from 'react';

import { useSession } from '@/state/session';
import { getLocalReport, subscribeLocalReport } from '@/telemetry/localReport';

/** The text kept in the active workspace's local report slot, or null; follows every change. */
export function useLocalReport(): string | null {
  const workspaceId = useSession((s) => s.workspaceId);
  const [slot, setSlot] = useState<{ workspace: string | null; text: string | null }>({ workspace: null, text: null });
  useEffect(() => {
    let live = true;
    const read = () =>
      void getLocalReport().then((text) => {
        if (live) setSlot({ workspace: workspaceId, text });
      });
    read();
    const unsubscribe = subscribeLocalReport(read);
    return () => {
      live = false;
      unsubscribe();
    };
  }, [workspaceId]);
  return slot.workspace === workspaceId ? slot.text : null;
}
