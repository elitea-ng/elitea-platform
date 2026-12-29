import type { NativeStackNavigationOptions } from 'expo-router';

import type { Design } from '@/design/resolve';
import { WorkspaceTitle } from '@/features/workspaces/WorkspaceTitle';

/**
 * Header options every signed-in stack shares (the outer stack and each tab's stack):
 * the screen title over the ACTIVE workspace's host, so the host is always on screen.
 */
export const workspaceHeaderOptions = {
  headerTitle: (props: { children: string }) => <WorkspaceTitle title={props.children} />,
} as const;

/** `workspaceHeaderOptions` for a bar with buttons: `beside` is the width they take, so the title stays clear of them. */
export function workspaceTitleBeside(beside: number): Pick<NativeStackNavigationOptions, 'headerTitle'> {
  return { headerTitle: (props: { children: string }) => <WorkspaceTitle title={props.children} beside={beside} /> };
}

/**
 * The bar of a screen that does not start with a scroll view of its own (a chat, New chat): opaque,
 * with the content below it. On iOS 26+ a bar without a background is see-through and the content
 * starts at the top of the screen; only a scroll view that adjusts its insets
 * (`contentInsetAdjustmentBehavior="automatic"`) stays clear of it.
 */
export function solidHeaderOptions(design: Pick<Design, 'colors'>): Pick<NativeStackNavigationOptions, 'headerStyle' | 'headerShadowVisible'> {
  return { headerStyle: { backgroundColor: design.colors.background }, headerShadowVisible: false };
}
