import { describe, expect, it } from 'vitest';
import { calledToolsOf, parseSkippedCapabilities, skippedCapabilitiesOf, withoutUncalledTools } from './skippedCapabilities';
import { applyChatStreamFrame } from './chatStreamReducer';
import type { ChatStreamFrame } from './chatStreamFrame';
import type { ChatMessage } from './convertMessagesToChatHistory.types';

const toolkit = { kind: 'toolkit', name: 'wiki', type: 'confluence', reason_code: 'unsupported_toolkit_family', reason: 'not available yet' };
const wire = (items: readonly unknown[], more?: number) => ({ items, ...(more ? { more } : {}) });

describe('skipped capabilities', () => {
  it('parses, dedupes and drops malformed entries', () => {
    const parsed = parseSkippedCapabilities(wire([toolkit, toolkit, { kind: 'bogus', name: 'x', reason: 'r' }, { kind: 'toolkit', name: '', reason: 'r' }, null, 'x'], 3));
    expect(parsed).toEqual({ more: 3, items: [{ kind: 'toolkit', name: 'wiki', type: 'confluence', reasonCode: 'unsupported_toolkit_family', reason: 'not available yet' }] });
    expect(parseSkippedCapabilities(undefined).items).toEqual([]);
    expect(parseSkippedCapabilities([toolkit]).items).toEqual([]);
    expect(parseSkippedCapabilities(wire([toolkit], -4)).more).toBe(0);
  });

  // Review round 2: the worker's per-tool entry (`<toolkit>.<tool>`) was dropped.
  it('keeps the worker\'s tool entries', () => {
    const tool = { kind: 'tool', name: 'repo.create_file', type: 'github', reason_code: 'unsupported_tool_selection', reason: 'this tool is not available on this worker yet, so it was left out' };
    expect(parseSkippedCapabilities(wire([tool, toolkit], 69))).toEqual({
      more: 69,
      items: [
        { kind: 'tool', name: 'repo.create_file', type: 'github', reasonCode: 'unsupported_tool_selection', reason: 'this tool is not available on this worker yet, so it was left out' },
        { kind: 'toolkit', name: 'wiki', type: 'confluence', reasonCode: 'unsupported_toolkit_family', reason: 'not available yet' },
      ],
    });
    const many = Array.from({ length: 40 }, (_, index) => ({ ...tool, name: `repo.tool_${index}` }));
    expect(parseSkippedCapabilities(wire(many)).items).toHaveLength(32);
  });

  it('bounds the list', () => {
    const many = Array.from({ length: 80 }, (_, index) => ({ ...toolkit, name: `t${index}` }));
    expect(parseSkippedCapabilities(wire(many)).items).toHaveLength(32);
  });

  it('prefers the live final frame and falls back to the persisted copy', () => {
    expect(skippedCapabilitiesOf({ responseMetadata: { skipped_capabilities: wire([toolkit]) } }).items).toHaveLength(1);
    expect(skippedCapabilitiesOf({ skippedCapabilities: wire([toolkit]) }).items).toHaveLength(1);
    expect(skippedCapabilitiesOf({ responseMetadata: { thread_id: 't' } }).items).toEqual([]);
  });

  it('keeps the list on the message from agent_start and a pause, not only the final frame', () => {
    const base: ChatMessage = { id: 'm1', role: 'assistant', name: 'Agent', content: '', createdAt: '', isStreaming: true };
    const identity = { message_id: 'm1', stream_id: 's', question_id: 'q', sio_event: 'chat_predict', execution_generation: 'g' };
    const start = { ...identity, type: 'agent_start', response_metadata: { skipped_capabilities: wire([toolkit], 2) } } as ChatStreamFrame;
    const history = applyChatStreamFrame([base], start, {});
    expect(skippedCapabilitiesOf(history[0]!).more).toBe(2);
  });
});

describe('withoutUncalledTools (#3931)', () => {
  const entry = (name: string) => ({ kind: 'tool', name, type: 'github', reason_code: 'unsupported_tool_selection', reason: 'not ported' });
  const skipped = parseSkippedCapabilities({
    items: [
      { ...entry('any-bucket.index_data'), type: 'artifact' },
      entry('my-kit.create_file'),
      { kind: 'internal_tool', name: 'swarm', reason_code: 'internal_tool_unsupported', reason: 'not here' },
    ],
    more: 2,
  });
  const names = (calls: Parameters<typeof withoutUncalledTools>[1]) => withoutUncalledTools(skipped, calls).items.map((item) => item.name);

  it('drops every left-out tool of a turn that called none of them, and keeps the rest', () => {
    expect(names([])).toEqual(['swarm']);
    expect(withoutUncalledTools(skipped, []).more).toBe(2);
  });

  it('keeps a left-out tool the model asked for although nobody serves it', () => {
    expect(names([{ name: 'index_data' }])).toEqual(['any-bucket.index_data', 'swarm']);
  });

  it('does not take another toolkit’s tool of the same name for the left-out one', () => {
    expect(names([{ name: 'create_file', toolkit: 'other-kit' }])).toEqual(['swarm']);
    expect(names([{ name: 'other-kit__create_file', toolkit: 'other-kit' }])).toEqual(['swarm']);
  });

  it('matches a call by its toolkit and tool through the worker’s alias, digest and sanitizing', () => {
    expect(names([{ name: 'create_file', toolkit: 'my-kit' }])).toContain('my-kit.create_file');
    expect(names([{ name: 'my-kit__create_file', toolkit: 'my-kit' }])).toContain('my-kit.create_file');
    expect(names([{ name: 'my-kit__create_file__0a1b2c3d', toolkit: 'my-kit' }])).toContain('my-kit.create_file');
    expect(names([{ name: 'Create_File', toolkit: 'My Kit' }])).toEqual(['swarm']);
  });

  it('matches a dotted tool name and an entry the worker cut to 128 bytes', () => {
    const dotted = parseSkippedCapabilities({ items: [entry('kit.repos.list')] });
    expect(withoutUncalledTools(dotted, [{ name: 'repos.list', toolkit: 'kit' }]).items).toHaveLength(1);
    expect(withoutUncalledTools(dotted, [{ name: 'list', toolkit: 'kit' }]).items).toHaveLength(0);
    const longKit = 'k'.repeat(120);
    const cut = parseSkippedCapabilities({ items: [entry(`${longKit}.crea`)] });
    expect(withoutUncalledTools(cut, [{ name: 'create_file', toolkit: longKit }]).items).toHaveLength(1);
  });

  it('returns the same value when there is no tool entry to judge', () => {
    const none = parseSkippedCapabilities({ items: [{ kind: 'toolkit', name: 'wiki', reason: 'not here' }] });
    expect(withoutUncalledTools(none, [])).toBe(none);
  });
});

describe('calledToolsOf (#3931)', () => {
  it('reads tool actions by name and bound toolkit, never by original_name', () => {
    expect(calledToolsOf([
      { type: 'tool', name: 'create_file', original_name: 'index_data', toolMeta: { toolkit_name: 'my-kit' } },
      { type: 'llm', name: 'Thinking step' },
      { type: 'tool', name: 'index_data' },
    ], undefined)).toEqual([{ name: 'create_file', toolkit: 'my-kit' }, { name: 'index_data', toolkit: undefined }]);
  });

  it('reads the tool calls of a reloaded reply from its persisted trace', () => {
    const trace = {
      projectId: '00000001-0000-4000-8001-000000000000', conversationId: '00000002-0000-4000-8001-000000000000', messageGroupId: '00000003-0000-4000-8001-000000000000', failed: false,
      steps: [
        { kind: 'thinking_step', tool_name: 'x' },
        { kind: 'tool_call', tool_name: 'index_data', attrs: { metadata: { toolkit_name: 'any-bucket' } } },
      ],
    };
    expect(calledToolsOf([], trace)).toEqual([{ name: 'index_data', toolkit: 'any-bucket' }]);
  });
});
