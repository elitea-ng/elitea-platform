/**
 * What the workspace shows when the toolkit's repository has no wiki.
 *
 * THE TWO EMPTY STATES ARE DIFFERENT, deliberately. "This project has generated
 * no wikis" and "this bucket has wikis and none belongs to your repository" are
 * the same blank screen to a user and completely different problems to
 * diagnose. The second usually means the toolkit's repository or branch does
 * not match what was generated, which is a thing the user can fix — so it says
 * so instead of showing nothing.
 *
 * This was the empty half of `WikiList`; the list itself became the header's
 * version picker (issue 3984).
 */
import { t } from '@/shared/i18n';
import { NoResultsMessage } from '@/shared/ui/NoResultsMessage';

export interface WikiEmptyStateProps {
  /** Whether the bucket holds wikis for OTHER repositories. */
  readonly otherWikisExist: boolean;
}

export function WikiEmptyState({ otherWikisExist }: WikiEmptyStateProps): React.JSX.Element {
  return (
    <NoResultsMessage
      title={t('deepwiki.list.emptyTitle', 'No wiki yet')}
      description={
        otherWikisExist
          ? t(
              'deepwiki.list.noneForThisRepository',
              'No wiki has been generated for this repository and branch yet. Other wikis exist in this project; check the repository and branch in the toolkit settings.',
            )
          : t('deepwiki.list.empty', 'No wiki has been generated for this project yet.')
      }
    />
  );
}
