import { describe, expect, it } from 'vitest';

import { chatAddressId, chatPath, chatRoute, isAddressId, withoutChatProject } from './chatAddress';

const PROJECT = '3f2a6c1e-0d4b-4e55-9a77-1b2c3d4e5f60';
const OTHER_PROJECT = '8b1c2d3e-4a5b-4c6d-8e7f-901234567890';
const CHAT = '6f1c2d3e-4a5b-4c6d-8e7f-901234567890';

describe('the ids an address may hold', () => {
  it.each([
    [CHAT, true],
    [CHAT.toUpperCase(), true],
    ['3', false],
    ['17015', false],
    ['0', false],
    ['03', false],
    ['-3', false],
    ['3.5', false],
    ['3x', false],
    ['3f2a6c1e', false],
    [`${CHAT}0`, false],
    [`x${CHAT}`, false],
    ['archived', false],
    ['', false],
  ])('%s: %s', (value, expected) => {
    expect(isAddressId(value)).toBe(expected);
  });
});

describe('the address of a chat', () => {
  it('names the project and the chat', () => {
    expect(chatPath(PROJECT, { id: CHAT })).toBe(`/${PROJECT}/chat/${CHAT}`);
    expect(chatRoute(PROJECT, { id: CHAT })).toEqual({ to: '/$projectId/chat/$conversationId', params: { projectId: PROJECT, conversationId: CHAT } });
  });

  it('keeps the same chat in two projects apart', () => {
    expect(chatPath(PROJECT, CHAT)).not.toBe(chatPath(OTHER_PROJECT, CHAT));
  });

  it('takes the chat as an id alone', () => {
    expect(chatPath(PROJECT, CHAT)).toBe(`/${PROJECT}/chat/${CHAT}`);
  });

  it('uses the answer\'s uuid while the id is missing, and no project while none is', () => {
    expect(chatAddressId({ uuid: CHAT })).toBe(CHAT);
    expect(chatAddressId({ id: CHAT, uuid: null })).toBe(CHAT);
    expect(chatPath(null, CHAT)).toBe(`/chat/${CHAT}`);
    expect(chatRoute(undefined, CHAT)).toEqual({ to: '/chat/$conversationId', params: { conversationId: CHAT } });
  });

  it('leaves an old number out of the address: no project is named', () => {
    expect(chatPath('3', CHAT)).toBe(`/chat/${CHAT}`);
    expect(chatRoute('3', CHAT)).toEqual({ to: '/chat/$conversationId', params: { conversationId: CHAT } });
  });
});

describe('withoutChatProject', () => {
  it.each([
    [`/${PROJECT}/chat/${CHAT}`, `/chat/${CHAT}`],
    [`/${PROJECT}/chat/${CHAT}/`, `/chat/${CHAT}/`],
    [`/chat/${CHAT}`, `/chat/${CHAT}`],
    ['/3/chat/7', '/3/chat/7'],
    ['/chat', '/chat'],
    [`/agents/chat/${CHAT}`, `/agents/chat/${CHAT}`],
    [`/${PROJECT}/toolkits/all`, `/${PROJECT}/toolkits/all`],
  ])('%s is read as %s', (pathname, expected) => {
    expect(withoutChatProject(pathname)).toBe(expected);
  });
});
