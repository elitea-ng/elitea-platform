/**
 * The wiki chat's two routes, joined (issue 3990): expand pushes the
 * full-height route with the conversation, "Dock beside the wiki" pushes the
 * reader with `?tab=ask`, a chosen session is pushed and a followed one
 * replaced, and Back returns to the layout before.
 */
import {
  RouterProvider,
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
} from '@tanstack/react-router';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it } from 'vitest';

import { pickParams } from '@/routes/-search/params';

import { useChatOpenOnLoad, useExpandWikiChat, useWikiChatPageRoute } from './useWikiChatRoute';

const T = '00000042-0000-4000-8001-000000000000';
const C91 = '00000091-0000-4000-8001-000000000000';
const C92 = '00000092-0000-4000-8001-000000000000';
const C93 = '00000093-0000-4000-8001-000000000000';

function Reader(): React.JSX.Element {
  const expand = useExpandWikiChat();
  const docked = useChatOpenOnLoad();
  return (
    <>
      <p data-testid="reader">{docked ? 'docked' : 'closed'}</p>
      <button type="button" onClick={() => { expand(T, C91); }}>expand</button>
      <button type="button" onClick={() => { expand(T, undefined); }}>expand new</button>
    </>
  );
}

function Ask(): React.JSX.Element {
  const route = useWikiChatPageRoute(T);
  return (
    <>
      <p data-testid="ask">{route.conversationId ?? 'none'}</p>
      <button type="button" onClick={() => { route.onConversationChange(C92, { replace: false }); }}>choose</button>
      <button type="button" onClick={() => { route.onConversationChange(C93, { replace: true }); }}>follow</button>
      <button type="button" onClick={route.onDock}>dock</button>
    </>
  );
}

/** The real routes' search schemas: they turn a JSON-parsed `91` back into the string the hooks read. */
function show(url: string) {
  const root = createRootRoute();
  const reader = createRoute({ getParentRoute: () => root, path: '/deepwiki/$toolkitId', validateSearch: pickParams('page', 'tab'), component: Reader });
  const ask = createRoute({ getParentRoute: () => root, path: '/deepwiki/$toolkitId/ask', validateSearch: pickParams('conversation', 'page'), component: Ask });
  const history = createMemoryHistory({ initialEntries: [url] });
  const router = createRouter({ routeTree: root.addChildren([reader, ask]), history });
  render(<RouterProvider router={router} />);
  return { router, history };
}

describe('the wiki chat routes', () => {
  it('expands to the full-height route with the conversation, and Back returns', async () => {
    const { router, history } = show('/deepwiki/00000042-0000-4000-8001-000000000000?page=architecture%2Frouter');
    await userEvent.setup().click(await screen.findByText('expand'));
    await waitFor(() => {
      expect(screen.getByTestId('ask')).toHaveTextContent(C91);
    });
    expect(router.state.location.pathname).toBe('/deepwiki/00000042-0000-4000-8001-000000000000/ask');
    // The reader's page rides along, for the way back.
    expect(router.state.location.search).toMatchObject({ page: 'architecture/router' });
    history.back();
    expect(await screen.findByTestId('reader')).toHaveTextContent('closed');
  });

  it('expands with no conversation when the chat has not saved one yet', async () => {
    show('/deepwiki/00000042-0000-4000-8001-000000000000');
    await userEvent.setup().click(await screen.findByText('expand new'));
    expect(await screen.findByTestId('ask')).toHaveTextContent('none');
  });

  it('pushes a chosen session, replaces a followed one, and docks back to the reader', async () => {
    const { router, history } = show(`/deepwiki/${T}/ask?conversation=${C91}&page=architecture%2Frouter`);
    const user = userEvent.setup();
    expect(await screen.findByTestId('ask')).toHaveTextContent(C91);
    await user.click(screen.getByText('choose'));
    await waitFor(() => {
      expect(screen.getByTestId('ask')).toHaveTextContent(C92);
    });
    await user.click(screen.getByText('follow'));
    await waitFor(() => {
      expect(screen.getByTestId('ask')).toHaveTextContent(C93);
    });
    // `follow` replaced `choose`'s entry: Back skips it to the first session.
    history.back();
    await waitFor(() => {
      expect(screen.getByTestId('ask')).toHaveTextContent(C91);
    });
    await user.click(screen.getByText('dock'));
    expect(await screen.findByTestId('reader')).toHaveTextContent('docked');
    expect(router.state.location.pathname).toBe('/deepwiki/00000042-0000-4000-8001-000000000000');
    // Back on the page the reader left, and `?tab=ask` is gone once read: a
    // reload after closing the chat must not open it again.
    expect(router.state.location.search).toMatchObject({ page: 'architecture/router' });
    await waitFor(() => {
      expect(router.state.location.search).not.toHaveProperty('tab', 'ask');
    });
    expect(screen.getByTestId('reader')).toHaveTextContent('docked');
  });
});
