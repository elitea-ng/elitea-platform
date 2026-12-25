/**
 * The two lookups the create depends on, over the payload shapes the details
 * read actually answers.
 *
 * The behaviour of the whole hook — the read, the create body it sends and the
 * transcript re-render — is stated at the composition root
 * (`./chatCanvasGaps.test.tsx`), because that is the only place a control, a
 * range and a request can be observed as one gesture. What is here is the part
 * a route test would only reach by accident: which ROW a selection resolves to
 * once one answer holds several text items.
 */
import { describe, expect, it } from 'vitest';

import { createdCanvasEditPayload, findGroup, findSelectedItem } from './useCanvasCreation';

const textItem = (id: string, content: string) => ({ id, item_type: 'text_message', item_details: { content } });

describe('findGroup', () => {
  const groups = [
    { id: '00000900-0000-4000-8001-000000000000', uuid: 'group-user-1', message_items: [] },
    { id: '00000901-0000-4000-8001-000000000000', uuid: 'group-answer-1', message_items: [] },
  ];

  it('matches on the uuid the transcript names a group by', () => {
    expect(findGroup(groups, 'group-answer-1')?.id).toBe('00000901-0000-4000-8001-000000000000');
  });

  it('also matches on the row id, for a read that states no uuid', () => {
    expect(findGroup(groups, '00000901-0000-4000-8001-000000000000')?.id).toBe('00000901-0000-4000-8001-000000000000');
  });

  it('answers nothing rather than the first group when the id is unknown', () => {
    expect(findGroup(groups, 'group-answer-9')).toBeUndefined();
  });
});

describe('findSelectedItem', () => {
  it('picks the item that actually holds the words, not the first text item', () => {
    const group = { id: '00000901-0000-4000-8001-000000000000', message_items: [textItem('00000001-0000-4000-8001-000000000000', 'before the block'), textItem('00000003-0000-4000-8001-000000000000', 'after the block')] };
    expect(findSelectedItem(group, 'after', undefined)?.id).toBe('00000003-0000-4000-8001-000000000000');
  });

  it('uses the row id only to break a tie between two items that both hold them', () => {
    const group = { id: '00000901-0000-4000-8001-000000000000', message_items: [textItem('00000001-0000-4000-8001-000000000000', 'the same words'), textItem('00000003-0000-4000-8001-000000000000', 'the same words')] };
    expect(findSelectedItem(group, 'same words', '00000003-0000-4000-8001-000000000000')?.id).toBe('00000003-0000-4000-8001-000000000000');
    // …and an id that no longer names one of them does not veto the match: an
    // earlier create rewrites the very item a transcript row was rendered from.
    expect(findSelectedItem(group, 'same words', '00000099-0000-4000-8001-000000000000')?.id).toBe('00000001-0000-4000-8001-000000000000');
  });

  it('ignores a canvas item, which the create route cannot split', () => {
    const group = {
      id: '00000901-0000-4000-8001-000000000000',
      message_items: [{ id: '00000002-0000-4000-8001-000000000000', item_type: 'canvas_message', item_details: { content: 'carve me' } }, textItem('00000003-0000-4000-8001-000000000000', 'not here')],
    };
    expect(findSelectedItem(group, 'carve me', undefined)).toBeUndefined();
  });

  it('answers nothing for an empty selection', () => {
    const group = { id: '00000901-0000-4000-8001-000000000000', message_items: [textItem('00000001-0000-4000-8001-000000000000', 'anything')] };
    expect(findSelectedItem(group, '   ', undefined)).toBeUndefined();
  });
});

describe('createdCanvasEditPayload', () => {
  it('opens the canvas the create named, with the carved text when the route echoes no top-level content', () => {
    expect(createdCanvasEditPayload({ uuid: 'canvas-1' }, '# Memo', true)).toEqual({
      rawData: '# Memo',
      codeBlock: '# Memo',
      language: 'document',
      isBlock: true,
      canvasId: 'canvas-1',
      viewOnly: false,
    });
  });

  it('prefers content the route did echo, and opens a non-document canvas as markdown code', () => {
    expect(createdCanvasEditPayload({ uuid: 'canvas-2', content: 'stored' }, 'selected', false)).toMatchObject({
      codeBlock: 'stored',
      language: 'markdown',
    });
  });

  it('opens nothing for a create that named no canvas', () => {
    expect(createdCanvasEditPayload({ uuid: '' }, 'text', true)).toBeUndefined();
  });
});
