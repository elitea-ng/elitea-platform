import { createRef } from 'react';
import { render } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import type { SvgIconComponent } from '../svg-icon.types';

/**
 * Table-driven smoke test for the whole icon set (unit S2, §3.7/§4.4 R-T8).
 *
 * Icon components are mechanical one-line re-exports (`export { default as
 * XxxIcon } from './svg/xxx.svg?react'`) generated from the 193 icons ported
 * from apps/elitea-ui/src/assets/**, plus `LogoMarkIcon` — the gradient brand
 * ORB, which that port did not carry over (the sidebar substituted the
 * wordmark for it and rendered an illegible smudge), plus the three brand
 * glyphs the toolkit-type catalogue needs (`GithubIcon`/`GitlabIcon`/
 * `ConfluenceIcon`) — the baseline keeps those as inline JSX under
 * `src/components/Icons/` rather than as files under `src/assets/`, which is
 * why the asset sweep missed them. Icons were added since; the first two
 * tests below hold each to its SVG and its name. Per-icon hand-written tests would be
 * pure boilerplate, so this file auto-discovers every sibling icon module via
 * `import.meta.glob` and asserts, for each one:
 *  - it renders an <svg> element (the vite-plugin-svgr transform produced a
 *    real component, not a broken/empty one);
 *  - it forwards a ref to that root <svg> element (svgrOptions.ref: true in
 *    vite.config.ts, typed by ../svg-react.d.ts);
 *  - it accepts arbitrary DOM props (className, aria-hidden) the way any
 *    <svg> would, since consumers style icons via className/props, not by
 *    editing the generated source.
 *
 * New icons need no test changes — the glob picks them up automatically.
 */
const modules = import.meta.glob<Record<string, SvgIconComponent>>('../*.tsx', { eager: true });
const moduleSources = import.meta.glob<string>('../*.tsx', { eager: true, query: '?raw', import: 'default' });
/** Paths only: the files are not loaded. */
const svgFiles = import.meta.glob('../svg/*.svg');

interface IconEntry {
  moduleId: string;
  name: string;
  Component: SvgIconComponent;
}

const icons: IconEntry[] = Object.entries(modules).flatMap(([moduleId, mod]) =>
  Object.entries(mod)
    .filter(([exportName]) => exportName !== 'default')
    .map(([name, Component]) => ({ moduleId, name, Component })),
);

describe('shared/ui/icons — full-set smoke test', () => {
  it('every SVG has one module and every module its own SVG', () => {
    // No count here: two PRs that each add an icon would conflict on it.
    const drawn = Object.entries(moduleSources).map(([moduleId, source]) => {
      const svgs = [...source.matchAll(/from '\.\/svg\/([\w-]+)\.svg\?react'/g)].map((match) => match[1]);
      return [moduleId.slice('../'.length, -'.tsx'.length), svgs];
    });
    const svgNames = Object.keys(svgFiles).map((path) => path.slice('../svg/'.length, -'.svg'.length));
    expect(svgNames.length).toBeGreaterThan(0);
    expect(drawn).toEqual(svgNames.map((name) => [name, [name]]));
  });

  it('every module has one export, named after its file', () => {
    // elitea/mui-icon makes the name in its message from the file name.
    const nameOf = (moduleId: string) =>
      moduleId
        .slice('../'.length, -'.tsx'.length)
        .split('-')
        .map((word) => word.charAt(0).toUpperCase() + word.slice(1))
        .join('');
    expect(icons.map(({ name }) => name)).toEqual(Object.keys(modules).map(nameOf));
  });

  it('every discovered export has a unique PascalCase "*Icon" name', () => {
    const names = icons.map((i) => i.name);
    expect(new Set(names).size).toBe(names.length);
    for (const name of names) {
      expect(name, name).toMatch(/^[A-Z][A-Za-z0-9]*Icon$/);
    }
  });

  it.each(icons.map((i): [string, IconEntry] => [i.name, i]))(
    '%s renders a root <svg>, forwards a ref to it, and spreads extra props',
    (_name, { Component }) => {
      const ref = createRef<SVGSVGElement>();
      const { container, unmount } = render(
        <Component ref={ref} className="probe-class" aria-hidden="true" data-testid="icon" />,
      );

      const svg = container.querySelector('svg');
      expect(svg).not.toBeNull();
      expect(svg?.tagName.toLowerCase()).toBe('svg');
      expect(svg?.getAttribute('class')).toContain('probe-class');
      expect(svg?.getAttribute('aria-hidden')).toBe('true');

      // ref forwarding (svgrOptions.ref: true)
      expect(ref.current).not.toBeNull();
      expect(ref.current).toBe(svg);

      unmount();
    },
  );

  it('every icon renders without throwing when given only a title (a11y usage)', () => {
    for (const { Component, name } of icons) {
      expect(() => {
        const { unmount } = render(<Component title={`${name} title`} />);
        unmount();
      }, name).not.toThrow();
    }
  });
});
