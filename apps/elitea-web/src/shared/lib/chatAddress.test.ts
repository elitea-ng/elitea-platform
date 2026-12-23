import { describe, expect, it } from 'vitest';

import { chatAddressId, chatPath, chatRoute, isAddressId, isWholeNumberId, withoutChatProject } from './chatAddress';

/** A GUID that starts with a digit: read with `parseInt` it is chat, or project, 3. */
const GUID = '3f2a6c1e-0d4b-4e55-9a77-1b2c3d4e5f60';

describe('the ids an address may hold', () => {
  it.each([
    ['3', true],
    ['17015', true],
    [GUID, true],
    [GUID.toUpperCase(), true],
    ['0', false],
    ['03', false],
    ['-3', false],
    ['3.5', false],
    ['3x', false],
    ['3f2a6c1e', false],
    [`${GUID}0`, false],
    [`x${GUID}`, false],
    ['archived', false],
    ['', false],
  ])('%s: %s', (value, expected) => {
    expect(isAddressId(value)).toBe(expected);
  });

  it('a GUID is not a number, whatever it starts with', () => {
    expect(isWholeNumberId(GUID)).toBe(false);
  });
});

describe('the address of a chat', () => {
  it('names the project and the GUID', () => {
    expect(chatPath(3, { id: 7, uuid: GUID })).toBe(`/3/chat/${GUID}`);
    expect(chatRoute('3', { id: '7', uuid: GUID })).toEqual({ to: '/$projectId/chat/$conversationId', params: { projectId: '3', conversationId: GUID } });
  });

  it('keeps two chats with one number in two projects apart', () => {
    expect(chatPath(3, { id: 7 })).not.toBe(chatPath(5, { id: 7 }));
  });

  it('takes a project GUID in the same form', () => {
    expect(chatPath(GUID, 7)).toBe(`/${GUID}/chat/7`);
  });

  it('uses the number while the GUID is not known, and no project while none is', () => {
    expect(chatAddressId({ id: 7, uuid: null })).toBe('7');
    expect(chatPath(null, 7)).toBe('/chat/7');
    expect(chatRoute(undefined, '7')).toEqual({ to: '/chat/$conversationId', params: { conversationId: '7' } });
  });
});

describe('withoutChatProject', () => {
  it.each([
    [`/3/chat/${GUID}`, `/chat/${GUID}`],
    [`/${GUID}/chat/7`, '/chat/7'],
    ['/chat/7', '/chat/7'],
    ['/chat', '/chat'],
    ['/agents/chat/7', '/agents/chat/7'],
    ['/3/toolkits/all', '/3/toolkits/all'],
  ])('%s is read as %s', (pathname, expected) => {
    expect(withoutChatProject(pathname)).toBe(expected);
  });
});
