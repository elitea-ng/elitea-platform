import { countUnreadChats, unreadBadgeText } from '@/features/chats/useUnreadChatCount';

describe('the Chats tab badge', () => {
  it('counts the chats holding an unread answer, and not the ones still running', () => {
    expect(countUnreadChats([{ unread: true }, { unread: true, activity: { state: 'running' } }, { unread: false }, {}, { unread: true, activity: { state: 'needs_you' } }])).toBe(2);
  });

  it('shows nothing at zero and 99+ past ninety-nine', () => {
    expect(unreadBadgeText(0)).toBeUndefined();
    expect(unreadBadgeText(3)).toBe('3');
    expect(unreadBadgeText(99)).toBe('99');
    expect(unreadBadgeText(100)).toBe('99+');
  });
});
