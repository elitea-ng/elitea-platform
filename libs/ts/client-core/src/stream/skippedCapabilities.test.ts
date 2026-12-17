import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

import { parseSkippedCapabilities, skippedCapabilityLine, withoutUncalledTools } from './skippedCapabilities';

const WIRE = {
  items: [
    { kind: 'toolkit', name: 'Jira', type: 'jira', reason_code: 'toolkit.credential_unavailable', reason: 'The credential of this toolkit was deleted.' },
    { kind: 'tool', name: 'artifact.index_data', reason_code: 'tool.unsupported', reason: 'not served' },
  ],
  more: 2,
};

describe('skipped capabilities', () => {
  it('parses the wire shape and words each line as web does', () => {
    const skipped = parseSkippedCapabilities(WIRE);
    assert.equal(skipped.more, 2);
    assert.deepEqual(skipped.items.map(skippedCapabilityLine), [
      'Toolkit Jira (jira): The credential of this toolkit was deleted.',
      'Tool artifact.index_data: not served.',
    ]);
  });

  it('names one left-out tool only when the reply called it (#4051)', () => {
    const skipped = parseSkippedCapabilities(WIRE);
    assert.deepEqual(withoutUncalledTools(skipped, []).items.map((item) => item.kind), ['toolkit']);
    assert.deepEqual(
      withoutUncalledTools(skipped, [{ name: 'index_data', toolkit: 'artifact' }]).items.map((item) => item.kind),
      ['toolkit', 'tool'],
    );
  });

  it('drops malformed entries', () => {
    assert.deepEqual(parseSkippedCapabilities({ items: [{ kind: 'nope', name: 'x', reason: 'y' }] }).items, []);
    assert.deepEqual(parseSkippedCapabilities('junk').items, []);
  });
});
