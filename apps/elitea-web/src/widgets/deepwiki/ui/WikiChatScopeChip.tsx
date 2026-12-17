/**
 * The scope chip in the composer (issue 3990): `Whole wiki`, `This page` or
 * `This page › Section`. A page or section chip can be removed, which goes
 * back to the whole wiki; the whole-wiki chip cannot, there is nothing wider.
 */
import Chip from '@mui/material/Chip';
import Tooltip from '@mui/material/Tooltip';
import ArticleOutlinedIcon from '@mui/icons-material/ArticleOutlined';
import CancelIcon from '@mui/icons-material/Cancel';
import MenuBookOutlinedIcon from '@mui/icons-material/MenuBookOutlined';

import { t } from '@/shared/i18n';

import { scopeLabel, scopeTitle, type WikiChatScope } from '../model/chatScope';

export function WikiChatScopeChip({
  scope,
  onClear,
  disabled,
}: {
  readonly scope: WikiChatScope;
  readonly onClear: () => void;
  readonly disabled: boolean;
}): React.JSX.Element {
  const whole = scope.kind === 'wiki';
  return (
    <Tooltip title={scopeTitle(scope)}>
      <Chip
        size="small"
        variant="outlined"
        icon={whole ? <MenuBookOutlinedIcon /> : <ArticleOutlinedIcon />}
        label={scopeLabel(scope)}
        disabled={disabled}
        data-testid="wiki-chat-scope"
        data-scope={scope.kind}
        sx={{ maxWidth: '100%', minWidth: 0 }}
        {...(whole || disabled
          ? {}
          : {
              onDelete: onClear,
              deleteIcon: (
                <CancelIcon
                  fontSize="small"
                  titleAccess={t('widgets.deepwiki.chat.scopeClear', 'Ask about the whole wiki instead')}
                  data-testid="wiki-chat-scope-clear"
                />
              ),
            })}
      />
    </Tooltip>
  );
}
