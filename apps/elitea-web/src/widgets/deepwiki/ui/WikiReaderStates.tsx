/**
 * The reader pane's explicit states (issue 3989), each its own screen:
 *
 * - NO WIKI: a hero with one primary Generate (the split button, so the
 *   planner can be chosen for the first run too; the header has none), naming the repository (or
 *   folder) and branch the run will use, so a wrong one is spotted first.
 *   The "other wikis exist for other repositories" message is kept distinct.
 * - GENERATING THE FIRST VERSION: the hero shows the run's progress instead
 *   of an empty page; a failed first run shows its error and Retry there.
 * - RESTRICTED (ADR-0056 A5.3, #2833): "You can't read this wiki's source",
 *   and nothing of the wiki.
 *
 * A failed page is the reader frame's (`FailedPage`); a failed run with a
 * wiki already there is the tree's progress card.
 */
import LockOutlinedIcon from '@mui/icons-material/LockOutlined';
import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { WikiEmptyState } from '@/features/wiki-browser';
import { t } from '@/shared/i18n';

import type { GenerationRun } from '../model/useGenerationRun';
import { WikiGenerateButton } from './WikiGenerateButton';
import { WikiGenerationCard } from './WikiGenerationCard';

const heroSx: SxProps<Theme> = {
  display: 'flex',
  flexDirection: 'column',
  alignItems: 'center',
  gap: 2,
  maxWidth: '36rem',
  marginX: 'auto',
  paddingY: 4,
  textAlign: 'center',
};

export interface WikiHeroProps {
  readonly run: GenerationRun;
  /** The bucket holds wikis for OTHER repositories: the toolkit may name the wrong one. */
  readonly otherWikisExist: boolean;
  /** What the run will read, as the settings name it. */
  readonly source: { readonly source: string; readonly branch: string } | null;
}

function SourceLine({ source }: Pick<WikiHeroProps, 'source'>): React.JSX.Element | null {
  if (source === null) return null;
  return (
    <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} data-testid="wiki-hero-source">
      {source.branch === ''
        ? t('deepwiki.hero.source', 'From {{source}}', { source: source.source })
        : t('deepwiki.hero.sourceBranch', 'From {{source}} on {{branch}}', source)}
    </Typography>
  );
}

/** No wiki for this toolkit yet: generate one, or watch the first one being generated. */
export function WikiHero({ run, otherWikisExist, source }: WikiHeroProps): React.JSX.Element {
  // Only WHILE a run is in progress. A start that failed, a stopped run and a
  // failed one all keep the Generate button, with the card beside it, so the
  // first version can be started again.
  if (run.running) {
    return (
      <Box sx={heroSx} data-testid="wiki-hero" data-state="generating">
        <Typography variant="headingSmall" component="h2">
          {t('deepwiki.hero.generating', 'Generating the first version of this wiki')}
        </Typography>
        <SourceLine source={source} />
        <Box sx={{ alignSelf: 'stretch', textAlign: 'start' }}>
          <WikiGenerationCard run={run} />
        </Box>
      </Box>
    );
  }
  return (
    <Box sx={heroSx} data-testid="wiki-hero" data-state="empty">
      <WikiEmptyState otherWikisExist={otherWikisExist} />
      <SourceLine source={source} />
      <WikiGenerateButton run={run} compact={false} prominent />
      {run.shown ? (
        <Box sx={{ alignSelf: 'stretch', textAlign: 'start' }}>
          <WikiGenerationCard run={run} />
        </Box>
      ) : null}
    </Box>
  );
}

/** The caller cannot read this wiki's source: nothing of it is shown (ADR-0056 A5.3). */
export function WikiRestricted(): React.JSX.Element {
  return (
    <Box sx={heroSx} data-testid="wiki-restricted">
      <LockOutlinedIcon aria-hidden sx={{ color: 'role.textMuted' }} />
      <Typography variant="headingSmall" component="h2">
        {t('deepwiki.restricted.title', "You can't read this wiki's source")}
      </Typography>
      <Typography variant="bodyMedium" sx={{ color: 'role.textMuted' }}>
        {t(
          'deepwiki.restricted.body',
          'This wiki was generated from a source you do not have access to, so its pages are not shown. Ask the source owner for access.',
        )}
      </Typography>
    </Box>
  );
}
