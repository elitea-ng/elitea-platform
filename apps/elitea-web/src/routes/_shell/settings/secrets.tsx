/**
 * ROUTE-058 `/settings/secrets` -> `Secrets` page.
 *
 * Two Phase-2 fixes here:
 *
 * 1. The `RouteShell` heading is gone. `SecretsContent` renders its own
 *    `DrawerPageHeader` with the same "Secrets" title (`Secrets.tsx:298`),
 *    so the shell was emitting a duplicate `<h1>` above the real one.
 * 2. `search`/`onSearchChange` were hard-wired to `""` and `() => {}`, which
 *    rendered a real search input that could never filter anything. The
 *    route owns that state now.
 *
 * Deliberately `useState`, NOT a URL param: `search` is not in
 * `-search/params.ts`, and the parity manifest declares exactly one query
 * param for this route family (PARAM-060 `createSecret`). Adding a
 * `?search=` param would invent URL surface the baseline does not have.
 * The filter itself is client-side over already-fetched rows
 * (`Secrets.tsx:197-202`), so component state is also the faithful shape.
 *
 * `?name=NAME` (the shell-wide `name` key, no new URL surface) is the secure
 * entry link of the MCP secret tools (#3798): the filter starts on NAME, so
 * a "replace secret NAME" link shows that one row, and with
 * `?createSecret=1` the new row's name is NAME. `?project_id=ID` (also a
 * shell-wide key) is the project the link was made for: while another is
 * selected the page warns and opens no pre-filled row. The value is typed
 * here, never in the conversation.
 */
import { createFileRoute } from '@tanstack/react-router';
import { useState } from 'react';

import { SecretsContent } from '@/pages/settings/Secrets';
import { pickParams } from '@/routes/-search/params';
import { RouteError, RoutePending } from '@/routes/-ui/RouteStatus';

export const Route = createFileRoute('/_shell/settings/secrets')({
  pendingComponent: RoutePending,
  errorComponent: RouteError,
  validateSearch: pickParams('createSecret', 'name', 'project_id'),
  component: SecretsPage,
});

function SecretsPage() {
  const { createSecret, name, project_id: linkProjectId } = Route.useSearch();
  // A second secure-entry link followed while the page is open remounts it, so
  // the filter, the opened row and the project check follow the new link.
  return (
    <SecretsLinkView
      key={`${createSecret}|${name}|${linkProjectId}`}
      shouldCreate={createSecret === '1'}
      name={name}
      linkProjectId={linkProjectId}
    />
  );
}

function SecretsLinkView({
  shouldCreate,
  name,
  linkProjectId,
}: {
  shouldCreate: boolean;
  name: string;
  linkProjectId: string;
}) {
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
