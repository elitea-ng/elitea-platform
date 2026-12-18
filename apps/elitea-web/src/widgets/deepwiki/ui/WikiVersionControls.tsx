/**
 * The header's version picker and the comparison it opens (issue 3994 L2).
 *
 * The picker is `features/wiki-browser`'s and the comparison
 * `features/wiki-compare`'s; a feature may not import another, so the two
 * meet here. The dialog is mounted only while open, so each "Compare with…"
 * starts from the version just older than the one being read.
 */
import { useState } from 'react';

import type { WikiManifest } from '@/entities/wiki';
import { WikiVersionPicker, type versionOptions } from '@/features/wiki-browser';
import { WikiCompareDialog } from '@/features/wiki-compare';

type VersionOption = ReturnType<typeof versionOptions>[number];

export interface WikiVersionControlsProps {
  readonly projectId: string;
  readonly versions: readonly VersionOption[];
  readonly selectedVersionId: string | undefined;
  readonly onSelectVersion: (wiki: WikiManifest) => void;
}

export function WikiVersionControls({ projectId, versions, selectedVersionId, onSelectVersion }: WikiVersionControlsProps): React.JSX.Element {
  const [comparing, setComparing] = useState(false);
  return (
    <>
      <WikiVersionPicker
        options={versions}
        selectedId={selectedVersionId}
        onSelect={(option) => {
          onSelectVersion(option.wiki);
        }}
        onCompare={() => {
          setComparing(true);
        }}
      />
      {comparing ? (
        <WikiCompareDialog
          open
          onClose={() => {
            setComparing(false);
          }}
          projectId={projectId}
          versions={versions}
          openId={selectedVersionId}
        />
      ) : null}
    </>
  );
}
