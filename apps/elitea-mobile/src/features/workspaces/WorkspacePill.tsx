import { router } from 'expo-router';
import { Pressable, StyleSheet, View } from 'react-native';

import type { BrandInput } from '@/design/brand';
import { useDesign } from '@/design/DesignProvider';
import { displayHost } from '@/features/connect/connectFlow';
import { useActiveWorkspace } from '@/features/workspaces/activeWorkspace';
import { WorkspaceMark } from '@/features/workspaces/WorkspaceMark';
import { useWorkspaceList } from '@/state/workspaceList';
import type { BrandImage } from '@/theme/brandPack';
import { hitSlopFor, Icon, ripple, Text, uiPlatform, useLayoutMargin } from '@/ui';

/**
 * The active workspace under a large title (design-system §3.5): the logo mark (or a monogram
 * tile in the workspace's accent) and the host in the SYSTEM font, so the user always sees which
 * workspace a list belongs to. The bar's own title is the plain screen name: a custom title view
 * would stand beside the large title instead of taking its place on scroll. Tapping it opens the
 * workspace switcher. Only with two or more workspaces: with one there is nothing to mix up, and
 * Home and Settings have the switcher.
 */
export function WorkspacePill({ project, onPress }: { project?: string | null; onPress?: () => void } = {}) {
  const workspace = useActiveWorkspace();
  const several = useWorkspaceList().length > 1;
  if (workspace === null || !several) return null;
  return (
    <WorkspacePillView
      origin={workspace.origin}
      image={workspace.logoMark}
      brand={workspace.brand}
      name={workspace.name}
      project={project ?? null}
      onPress={onPress}
    />
  );
}

/** The spoken label: the workspace (name and host), the project when shown, and what a tap does. */
export function workspacePillLabel(host: string, name: string | null, project: string | null): string {
  const who = name ? `${name}, ${host}` : host;
  return project ? `Workspace ${who}, project ${project}. Switch workspace or project` : `Workspace ${who}. Switch workspace`;
}

/**
 * The pill's bold line and caption. The first segment of the bold line is always the workspace:
 * its name when branded (with the host as the caption), else the host itself (no caption).
 */
export function workspacePillLines(host: string, name: string | null, project: string | null): { title: string | null; caption: string | null } {
  if (name) return { title: project ? `${name} · ${project}` : name, caption: host };
  if (project) return { title: `${host} · ${project}`, caption: null };
  return { title: null, caption: host };
}

/**
 * The pill itself, for a given workspace; the `__DEV__` previews draw it with a sample host.
 * With a `project` it reads "Name · Project" (Home, where it replaces the header's project chip)
 * and the host stays on its own line under it: the host is never dropped for the name. An
 * unbranded workspace has no name, so the host takes the name's place ("acme.elitea.ai · Project",
 * one line): the first segment always means the workspace, never the project (EH-3).
 */
export function WorkspacePillView({
  origin,
  image,
  brand = null,
  name = null,
  project = null,
  onPress,
  inBar = false,
  maxWidth,
}: {
  origin: string;
  image: BrandImage | null;
  brand?: BrandInput | null;
  name?: string | null;
  project?: string | null;
  onPress?: () => void;
  /** In the middle of a navigation bar: no margins of its own, and the text keeps the bar's height. */
  inBar?: boolean;
  maxWidth?: number;
}) {
  const design = useDesign();
  // The same leading edge as the large title and the search field above it (D7).
  const margin = useLayoutMargin();
  const host = displayHost(origin);
  // In the bar there is no room for "Name · Project": the project over the host.
  const { title, caption } = inBar && project ? { title: project, caption: host } : workspacePillLines(host, name, project);
  return (
    <View style={inBar ? { maxWidth } : [styles.wrap, { paddingHorizontal: margin }]}>
      <Pressable
        testID="workspace-pill"
        accessibilityRole="button"
        accessibilityLabel={workspacePillLabel(host, name, project)}
        onPress={onPress ?? (() => router.push('/workspaces'))}
        hitSlop={hitSlopFor(36)}
        android_ripple={ripple(design)}
        style={({ pressed }) => [
          styles.pill,
          { backgroundColor: design.colors.surface, borderColor: design.colors.separator },
          pressed && uiPlatform === 'ios' ? styles.pressed : null,
        ]}>
        <WorkspaceMark origin={origin} image={image} brand={brand} size={title ? 28 : 20} scaleWith="footnote" />
        <View style={styles.text}>
          {title ? (
            <Text variant="footnote" emphasized numberOfLines={design.accessibilityLayout ? undefined : 1}>
              {title}
            </Text>
          ) : null}
          {caption ? (
            <Text variant={title ? 'caption' : 'footnote'} tone="secondary" numberOfLines={design.accessibilityLayout ? undefined : 1}>
              {caption}
            </Text>
          ) : null}
        </View>
        <Icon name="chevronDown" size={12} tone="secondary" weight="semibold" />
      </Pressable>
    </View>
  );
}

const styles = StyleSheet.create({
  wrap: { flexDirection: 'row', paddingBottom: 8 },
  pill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    minHeight: 36,
    paddingHorizontal: 10,
    paddingVertical: 4,
    borderRadius: 9999,
    borderCurve: 'continuous',
    borderWidth: StyleSheet.hairlineWidth,
    overflow: 'hidden',
    maxWidth: '100%',
  },
  text: { flexShrink: 1 },
  pressed: { opacity: 0.7 },
});
