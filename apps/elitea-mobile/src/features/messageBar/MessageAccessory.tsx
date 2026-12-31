import { NativeTabs } from 'expo-router/native-tabs';

import { useMessageBarActions } from '@/features/messageBar/MessageBarProvider';
import { MessageBarView } from '@/features/messageBar/MessageBarView';

/**
 * What the iOS 26 bottom accessory shows. Put it inside `<NativeTabs.BottomAccessory>` DIRECTLY in
 * the tab layout (expo-router finds the accessory by its element type, so a wrapper component
 * around it would not be found). It is rendered twice, once per placement the system asks for
 * (regular above the tab bar, inline beside it while the bar is minimised); the state is in
 * `MessageBarProvider`, outside both copies.
 */
export function MessageAccessoryContent() {
  const placement = NativeTabs.BottomAccessory.usePlacement();
  const actions = useMessageBarActions();
  return <MessageBarView variant={placement === 'inline' ? 'inline' : 'accessory'} {...actions} />;
}
