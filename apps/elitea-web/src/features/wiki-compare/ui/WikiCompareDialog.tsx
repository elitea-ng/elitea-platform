/**
 * "Compare with…" from the version picker (issue 3994 L2): the open version
 * against another, page by page, then one page's text as a line diff.
 *
 *   ┌ Compare versions ───────────────────────────────┐
 *   │ Compare with  [Dec 14, 09:12 · 1a2b3c4d ▾]       │
 *   │ Dec 14 → Dec 16: 1 added · 0 removed · 2 changed │
 *   │   Router                              Changed    │
 *   │   Storage                             Added      │
 *   │ Router                                           │
 *   │ - The router is in router.go.                     │
 *   │ + The router is assembled in router.go.           │
 *   └──────────────────────────────────────────────────┘
 *
 * The diff is `shared/ui/DiffView` over `shared/lib/lineDiff`, the pair the
 * mermaid quick fix already uses: markers are text, not colour alone.
 */
import { useMemo, useState } from 'react';

import Stack from '@mui/material/Stack';
import Typography from '@mui/material/Typography';

import type { WikiManifest } from '@/entities/wiki';
import { t } from '@/shared/i18n';
import { lineDiff } from '@/shared/lib/lineDiff';
import { AnimatedLoadingText } from '@/shared/ui/AnimatedLoadingText';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BaseModal } from '@/shared/ui/BaseModal';
import { DiffView } from '@/shared/ui/DiffView';
import { SingleSelect } from '@/shared/ui/SingleSelect';

import { statusCounts } from '../lib/compareVersions';
import { useVersionCompare } from '../model/useVersionCompare';
import { ComparePageList } from './ComparePageList';

/** One version as the picker lists it. */
interface CompareVersionOption {
  readonly id: string;
  readonly wiki: WikiManifest;
  readonly label: string;
}

export interface WikiCompareDialogProps {
  readonly open: boolean;
  readonly onClose: () => void;
  readonly projectId: string;
  /** Newest first, as the picker lists them; the open version among them. */
  readonly versions: readonly CompareVersionOption[];
  readonly openId: string | undefined;
}

/** The version compared with by default: the one just older than the open one, else the one just newer. */
function defaultOther(versions: readonly CompareVersionOption[], openId: string | undefined): string {
  // The version the dialog resolves as open: the one named, else the newest.
  const at = Math.max(versions.findIndex((version) => version.id === openId), 0);
  return (versions[at + 1] ?? versions[at - 1] ?? versions.find((version) => version.id !== openId))?.id ?? '';
}

function labelOf(versions: readonly CompareVersionOption[], wiki: WikiManifest): string {
  return versions.find((version) => version.wiki === wiki)?.label ?? '';
}

function Summary({ compare, versions }: { readonly compare: ReturnType<typeof useVersionCompare>; readonly versions: readonly CompareVersionOption[] }) {
  const counts = statusCounts(compare.pages.map((page) => page.status));
  const total = compare.pages.length;
  if (counts.pending > 0) {
    return <AnimatedLoadingText text={t('deepwiki.compare.progress', 'Comparing pages… {{done}} of {{total}}', { done: total - counts.pending, total })} />;
  }
  const same = counts.added + counts.removed + counts.changed + counts.unreadable === 0;
  return (
    <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} data-testid="wiki-compare-summary">
      {same
        ? t('deepwiki.compare.same', 'The two versions have the same pages, word for word.')
        : t('deepwiki.compare.summary', '{{from}} → {{to}}: {{added}} added · {{removed}} removed · {{changed}} changed · {{unchanged}} unchanged', {
            from: labelOf(versions, compare.from),
            to: labelOf(versions, compare.to),
            added: counts.added,
            removed: counts.removed,
            changed: counts.changed,
            unchanged: counts.unchanged,
          })}
    </Typography>
  );
}

function PageDiff({ compare, title }: { readonly compare: ReturnType<typeof useVersionCompare>; readonly title: string }) {
  const bodies = compare.bodies;
  const parts = useMemo(
    () => (typeof bodies?.from === 'string' && typeof bodies.to === 'string' ? lineDiff(bodies.from, bodies.to) : null),
    [bodies?.from, bodies?.to],
  );
  if (bodies === null) return null;
  // null is a body that could not be read; undefined one still loading.
  if (bodies.from === null || bodies.to === null) {
    return (
      <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} data-testid="wiki-compare-unreadable">
        {t('deepwiki.compare.unreadableBody', 'This page could not be read in one of the two versions.')}
      </Typography>
    );
  }
  return (
    <Stack sx={{ gap: 0.5 }}>
      <Typography variant="labelMedium">{title}</Typography>
      {parts === null ? <AnimatedLoadingText text={t('deepwiki.compare.loading', 'Reading the page…')} /> : <DiffView parts={parts} data-testid="wiki-compare-diff" />}
    </Stack>
  );
}

const NO_WIKI: WikiManifest = {};

export function WikiCompareDialog({ open, onClose, projectId, versions, openId }: WikiCompareDialogProps): React.JSX.Element | null {
  const [otherId, setOtherId] = useState(() => defaultOther(versions, openId));
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const current = versions.find((version) => version.id === openId) ?? versions[0];
  const other = versions.find((version) => version.id === otherId && version.id !== current?.id);
  const compare = useVersionCompare(projectId, current?.wiki ?? NO_WIKI, other?.wiki, selectedId);
  if (current === undefined) return null;
  const selected = compare.pages.find((page) => page.id === selectedId);
  return (
    <BaseModal
      open={open}
      onClose={onClose}
      title={t('deepwiki.compare.title', 'Compare versions')}
      variant="complex"
      fullscreen="wide"
      data-testid="wiki-compare-dialog"
      actions={{
        node: (
          <BaseBtn variant="secondary" onClick={onClose}>
            {t('deepwiki.compare.close', 'Close')}
          </BaseBtn>
        ),
      }}
      content={
        <Stack sx={{ gap: 1.5 }}>
          <SingleSelect
            label={t('deepwiki.compare.with', 'Compare {{version}} with', { version: current.label })}
            value={other?.id ?? ''}
            onChange={(value) => {
              setOtherId(value);
              setSelectedId(null);
            }}
            options={versions.filter((version) => version.id !== current.id).map((version) => ({ value: version.id, label: version.label }))}
          />
          {other === undefined ? null : <Summary compare={compare} versions={versions} />}
          <ComparePageList pages={compare.pages} selectedId={selectedId} onSelect={setSelectedId} />
          {selected === undefined ? null : <PageDiff compare={compare} title={selected.title} />}
        </Stack>
      }
    />
  );
}
