/**
 * Edit the toolkit's settings and save them (DWIKI-010): the common six as a
 * form (issue 3994 L8, `WikiSettingsForm`), everything as JSON under
 * "Advanced JSON". Both edit ONE document (`useSettingsDraft`): a field
 * rewrites the JSON, and the JSON is what the fields read, so the two views
 * cannot disagree.
 *
 * VALIDATION IS `parseSettingsDraft`, not this component. It returns every
 * problem with the field it belongs to, and the one check the legacy screen
 * never made — that a repository is configured at all — is what stops a
 * generation from running and finding nothing.
 *
 * THE MODEL SETTINGS ARE ANNOUNCED, NOT ENFORCED. `llm_model` and
 * `embedding_model` name models the engine asks the platform gateway for, and
 * the gateway resolves models per project: a toolkit that names none falls back
 * to the engine's hardcoded defaults, and a project without those rows answers
 * 404 — the generation then "completes" with no pages, and only the gateway log
 * says why (measured 2026-09-02, PR #725). Save is not blocked, because the
 * document is legal and works wherever the project does resolve the fallback.
 *
 * THE WHOLE TOOLKIT IS SENT. The route is a PUT and replaces the resource;
 * `useSaveWikiSettings` spreads the toolkit as last read and overwrites only
 * `settings`, which is why this panel needs the raw row and not just the
 * settings.
 */
import { useMemo } from 'react';

import Alert from '@mui/material/Alert';
import Stack from '@mui/material/Stack';
import Typography from '@mui/material/Typography';
import { json } from '@codemirror/lang-json';

import { getArtifactSource, type ToolkitSettings } from '@/entities/wiki';
import { canSaveSettings, useSaveWikiSettings, withArtifactSource, type SettingsHint } from '@/features/wiki-settings';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BasicAccordion } from '@/shared/ui/BasicAccordion';
import { CodeMirrorEditor } from '@/shared/ui/CodeMirrorEditor';

import { useSettingsDraft } from '../model/useSettingsDraft';
import { WikiSettingsForm, type SettingsModelPicker } from './WikiSettingsForm';
import { WikiSourcePicker, type WikiFolderSource } from './WikiSourcePicker';
import type { ProjectId, ToolkitId } from '@elitea/client-core/ids';

/** Room for a typical toolkit document without scrolling; the editor grows with the draft. */
const SETTINGS_EDITOR_MIN_HEIGHT = '12.5rem';
/** Bounded: left to grow, the editor took the whole viewport and pushed the wiki below the fold (the settings shot). */
const SETTINGS_EDITOR_HEIGHT = '16rem';

/**
 * The hint's copy, per field. Two keys rather than one interpolated sentence:
 * a single generic "{{field}} is missing" reads as a lint rule, and the thing
 * an operator needs is WHICH call breaks and what it asks for.
 */
function hintMessage(hint: SettingsHint): string {
  if (hint.field === 'embedding_model') {
    return t(
      'deepwiki.settings.hint.embeddingModel',
      'No embedding_model is set, so the engine asks this project for {{fallback}}. Models resolve per project: if this project has no such model, indexing is refused and the generation finishes with no pages.',
      { fallback: hint.fallback },
    );
  }
  return t(
    'deepwiki.settings.hint.llmModel',
    'No llm_model is set, so generation and wiki chat ask this project for {{fallback}}. Models resolve per project: if this project has no such model, every call is refused and the generation finishes with no pages.',
    { fallback: hint.fallback },
  );
}

interface WikiSettingsPanelProps {
  readonly projectId: ProjectId;
  readonly toolkitId: ToolkitId;
  /** The toolkit row as last read. */
  readonly toolkit: Record<string, unknown>;
  readonly settings: ToolkitSettings;
  /** False inside a drawer whose header already names it (issue 3984). */
  readonly showTitle?: boolean;
  /** The page's chat-model picker (#3971); absent, the model is a text box. */
  readonly modelPicker?: SettingsModelPicker | undefined;
}

function Findings({ parsed }: { readonly parsed: ReturnType<typeof useSettingsDraft>['parsed'] }): React.JSX.Element {
  return (
    <>
      {parsed.problems.map((problem) => (
        <Alert key={`${problem.field ?? 'document'}:${problem.message}`} severity="warning" data-testid="wiki-settings-problem" data-field={problem.field ?? ''}>
          {problem.field === null ? problem.message : `${problem.field}: ${problem.message}`}
        </Alert>
      ))}
      {parsed.hints.map((hint) => (
        <Alert key={hint.field} severity="info" data-testid="wiki-settings-hint" data-field={hint.field}>
          {hintMessage(hint)}
        </Alert>
      ))}
    </>
  );
}

export function WikiSettingsPanel({
  projectId,
  toolkitId,
  toolkit,
  settings,
  showTitle = true,
  modelPicker,
}: WikiSettingsPanelProps): React.JSX.Element {
  const doc = useSettingsDraft(settings);
  const save = useSaveWikiSettings();
  const extensions = useMemo(() => [json()], []);
  const { parsed } = doc;

  return (
    <Stack sx={{ gap: 1.5 }} data-testid="wiki-settings-panel">
      {showTitle ? <Typography variant="headingSmall">{t('deepwiki.settings.title', 'Toolkit settings')}</Typography> : null}
      <WikiSourcePicker
        projectId={projectId}
        source={getArtifactSource(settings)}
        disabled={parsed.settings === null}
        onChange={(source: WikiFolderSource | null) => {
          doc.rewrite((document) => withArtifactSource(document, source));
        }}
      />
      <WikiSettingsForm
        settings={parsed.settings}
        onChange={doc.rewrite}
        modelPicker={modelPicker}
        opened={settings}
      />
      <BasicAccordion
        defaultExpanded={false}
        uppercase={false}
        data-testid="wiki-settings-advanced"
        items={[
          {
            title: t('deepwiki.settings.advanced', 'Advanced JSON'),
            content: (
              <CodeMirrorEditor ref={doc.editorRef} value={doc.draft} onChange={doc.accept} extensions={extensions} minHeight={SETTINGS_EDITOR_MIN_HEIGHT} height={SETTINGS_EDITOR_HEIGHT} />
            ),
          },
        ]}
      />
      <Findings parsed={parsed} />
      {save.isError ? (
        <Alert severity="error" data-testid="wiki-settings-error">
          {t('deepwiki.settings.saveFailed', 'The settings were not saved: {{reason}}', { reason: save.error.message })}
        </Alert>
      ) : null}
      {doc.saved && save.isSuccess ? (
        <Alert severity="success" data-testid="wiki-settings-saved">
          {t('deepwiki.settings.saved', 'Settings saved. The next generation will use them.')}
        </Alert>
      ) : null}
      <Stack sx={{ flexDirection: 'row', gap: 1 }}>
        <BaseBtn
          variant="elitea"
          disabled={!canSaveSettings(parsed)}
          loading={save.isPending}
          data-testid="wiki-settings-save"
          onClick={() => {
            const now = doc.settle();
            if (!canSaveSettings(now) || now.settings === null) return;
            save.mutate(
              { projectId, toolkitId, toolkit, settings: now.settings },
              { onSuccess: () => { doc.setSaved(true); } },
            );
          }}
        >
          {t('deepwiki.settings.save', 'Save settings')}
        </BaseBtn>
      </Stack>
    </Stack>
  );
}
