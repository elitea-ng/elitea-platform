/**
 * Source checks on the docs content, before a build (`npm run check`).
 * Links and heading anchors are checked on the built HTML instead
 * (scripts/check-dist.mjs), where every link a component renders exists too.
 */
import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { readdirSync, readFileSync, statSync } from 'node:fs';
import { join, relative } from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';

const ROOT = fileURLToPath(new URL('..', import.meta.url));
const CONTENT = join(ROOT, 'src/content/docs');
// The What's new entries: Markdown rendered into what-is-new.mdx (src/whats-new.ts).
const WHATS_NEW = join(ROOT, 'src/content/whats-new');
const SCREENSHOTS = join(ROOT, 'src/screenshots');
const MAX_SCREENSHOT_BYTES = 250 * 1024;

// The component contract: src/plugins/remark-docs-components.ts.
const COMPONENTS = new Set(
  [...readFileSync(join(ROOT, 'src/plugins/remark-docs-components.ts'), 'utf8').matchAll(/^  (\w+): '/gm)].map((m) => m[1]),
);

function walk(dir, ext = '.mdx') {
  return readdirSync(dir).flatMap((entry) => {
    const full = join(dir, entry);
    return statSync(full).isDirectory() ? walk(full, ext) : entry.endsWith(ext) ? [full] : [];
  });
}

function parse(file) {
  const source = readFileSync(file, 'utf8');
  const match = /^---\n([\s\S]*?)\n---\n?/.exec(source);
  const front = match?.[1] ?? '';
  const body = source.slice(match?.[0].length ?? 0);
  const prose = body.replace(/```[\s\S]*?```/g, '');
  const field = (name) => new RegExp(`^${name}:\\s*(.+)$`, 'm').exec(front)?.[1]?.trim();
  const slug = relative(CONTENT, file).replace(/\\/g, '/').replace(/\.mdx?$/, '');
  return {
    slug: slug === 'index' ? '' : slug,
    body,
    title: field('title'),
    description: field('description'),
    h1: [...prose.matchAll(/^#(?!#)\s+(.+)$/gm)].map((m) => m[1]),
    screenshots: [...prose.matchAll(/<Screenshot\s+[^>]*\bid=["']([^"']+)["']/g)].map((m) => m[1]),
    mermaid: [...body.matchAll(/^```mermaid\n([\s\S]*?)^```/gm)].map((m) => m[1]),
    components: new Set([...prose.replace(/`[^`\n]*`/g, '').matchAll(/<\/?([A-Z][A-Za-z0-9]*)\b/g)].map((m) => m[1])),
  };
}

const pages = walk(CONTENT).map(parse);
// The landing is a component, not a page: its screenshots count as referenced.
const landing = readFileSync(join(ROOT, 'src/components/Landing.astro'), 'utf8');
pages.find((p) => p.slug === '').screenshots.push(
  ...[...landing.matchAll(/<Screenshot\s+[^>]*\bid=["']([^"']+)["']/g)].map((m) => m[1]),
);
const entries = walk(WHATS_NEW, '.md').map(parse);

const navSlugs = readdirSync(join(ROOT, 'src/nav')).flatMap((file) =>
  [...readFileSync(join(ROOT, 'src/nav', file), 'utf8').matchAll(/slug: '([^']*)'/g)].map((m) => m[1]),
);
const manifestIds = new Set([...readFileSync(join(ROOT, 'shots.manifest.ts'), 'utf8').matchAll(/^\s+id: "([^"]+)"/gm)].map((m) => m[1]));
const screenshotFiles = readdirSync(SCREENSHOTS).filter((f) => f.endsWith('.webp'));

describe('docs content', () => {
  it('has pages', () => assert.ok(pages.length > 100, `only ${pages.length} pages found`));

  it('nav and content files are a bijection', () => {
    const files = new Set(pages.map((p) => p.slug));
    const nav = new Set(navSlugs);
    assert.deepEqual([...nav].filter((s) => !files.has(s)), [], 'nav slugs with no file');
    assert.deepEqual([...files].filter((s) => !nav.has(s)), [], 'files missing from the nav');
    assert.equal(navSlugs.length, nav.size, 'a slug is listed twice in the nav');
  });

  it('every page has a title and a description, and no H1 of its own', () => {
    for (const page of pages) {
      assert.ok(page.title, `${page.slug || 'index'}: no title`);
      assert.ok(page.description, `${page.slug || 'index'}: no description`);
      assert.deepEqual(page.h1, [], `${page.slug || 'index'}: the title is the H1`);
    }
  });

  it('every component used is part of the contract', () => {
    for (const page of pages) {
      const unknown = [...page.components].filter((name) => !COMPONENTS.has(name));
      assert.deepEqual(unknown, [], `${page.slug || 'index'} uses components outside the contract`);
    }
  });

  // The browser shows a diagram that does not parse as its source text, so
  // a syntax error would reach readers with every other check green.
  it('every mermaid diagram parses', async () => {
    const { default: mermaid } = await import('mermaid');
    const diagrams = [...pages, ...entries].flatMap((page) => page.mermaid.map((source) => ({ slug: page.slug, source })));
    assert.ok(diagrams.length > 0, 'no mermaid diagrams found: the fence pattern no longer matches');
    for (const { slug, source } of diagrams) {
      await assert.doesNotReject(mermaid.parse(source), `${slug}: a mermaid diagram does not parse`);
    }
  });

  // The entries' names, front matter and one-`## `-heading rule are
  // scripts/ci/check-whats-new.mjs's; this holds them to the page rules the
  // build relies on, in the docs job too.
  it("What's new entries: present, no H1, no components (plain Markdown)", () => {
    assert.ok(entries.length > 100, `only ${entries.length} What's new entries found`);
    for (const entry of entries) {
      assert.deepEqual(entry.h1, [], `${entry.slug}: an entry has no H1; its heading is "## "`);
      assert.deepEqual([...entry.components], [], `${entry.slug}: components do not render in a .md entry`);
    }
  });

  // ADR-0059 R4.9 (issue 2623): the six areas are the only navigation. The
  // upgrade note says the switch and the old navigation are gone, and the
  // admin pages no longer tell anyone to turn the switch on.
  it('the removed admin console areas switch has its upgrade note and no page names it', () => {
    const notes = readdirSync(join(ROOT, '../../docs/upgrading')).filter((f) => /^\d{4}-\d{2}-\d{2}-2623-/.test(f));
    assert.equal(notes.length, 1, `one upgrade note for issue 2623, found ${notes.join(', ') || 'none'}`);
    const note = readFileSync(join(ROOT, '../../docs/upgrading', notes[0]), 'utf8');
    assert.match(note, /admin_console_areas/);
    const overview = readFileSync(join(CONTENT, 'console/overview.mdx'), 'utf8');
    assert.match(overview, /^## Five work views$/m);
    for (const page of pages) {
      assert.doesNotMatch(
        page.body,
        /admin_console_areas|Administration console › Six labelled areas/,
        `${page.slug} still names the removed setting`,
      );
    }
    // A dated What's new entry may name the setting, as a record, only if it
    // says the setting was removed.
    for (const file of readdirSync(WHATS_NEW).filter((f) => f.endsWith('.md'))) {
      const text = readFileSync(join(WHATS_NEW, file), 'utf8');
      if (/Features › Administration console|admin_console_areas/.test(text)) {
        assert.match(text, /was removed/, `${file} tells readers to use the removed setting`);
      }
    }
  });

  it('every <Screenshot id> is in shots.manifest.ts', () => {
    for (const page of pages) {
      for (const id of page.screenshots) assert.ok(manifestIds.has(id), `${page.slug}: ${id} is not in shots.manifest.ts`);
    }
  });

  it('every committed screenshot is referenced and at most 250 KB', () => {
    const referenced = new Set(pages.flatMap((p) => p.screenshots));
    for (const file of screenshotFiles) {
      assert.ok(referenced.has(file.replace(/\.webp$/, '')), `${file} is referenced by no page`);
      const size = statSync(join(SCREENSHOTS, file)).size;
      assert.ok(size <= MAX_SCREENSHOT_BYTES, `${file} is ${size} bytes, over 250 KB`);
    }
  });

  // The pending register (scripts/screenshot-pending.json) names every
  // screenshot that does not show its subject, or does not exist yet.
  // Those ids render the pending placeholder. The list only shrinks:
  // retake the shot, commit the file, and remove the id in one change.
  const register = JSON.parse(readFileSync(join(ROOT, 'scripts/screenshot-pending.json'), 'utf8'));
  const pending = new Set(register.pending.map((entry) => entry.id));

  it('every pending screenshot is in the manifest and used by a page', () => {
    const referenced = new Set(pages.flatMap((p) => p.screenshots));
    for (const id of pending) {
      assert.ok(manifestIds.has(id), `${id} is pending but not in shots.manifest.ts`);
      assert.ok(referenced.has(id), `${id} is pending but no page uses it; remove it from the register`);
    }
  });

  it('a referenced screenshot with no file is on the pending register', () => {
    const files = new Set(screenshotFiles.map((f) => f.replace(/\.webp$/, '')));
    for (const page of pages) {
      for (const id of page.screenshots) {
        if (!files.has(id)) {
          assert.ok(pending.has(id), `${page.slug}: ${id} has no file and is not on the pending register`);
        }
      }
    }
  });

  // One image under two names means at least one caption is false.
  // The 2026-12-29 audit found 38 such files. A shared image is allowed
  // only where the register says both subjects are visible in it.
  it('no two live screenshots are the same image', () => {
    const shared = register.sharedImages.map((group) => new Set(group.ids));
    const byHash = new Map();
    for (const file of screenshotFiles) {
      const id = file.replace(/\.webp$/, '');
      if (pending.has(id)) continue;
      const hash = createHash('sha256').update(readFileSync(join(SCREENSHOTS, file))).digest('hex');
      byHash.set(hash, [...(byHash.get(hash) ?? []), id]);
    }
    for (const ids of byHash.values()) {
      if (ids.length < 2) continue;
      assert.ok(
        shared.some((group) => ids.every((id) => group.has(id))),
        `${ids.join(', ')} are the same image; retake all but one, or register why both subjects show`,
      );
    }
  });
});
