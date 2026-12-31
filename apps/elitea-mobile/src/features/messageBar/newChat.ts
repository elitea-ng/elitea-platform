import { router } from 'expo-router';

import { handOff, type ThenAction } from '@/features/intents/intentHandoff';

/** Opens New chat on its text field, the keyboard up (the conversation is made by the first Send). */
export function openNewChat() {
  router.push('/new');
}

/** Opens New chat; it then dictates, or makes the chat and opens the photo or file picker, once. */
export function newChatThen(then: ThenAction) {
  router.push({ pathname: '/new', params: { intent: handOff({ agent: null, prefill: null, then }) } });
}
