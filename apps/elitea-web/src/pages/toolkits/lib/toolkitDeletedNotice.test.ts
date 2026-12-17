import { describe, expect, it } from 'vitest';

import { deletedNoticeState } from './toolkitDeletedNotice';

describe('deletedNoticeState (issue 3958)', () => {
  it('names the deleted MCP or toolkit', () => {
    expect(deletedNoticeState('Ctx7', true)).toEqual({ toolkitDeletedNotice: 'The MCP "Ctx7" has been deleted.' });
    expect(deletedNoticeState('Jira', false)).toEqual({ toolkitDeletedNotice: 'The toolkit "Jira" has been deleted.' });
  });
});
