/**
 * What an earlier version kept under a chat's number is found after the chat's
 * address changed to its GUID (issue 4458).
 */
import { useEffect } from 'react';

import { createMemoryHistory, createRootRouteWithContext, createRouter, RouterProvider } from '@tanstack/react-router';
import { render, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { useParticipantMemory, type RememberedParticipant } from './useParticipantMemory';

const KEY = 'ActiveConversationParticipantKey';
const PROJECT = '00000007-0000-4000-8001-000000000000';
const GUID = '3f2a0000-0000-4000-8000-000000000005';
const OTHER = '3f2a0000-0000-4000-8000-000000000006';

type Stored = Record<string, { cid: string | number; pid: string }[]>;
type Loaded = Parameters<typeof useParticipantMemory>[1];

const keep = (stored: Stored): void => localStorage.setItem(KEY, JSON.stringify(stored));
const kept = (): Stored => JSON.parse(localStorage.getItem(KEY) ?? '{}') as Stored;

/** Opens `conversationId` with `loaded` as the page's conversation; answers what the page recalls in its own effect. */
async function open(conversationId: string, loaded: Loaded): Promise<RememberedParticipant | undefined> {
  let recalled: RememberedParticipant | undefined;
  function Probe() {
    const { recall } = useParticipantMemory(conversationId, loaded);
    useEffect(() => {
      recalled = recall(conversationId);
    });
    return <span>open</span>;
  }
  const rootRoute = createRootRouteWithContext<{ auth: { getSelectedProjectId: () => string } }>()({ component: Probe });
  const router = createRouter({
    routeTree: rootRoute,
    history: createMemoryHistory({ initialEntries: ['/'] }),
    context: { auth: { getSelectedProjectId: () => PROJECT } },
  });
  render(<RouterProvider router={router} />);
  await waitFor(() => expect(recalled).toBeDefined());
  return recalled;
}

describe('the participant kept under a chat number', () => {
  beforeEach(() => localStorage.removeItem(KEY));
  afterEach(() => localStorage.removeItem(KEY));

  it('is recalled when the chat is loaded, and moves to the GUID', async () => {
    keep({ [PROJECT]: [{ cid: '5', pid: '135' }, { cid: '9', pid: '77' }], '8': [{ cid: '5', pid: '200' }] });
    expect(await open(GUID, { id: '5', uuid: GUID })).toMatchObject({ participantId: '135', isExplicitModel: false });
    // Another chat, and the chat with the same number in another project, are left alone.
    expect(kept()).toEqual({ [PROJECT]: [{ cid: GUID, pid: '135' }, { cid: '9', pid: '77' }], '8': [{ cid: '5', pid: '200' }] });
  });

  it('keeps the choice of the plain model', async () => {
    keep({ [PROJECT]: [{ cid: '5', pid: '__model__' }] });
    expect(await open(GUID, { id: '5', uuid: GUID })).toMatchObject({ isExplicitModel: true });
    expect(kept()).toEqual({ [PROJECT]: [{ cid: GUID, pid: '__model__' }] });
  });

  it('does not replace the choice made since, and drops the old one', async () => {
    keep({ [PROJECT]: [{ cid: '5', pid: '135' }, { cid: GUID, pid: '140' }] });
    expect(await open(GUID, { id: '5', uuid: GUID })).toMatchObject({ participantId: '140' });
    expect(kept()).toEqual({ [PROJECT]: [{ cid: GUID, pid: '140' }] });
  });

  it('waits for the chat of the address: another loaded chat gives nothing away', async () => {
    const before: Stored = { [PROJECT]: [{ cid: '5', pid: '135' }] };
    keep(before);
    expect(await open(OTHER, { id: '5', uuid: GUID })).toMatchObject({ participantId: '' });
    expect(await open(GUID, undefined)).toMatchObject({ participantId: '' });
    expect(kept()).toEqual(before);
  });
});
