/**
 * One section as a form on a page that hosts it (issue 4788): the state of the
 * section and the shared form. What the caller may do is the section's own
 * `level`, which the server answers from the section's permission pair (the
 * state turns a section at `read` into a view-only form); the page that hosts
 * it adds nothing to it and takes nothing from it.
 */
import type { ReactNode } from 'react';

import { adminWritableWhen } from './adminWriteAccess';
import type { AdminConfigSection } from './api/adminConfigurationApi';
import { ConfigSectionView } from './ConfigSectionView';
import { useConfigSectionState } from './useAdminConfigurationPage';

export function ConfigSectionEditor({
  section,
  heading,
  showTitle,
}: {
  readonly section: AdminConfigSection;
  readonly heading?: 'h2' | 'h3';
  readonly showTitle?: boolean;
}): ReactNode {
  const state = useConfigSectionState(section, adminWritableWhen(section.id, true));
  return <ConfigSectionView section={section} state={state} {...(heading === undefined ? {} : { heading })} {...(showTitle === undefined ? {} : { showTitle })} />;
}
