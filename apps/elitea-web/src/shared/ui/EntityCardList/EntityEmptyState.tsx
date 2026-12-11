import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { PlusIcon } from '@/shared/ui/icons/plus-icon';

import { EmptyStateIllustration, type EmptyStateArt } from '../empty-state/EmptyStateArt';

export type { EmptyStateArt } from '../empty-state/EmptyStateArt';

export interface EntityEmptyStateProps {
  readonly title: string;
  readonly description: string;
  readonly art?: EmptyStateArt;
  readonly onCreateClick?: () => void;
  /** Overrides the default `Create` label (e.g. `Create credential`). */
  readonly createLabel?: string;
  /** `EmptyStatePage.jsx`'s second, secondary CTA — rendered under `Create` when supplied. */
  readonly onGuidedTourClick?: () => void;
}

/**
 * The "you have nothing here yet" screen a list page shows in place of its
 * grid — ported from `apps/elitea-ui/src/[fsd]/entities/empty-state-page/ui/
 * EmptyStatePage.jsx`: a 240px illustration, an 18px/600 heading, a 14px
 * description capped at 28rem, and a `+ Create` pill.
 *
 * The three illustration pairs the baseline ships
 * (`assets/images/{Applications,Skills,Credentials}_{Dark,Light}*.png`,
 * 1446px wide, ~1.1MB each) are vendored here re-encoded as 720px WebP
 * (~100KB each) — they are only ever painted at 240px, so the original
 * resolution was 6MB of dead weight in the bundle.
 *
 * The dark/light pick is CSS, not a `palette.mode` branch in JS
 * (`elitea/no-mode-branch`, R-T2): both images render and
 * `theme.applyStyles('dark', …)` hides one.
 */
export function EntityEmptyState({ title, description, art = 'applications', onCreateClick, createLabel, onGuidedTourClick }: EntityEmptyStateProps): ReactNode {
  return (
    <Box
      sx={containerSx}
      data-testid="entity-empty-state"
    >
      <EmptyStateIllustration art={art} />
      <Typography
        variant="headingMedium"
        data-testid="empty-state-title"
        sx={titleSx}
      >
        {title}
      </Typography>
      <Typography
        variant="bodyMedium"
        sx={descriptionSx}
      >
        {description}
      </Typography>
      {(onCreateClick !== undefined || onGuidedTourClick !== undefined) && (
        <Box sx={actionsSx}>
          {onCreateClick !== undefined && (
            <BaseBtn
              variant="special"
              startIcon={<PlusIcon />}
              onClick={onCreateClick}
            >
              {createLabel ?? t('shared.entityList.emptyState.create', 'Create')}
            </BaseBtn>
          )}
          {onGuidedTourClick !== undefined && (
            <BaseBtn
              variant="secondary"
              onClick={onGuidedTourClick}
            >
              {t('shared.entityList.emptyState.guidedTour', 'Start Guided Tour')}
            </BaseBtn>
          )}
        </Box>
      )}
    </Box>
  );
}

const containerSx: SxProps<Theme> = (theme: Theme) => ({
  display: 'flex',
  flexDirection: 'column',
  alignItems: 'center',
  justifyContent: 'center',
  textAlign: 'center',
  gap: theme.spacing(2),
  paddingTop: theme.spacing(6),
  paddingBottom: theme.spacing(6),
  paddingLeft: theme.spacing(3),
  paddingRight: theme.spacing(3),
  width: '100%',
  height: '100%',
  minHeight: 0,
});

const titleSx: SxProps<Theme> = (theme: Theme) => ({ color: theme.vars.palette.role.text });

const descriptionSx: SxProps<Theme> = (theme: Theme) => ({
  color: theme.vars.palette.role.text,
  maxWidth: '28rem',
});

const actionsSx: SxProps<Theme> = (theme: Theme) => ({
  display: 'flex',
  flexDirection: 'column',
  alignItems: 'center',
  gap: theme.spacing(1.5),
  marginTop: theme.spacing(1),
});
