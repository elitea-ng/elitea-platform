/**
 * package.json overrides css-select to 7.0.0, the first release that accepts domutils 4
 * (GHSA-67qx-9g9r-35qr and five more, fixed in domutils 4.1.0) and css-what 8
 * (GHSA-4x64-245j-54h4, GHSA-2xp8-p559-r942, GHSA-9j36-46c5-8qff). react-native-svg still
 * declares css-select ^5, and the new packages are ESM only. This runs react-native-svg's own
 * style inliner on them, so the override cannot break `SvgCss`/`SvgCssUri` unnoticed.
 */
import { selectAll } from 'css-select';
import { parse, type XmlAST } from 'react-native-svg';
import { inlineStyles } from 'react-native-svg/css';

// LocalSvg, behind the same entry, needs it only to read a bundled asset.
jest.mock('@react-native/assets-registry/registry', () => ({}), { virtual: true });

describe('css-select override', () => {
  it('selects over the default domutils adapter', () => {
    const leaf = { type: 'tag', name: 'path', attribs: { class: 'icon' }, children: [], parent: null as unknown };
    const root = { type: 'tag', name: 'svg', attribs: {}, children: [leaf], parent: null };
    leaf.parent = root;
    expect(selectAll('svg > path.icon', [root] as never)).toHaveLength(1);
  });

  it('inlines a style element through react-native-svg', () => {
    const xml =
      '<svg><style>.a{fill:red} g > .b{fill:blue} #z{stroke:green}</style>' +
      '<g><rect class="a" id="z"/><circle class="b"/></g></svg>';
    const styles: Record<string, unknown> = {};
    const collect = (node: XmlAST | string): void => {
      if (typeof node === 'string') return;
      if (node.style) styles[node.tag] = node.style;
      node.children.forEach(collect);
    };
    parse(xml, (ast) => {
      const inlined = inlineStyles(ast);
      collect(inlined);
      return inlined;
    });
    expect(styles).toEqual({ rect: { fill: 'red', stroke: 'green' }, circle: { fill: 'blue' } });
  });
});
