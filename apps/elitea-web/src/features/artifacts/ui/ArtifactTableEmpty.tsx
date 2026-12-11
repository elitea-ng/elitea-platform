import type { ReactNode } from 'react';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { EmptyState } from '@/shared/ui/empty-state';
import { UnavailableIcon } from '@/shared/ui/icons/unavailable-icon';

interface ArtifactTableEmptyProps {
  readonly onUpload: () => void;
}

/**
 * The bucket-with-no-files state. Ported from `ArtifactTableNoFiles.jsx`: it
 * REPLACES the header and the rows rather than sitting under an empty header
 * strip, which is what the baseline does and what keeps the message centred in
 * the whole panel.
 * The shared `EmptyState` section form supplies the layout and colours.
 */
export function ArtifactTableEmpty(props: ArtifactTableEmptyProps): ReactNode {
  return (
    <EmptyState
      icon={<UnavailableIcon />}
      description={t('artifacts.table.empty', 'No files in this bucket')}
      actions={
        <BaseBtn
          variant="elitea"
          color="secondary"
          onClick={props.onUpload}
        >
          {t('artifacts.table.uploadFiles', 'Upload files')}
        </BaseBtn>
      }
      data-testid="artifact-table-empty"
    />
  );
}
