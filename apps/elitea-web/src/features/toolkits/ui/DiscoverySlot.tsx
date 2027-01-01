import type { ReactNode } from 'react';

/** Renders what the page supplied for the toolkit's Auto-discovery switch, or nothing. */
export function DiscoverySlot({ render }: { readonly render: (() => ReactNode) | undefined }): ReactNode {
  return render === undefined ? null : render();
}
