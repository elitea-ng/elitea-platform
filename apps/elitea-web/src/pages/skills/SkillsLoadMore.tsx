import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';

export interface SkillsLoadMoreProps {
  readonly hasMore: boolean;
  readonly isLoadingMore: boolean;
  /** The last page asked for could not be read; the skills already shown stay. */
  readonly failed: boolean;
  readonly onLoadMore: () => void;
}

/** "Load more" under the Skills list: it adds the next page below the skills shown (#3778's class). */
export function SkillsLoadMore({ hasMore, isLoadingMore, failed, onLoadMore }: SkillsLoadMoreProps): ReactNode {
  if (!hasMore && !failed) return null;
  return (
    <Box sx={wrapSx}>
      {failed && (
        <Typography variant="bodyMedium" role="alert" sx={alertSx}>
          {t('skills.list.loadMoreFailed', 'The next skills could not be loaded. Select Load more to try again.')}
        </Typography>
      )}
      {hasMore && (
        <BaseBtn variant="secondary" disabled={isLoadingMore} onClick={onLoadMore} data-testid="skills-load-more">
          {t('skills.list.loadMore', 'Load more')}
        </BaseBtn>
      )}
    </Box>
  );
}

const wrapSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', alignItems: 'center', gap: 1, marginBottom: 3 };
const alertSx: SxProps<Theme> = (theme: Theme) => ({ color: theme.vars.palette.role.danger, textAlign: 'center' });
