import Alert from '@mui/material/Alert';
import Snackbar from '@mui/material/Snackbar';

import { t } from '@/shared/i18n';

/** Names the participants a new chat's template left out; the chat opened without them. */
export function NewChatTemplateNotice({ skipped, onClose }: { readonly skipped: readonly string[]; readonly onClose: () => void }) {
  return (
    <Snackbar open={skipped.length > 0} onClose={onClose} anchorOrigin={{ vertical: 'bottom', horizontal: 'center' }}>
      <Alert severity="warning" onClose={onClose} data-testid="new-chat-template-notice">
        {t('processes.chat.templateSkipped', 'The chat template could not add: {{names}}. The chat opened without them.', { names: skipped.join(', ') })}
      </Alert>
    </Snackbar>
  );
}
