/**
 * The Secrets settings page as the `/settings/secrets` route renders it: it
 * owns the client-side search filter, seeded with `?name=` (the MCP
 * secure-entry link, #3798). The route keys it on the link's params, so a
 * second link followed while the page is open remounts it and the filter, the
 * opened row and the project check follow the new link.
 */
import { useState } from 'react';

import { SecretsContent } from './Secrets';

interface SecretsLinkViewProps {
  shouldCreate: boolean;
  name: string;
  linkProjectId: string;
}

export function SecretsLinkView({ shouldCreate, name, linkProjectId }: SecretsLinkViewProps) {
  const [search, setSearch] = useState(name);

  return (
    <SecretsContent
      shouldCreate={shouldCreate}
      createName={name}
      linkProjectId={linkProjectId}
      search={search}
      onSearchChange={setSearch}
    />
  );
}
