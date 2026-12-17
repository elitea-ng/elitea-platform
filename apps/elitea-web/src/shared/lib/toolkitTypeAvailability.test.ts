import { describe, expect, it } from 'vitest';

import { toolkitTypeUnavailableReason } from './toolkitTypeAvailability';

describe('toolkitTypeUnavailableReason (#3982)', () => {
  const catalogue = {
    wikis_query: { metadata: { hidden: true, unavailable: true, unavailable_reason: 'Not on this worker.' } },
    inventory_search: { metadata: { unavailable: true, unavailable_reason: '  ' } },
    github: { metadata: { label: 'GitHub' } },
    bare: {},
  };

  it("returns the server's reason for a type the catalogue marks unavailable", () => {
    expect(toolkitTypeUnavailableReason(catalogue, 'wikis_query')).toBe('Not on this worker.');
  });

  it('still gates a verdict that arrives without a sentence', () => {
    expect(toolkitTypeUnavailableReason(catalogue, 'inventory_search')).toBe('This toolkit is not available on this deployment.');
  });

  it.each([
    ['an available type', catalogue, 'github'],
    ['a type with no metadata', catalogue, 'bare'],
    ['a type the catalogue does not know', catalogue, 'wiki_query'],
    ['a catalogue that has not loaded', undefined, 'wikis_query'],
    ['a row with no type', catalogue, undefined],
  ])('never reads %s as unavailable', (_label, schemas, toolkitType) => {
    expect(toolkitTypeUnavailableReason(schemas, toolkitType)).toBeUndefined();
  });
});
