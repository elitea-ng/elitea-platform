/**
 * The toolkit's settings in a side panel (issue 3984), opened from the
 * header's ⋮ menu. They used to open inline above the wiki and push it down.
 *
 * The panel holds the settings form and, under "Advanced JSON", the raw
 * editor (issue 3994 L8). The panel is the shared side panel (ADR-0062 decision 4) in its
 * PERSISTENT form: no backdrop, so the wiki stays readable beside it, and the
 * panel stays mounted when the listing reloads after a save — the "Settings
 * saved" notice must survive that reload.
 */
import type { ToolkitSettings } from '@/entities/wiki';
import { t } from '@/shared/i18n';
import { ResizableDrawer, ResizableDrawerBody, ResizableDrawerHeader } from '@/shared/ui/ResizableDrawer';

import type { SettingsModelPicker } from './WikiSettingsForm';
import { WikiSettingsPanel } from './WikiSettingsPanel';

/** Resize bounds in CSS pixels, as the chat drawer's: ResizableDrawer measures the pointer. */
const DEFAULT_WIDTH = 560;
const MIN_WIDTH = 400;
const MAX_WIDTH = 900;

export interface WikiSettingsDrawerProps {
  readonly open: boolean;
  readonly onClose: () => void;
  readonly projectId: string;
  readonly toolkitId: string;
  readonly toolkit: Record<string, unknown>;
  readonly settings: ToolkitSettings;
  /** The page's chat-model picker for the form (#3971). */
  readonly modelPicker?: SettingsModelPicker | undefined;
}

export function WikiSettingsDrawer({
  open,
  onClose,
  projectId,
  toolkitId,
  toolkit,
  settings,
  modelPicker,
}: WikiSettingsDrawerProps): React.JSX.Element {
  const title = t('deepwiki.settings.title', 'Toolkit settings');
  return (
    <ResizableDrawer
      open={open}
      onClose={onClose}
      initialWidth={DEFAULT_WIDTH}
      minWidth={MIN_WIDTH}
      maxWidth={MAX_WIDTH}
      aria-label={title}
      data-testid="wiki-settings-drawer"
    >
      <ResizableDrawerHeader title={title} onClose={onClose} />
      <ResizableDrawerBody>
        <WikiSettingsPanel
          projectId={projectId}
          toolkitId={toolkitId}
          toolkit={toolkit}
          settings={settings}
          showTitle={false}
          modelPicker={modelPicker}
        />
      </ResizableDrawerBody>
    </ResizableDrawer>
  );
}
