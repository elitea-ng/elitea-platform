import { useCallback, useEffect, useMemo, useRef, useState, type ComponentRef, type ReactElement, type ReactNode, type Ref } from 'react';
import { ActivityIndicator, ScrollView, StyleSheet, View, type RefreshControlProps } from 'react-native';

import type { WikiTree, WikiTreePage, WikiVersionOption } from '@elitea/client-core/wiki';

import type { WikiToolkitSummary } from '@/api/queries/wikis';
import { useDesign } from '@/design/DesignProvider';
import { CodeBlock } from '@/features/markdown/CodeBlock';
import { Markdown } from '@/features/markdown/Markdown';
import { MermaidDiagram } from '@/features/wiki/MermaidDiagram';
import { parseWikiPageLink, wikiPageMarkdown, wikiSections, type CitationSource } from '@/features/wiki/wikiMarkdown';
import { useShareOut } from '@/security/policy';
import { Button, Chip, ChipRow, EmptyState, Icon, ListRow, ListSection, Text, useLayoutMargin } from '@/ui';

/**
 * The DeepWiki reader (#3994 L9), read only: the project's wikis, one wiki's
 * versions and page tree, and a page. Generating, editing and the wiki chat
 * stay in the web app. The routes (`/wikis`, `/wiki/[toolkitId]`,
 * `/wiki/[toolkitId]/page`) wire the reads; these views only draw.
 */

export type ViewStatus = { kind: 'loading' } | { kind: 'ready' } | { kind: 'error'; message: string };

function Loading() {
  const { colors } = useDesign();
  return (
    <View style={[styles.flex, styles.center, { backgroundColor: colors.background }]}>
      <ActivityIndicator color={colors.accent} />
    </View>
  );
}

function Screen({
  children,
  refreshControl,
  testID,
  scrollRef,
  onScrollBeginDrag,
}: {
  children: ReactNode;
  refreshControl?: ReactElement<RefreshControlProps>;
  testID?: string;
  scrollRef?: Ref<ComponentRef<typeof ScrollView>>;
  onScrollBeginDrag?: () => void;
}) {
  const { colors } = useDesign();
  const margin = useLayoutMargin();
  return (
    <ScrollView
      ref={scrollRef}
      onScrollBeginDrag={onScrollBeginDrag}
      contentInsetAdjustmentBehavior="automatic"
      style={{ backgroundColor: colors.background }}
      contentContainerStyle={[styles.content, { paddingHorizontal: margin }]}
      refreshControl={refreshControl}
      testID={testID}>
      {children}
    </ScrollView>
  );
}

export interface WikiListViewProps {
  status: ViewStatus;
  wikis: readonly WikiToolkitSummary[];
  onOpen: (wiki: WikiToolkitSummary) => void;
  onRetry: () => void;
  refreshControl?: ReactElement<RefreshControlProps>;
}

/** The project's wikis: one row per wiki toolkit (a toolkit is a wiki's address). */
export function WikiListView({ status, wikis, onOpen, onRetry, refreshControl }: WikiListViewProps) {
  if (status.kind === 'loading') return <Loading />;
  if (status.kind === 'error' && wikis.length === 0) {
    return <EmptyState mark="none" title="Couldn't load the wikis" body={status.message} action={{ title: 'Try again', onPress: onRetry }} />;
  }
  if (wikis.length === 0) {
    return <EmptyState mark="none" title="No wikis yet" body="This project has no DeepWiki. Create one in the web app; it can be read here once generated." />;
  }
  return (
    <Screen refreshControl={refreshControl} testID="wiki-list">
      <ListSection footer="Read only. Generate, edit and chat with a wiki in the web app.">
        {wikis.map((wiki) => (
          <ListRow key={wiki.id} title={wiki.name} subtitle={wiki.description || null} leading={<Icon name="document" size={20} tone="accent" />} onPress={() => onOpen(wiki)} />
        ))}
      </ListSection>
    </Screen>
  );
}

export interface WikiTreeViewProps {
  status: ViewStatus;
  title: string;
  /** Newest first; empty when the wiki has not been generated for its repository. */
  versions: readonly WikiVersionOption[];
  selectedVersion: string | null;
  onSelectVersion: (id: string) => void;
  tree: WikiTree;
  onOpenPage: (page: WikiTreePage) => void;
  onRetry: () => void;
  /** The bucket holds wikis of other repositories, none of this toolkit's. */
  otherWikis: boolean;
  refreshControl?: ReactElement<RefreshControlProps>;
}

function PageRow({ page, onOpen }: { page: WikiTreePage; onOpen: (page: WikiTreePage) => void }) {
  return (
    <ListRow
      title={page.overview ? 'Overview' : page.title}
      subtitle={page.failed ? 'This page could not be generated.' : null}
      leading={<Icon name={page.failed ? 'warning' : 'document'} size={18} tone={page.failed ? 'warning' : 'secondary'} />}
      onPress={() => onOpen(page)}
      testID={`wiki-page-row-${page.id}`}
    />
  );
}

/** One wiki: its version picker and its page tree (Overview, then each section's pages). */
export function WikiTreeView({ status, title, versions, selectedVersion, onSelectVersion, tree, onOpenPage, onRetry, otherWikis, refreshControl }: WikiTreeViewProps) {
  if (status.kind === 'loading') return <Loading />;
  if (status.kind === 'error') return <EmptyState mark="none" title="Couldn't load this wiki" body={status.message} action={{ title: 'Try again', onPress: onRetry }} />;
  if (versions.length === 0) {
    return (
      <EmptyState
        mark="none"
        title={`${title} has no wiki yet`}
        body={otherWikis ? 'The project has wikis for other repositories, none for this one. Generate it in the web app.' : 'Generate it in the web app; it can be read here once it is ready.'}
      />
    );
  }
  return (
    <Screen refreshControl={refreshControl} testID="wiki-tree">
      <View style={styles.versions}>
        <Text variant="footnote" tone="secondary">
          Version
        </Text>
        <ChipRow>
          {versions.map((version) => (
            <Chip
              key={version.id}
              label={version.latest ? `Latest · ${version.label}` : version.label}
              selected={version.id === selectedVersion}
              onPress={() => onSelectVersion(version.id)}
              testID={`wiki-version-${version.id}`}
            />
          ))}
        </ChipRow>
      </View>
      {tree.overview ? (
        <ListSection>
          <PageRow page={tree.overview} onOpen={onOpenPage} />
        </ListSection>
      ) : null}
      {tree.sections.map((section) => (
        <ListSection key={section.id || 'pages'} title={section.title || undefined}>
          {section.pages.map((page) => (
            <PageRow key={page.id} page={page} onOpen={onOpenPage} />
          ))}
        </ListSection>
      ))}
    </Screen>
  );
}

/** A diagram: the app draws no Mermaid, so its source shows as code, with the way to see it drawn. */
export function DiagramBlock({ source, onOpenWeb }: { source: string; onOpenWeb: (() => void) | null }) {
  const { colors, radius } = useDesign();
  const selectable = useShareOut();
  return (
    <View style={[styles.diagram, { borderColor: colors.separator, borderRadius: radius.md }]} testID="wiki-diagram">
      <View style={styles.diagramHead}>
        <Icon name="grid" size={16} tone="secondary" />
        <Text variant="footnote" tone="secondary" style={styles.flex}>
          Diagram. The web app draws it; its source is below.
        </Text>
      </View>
      <CodeBlock code={source} language="mermaid" selectable={selectable} />
      {onOpenWeb ? <Button title="View in the web app" variant="tonal" size="small" icon="openExternal" onPress={onOpenWeb} /> : null}
    </View>
  );
}

export type PageState =
  | { kind: 'loading' }
  | { kind: 'error' }
  | { kind: 'failed'; error: string | null }
  | { kind: 'unreadable' }
  /** The open version has no such page (a link to a page a newer generation dropped). */
  | { kind: 'missing' }
  | { kind: 'text'; text: string };

export interface WikiPageViewProps {
  state: PageState;
  title: string;
  /** The manifest's code host and commit: what pins a citation's link. */
  source: CitationSource;
  /** Opens another page of this wiki version (a `<wiki_page: …>` citation). */
  onOpenPage: (page: string, slug: string | null) => void;
  /** Opens this page in the web app (diagrams are drawn there); null when no workspace is known. */
  onOpenWeb: (() => void) | null;
  previous: WikiTreePage | null;
  next: WikiTreePage | null;
  onNavigate: (page: WikiTreePage) => void;
  onRetry: () => void;
  /** Opens the version's page tree (a missing page offers it). */
  onOpenTree?: () => void;
  /** A heading to scroll to (`#slug` of a citation or a Sources chip); null for the top. */
  slug?: string | null;
}

interface PageBodyProps extends Pick<WikiPageViewProps, 'state' | 'source' | 'onOpenPage' | 'onOpenWeb' | 'onRetry' | 'onOpenTree'> {
  /** Where each heading sits in the body, by its slug (for a `#slug` link). */
  onHeadingAt: (slug: string, y: number) => void;
}

function PageBody({ state, source, onOpenPage, onOpenWeb, onRetry, onOpenTree, onHeadingAt }: PageBodyProps) {
  const sections = useMemo(() => (state.kind === 'text' ? wikiSections(wikiPageMarkdown(state.text, source)) : []), [state, source]);
  const internalLink = useCallback(
    (href: string) => {
      const target = parseWikiPageLink(href);
      return target === null ? null : () => onOpenPage(target.page, target.slug);
    },
    [onOpenPage],
  );
  const renderDiagram = useCallback(
    (code: string, key: string) => <MermaidDiagram key={key} source={code} fallback={<DiagramBlock source={code} onOpenWeb={onOpenWeb} />} />,
    [onOpenWeb],
  );
  switch (state.kind) {
    case 'loading':
      return <ActivityIndicator />;
    case 'error':
      return <EmptyState mark="none" title="This page could not be loaded" action={{ title: 'Try again', onPress: onRetry }} />;
    case 'failed':
      return <EmptyState mark="none" title="This page could not be generated" body={state.error ?? 'No reason was recorded.'} />;
    case 'unreadable':
      return <EmptyState mark="none" title="This page is not readable as text" />;
    case 'missing':
      return (
        <EmptyState
          mark="none"
          title="This page is not in this version"
          body="The wiki was generated again without it, or the link names another version's page."
          action={onOpenTree ? { title: 'Show all pages', onPress: onOpenTree } : undefined}
        />
      );
    case 'text':
      return (
        <View testID="wiki-page-content">
          {sections.map((section, index) => (
            <View
              key={section.slug ?? `intro-${index}`}
              testID={section.slug === null ? undefined : `wiki-section-${section.slug}`}
              onLayout={section.slug === null ? undefined : (event) => onHeadingAt(section.slug as string, event.nativeEvent.layout.y)}>
              <Markdown value={section.markdown} internalLink={internalLink} renderDiagram={renderDiagram} />
            </View>
          ))}
        </View>
      );
  }
}

/** One wiki page: its Markdown with citations and diagrams, then the previous and next pages. */
export function WikiPageView({ state, title, source, onOpenPage, onOpenWeb, previous, next, onNavigate, onRetry, onOpenTree, slug = null }: WikiPageViewProps) {
  const scroll = useRef<ComponentRef<typeof ScrollView>>(null);
  // The body's own offset in the scroll content, then each heading's offset in the body.
  const [bodyY, setBodyY] = useState<number | null>(null);
  const [headingY, setHeadingY] = useState<number | null>(null);
  // The page settles after its first layout (a diagram draws taller, sections lay out): the
  // heading is followed until the person scrolls themselves.
  const [userScrolled, setUserScrolled] = useState(false);
  const onHeadingAt = useCallback(
    (at: string, y: number) => {
      if (at === slug) setHeadingY(y);
    },
    [slug],
  );
  useEffect(() => {
    if (userScrolled || bodyY === null || headingY === null) return;
    scroll.current?.scrollTo({ y: bodyY + headingY, animated: false });
  }, [bodyY, headingY, userScrolled]);
  return (
    <Screen testID="wiki-page" scrollRef={scroll} onScrollBeginDrag={() => setUserScrolled(true)}>
      <Text variant="title2" heading>
        {title}
      </Text>
      <View testID="wiki-page-body" onLayout={(event) => setBodyY(event.nativeEvent.layout.y)}>
        <PageBody state={state} source={source} onOpenPage={onOpenPage} onOpenWeb={onOpenWeb} onRetry={onRetry} onOpenTree={onOpenTree} onHeadingAt={onHeadingAt} />
      </View>
      {previous || next ? (
        <View style={styles.paging}>
          {previous ? <Button title={`Previous: ${previous.overview ? 'Overview' : previous.title}`} variant="tonal" size="small" icon="back" onPress={() => onNavigate(previous)} /> : <View />}
          {next ? <Button title={`Next: ${next.overview ? 'Overview' : next.title}`} variant="tonal" size="small" onPress={() => onNavigate(next)} /> : null}
        </View>
      ) : null}
    </Screen>
  );
}

const styles = StyleSheet.create({
  flex: { flex: 1 },
  center: { alignItems: 'center', justifyContent: 'center' },
  content: { gap: 16, paddingVertical: 16 },
  versions: { gap: 6 },
  diagram: { gap: 8, padding: 10, borderWidth: StyleSheet.hairlineWidth },
  diagramHead: { flexDirection: 'row', alignItems: 'center', gap: 6 },
  paging: { flexDirection: 'row', justifyContent: 'space-between', flexWrap: 'wrap', gap: 8 },
});
