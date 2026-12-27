/**
 * A docs page that points at a setting uses the label the page shows (issue
 * 4788: the Configuration forms were renamed and the docs kept the old
 * names). Every bold menu path under Agent rules or Configuration, and under
 * the Settings of a page that carries settings, names a section and a field
 * that exist in the server's form texts. Released upgrade notes
 * (deployment/upgrade-*) keep the words of their day and are not read.
 */
import assert from 'node:assert/strict';
import { readdirSync, readFileSync, statSync } from 'node:fs';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';

import { menuPaths, problemWithPath, readSections } from './settings-labels.mjs';

const DOCS = new URL('../src/content/docs/', import.meta.url);

function pages(dir = DOCS) {
  const found = [];
  for (const name of readdirSync(dir)) {
    const url = new URL(name, dir);
    if (statSync(url).isDirectory()) found.push(...pages(new URL(`${name}/`, dir)));
    else if (/\.mdx?$/.test(name) && !name.startsWith('upgrade-')) found.push(url);
  }
  return found;
}

const sections = readSections();

describe('menu paths to settings', () => {
  it('reads the sections of the forms', () => {
    assert.ok(sections.length >= 45, `only ${sections.length} sections found`);
    assert.ok(sections.some((s) => s.title === 'Run caps' && s.fields.has('Longest run (seconds)')));
  });

  it('accepts a right path and refuses a wrong section or field', () => {
    assert.equal(problemWithPath(['Agent rules', 'Limits', 'Run caps', 'Longest run (seconds)'], sections), undefined);
    assert.equal(problemWithPath(['Configuration', 'Share links', 'Longest lifetime'], sections), undefined);
    assert.equal(problemWithPath(['Platform', 'Configuration'], sections), undefined);
    assert.equal(problemWithPath(['Security', 'Export'], sections), undefined);
    assert.match(problemWithPath(['Agent rules', 'Limits', 'Run Caps'], sections), /not a section/);
    assert.match(problemWithPath(['Agent rules', 'Limits', 'Run caps', 'Maximum Run Time (seconds)'], sections), /not a field/);
    assert.match(problemWithPath(['Configuration', 'Share links', 'Longest share-link lifetime'], sections), /not a field/);
  });

  it('finds the bold paths of a page and skips its front matter', () => {
    assert.deepEqual(menuPaths('---\ntitle: **A › B**\n---\nSee **Agent rules › Limits** and **Plain**.'), [['Agent rules', 'Limits']]);
  });

  it('is what every page of the docs writes', () => {
    const wrong = [];
    for (const url of pages()) {
      for (const path of menuPaths(readFileSync(url, 'utf8'))) {
        const problem = problemWithPath(path, sections);
        if (problem !== undefined) wrong.push(`${fileURLToPath(url).split('/docs/')[1]}: ${path.join(' › ')} (${problem})`);
      }
    }
    assert.deepEqual(wrong, []);
  });
});
