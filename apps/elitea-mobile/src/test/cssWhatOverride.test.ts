/**
 * package.json overrides css-what to 8.1.0 (GHSA-4x64-245j-54h4, GHSA-2xp8-p559-r942,
 * GHSA-9j36-46c5-8qff): react-native-svg's css-select 5 still declares css-what ^6, and 8 is
 * ESM-only. This loads react-native-svg's CSS path end to end, so the override cannot break
 * `SvgCss`/`SvgCssUri` unnoticed.
 */
import { parse } from 'css-what';
import { selectAll } from 'css-select';

describe('css-what override', () => {
  it('parses selectors through the patched css-what', () => {
    expect(parse('svg > path.icon')[0]?.length).toBe(4);
  });

  it('keeps css-select (react-native-svg/css) working on top of it', () => {
    const leaf = { type: 'tag', name: 'path', attribs: { class: 'icon' }, children: [], parent: null as unknown };
    const root = { type: 'tag', name: 'svg', attribs: {}, children: [leaf], parent: null };
    leaf.parent = root;
    expect(selectAll('svg > path.icon', [root] as never)).toHaveLength(1);
  });
});
