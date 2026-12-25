#!/usr/bin/env node
// What each shipped language lacks, and a way to fill it.
//
//   node scripts/i18n-translations.mjs                         one line per language
//   node scripts/i18n-translations.mjs export <locale> <dir>   the missing texts, in parts
//   node scripts/i18n-translations.mjs import <locale> <dir>   the translations, checked
//
// Export writes `<dir>/<locale>/todo-NN.tsv` (number, key, English) and
// `glossary.tsv` (English, the word the language already uses). A translator
// writes `done-NN.tsv` beside it (number, translation). A line break inside a
// text is written `\n`. Import takes a part only when every line is there and
// every `{{placeholder}}` and `<0>` tag is unchanged, and changes no text the
// language already has.
import { mkdirSync, readFileSync, readdirSync, writeFileSync } from 'node:fs';
import { basename, dirname, join, relative } from 'node:path';
import { fileURLToPath } from 'node:url';

const appRoot = join(dirname(fileURLToPath(import.meta.url)), '..');
const PART_SIZE = 300;
const GLOSSARY_WORDS = 3;

const readJson = (path) => JSON.parse(readFileSync(path, 'utf8'));

/** Every English catalogue: `en.json`, `en.desktop.json`, a route's `en.chatCloud.json`. */
function englishCatalogues() {
  return readdirSync(join(appRoot, 'src'), { recursive: true })
    .map((path) => join(appRoot, 'src', path))
    .filter((path) => basename(dirname(path)) === 'i18n' && /^en(\.\w+)?\.json$/.test(basename(path)))
    .sort();
}

const inLocale = (englishPath, locale) => join(dirname(englishPath), basename(englishPath).replace(/^en/, locale));

function locales() {
  return readdirSync(join(appRoot, 'src/shared/i18n'))
    .filter((name) => /^[a-z]{2}(-[A-Z]{2})?\.json$/.test(name) && name !== 'en.json')
    .map((name) => name.replace('.json', ''));
}

/** The missing texts of a language, in catalogue order. */
function missing(locale) {
  return englishCatalogues().flatMap((path) => {
    const translated = readJson(inLocale(path, locale));
    return Object.entries(readJson(path))
      .filter(([key]) => !Object.hasOwn(translated, key))
      .map(([key, english]) => ({ path, key, english }));
  });
}

export function tokens(text) {
  return [...text.matchAll(/\{\{?\s*[^{}]+?\s*\}?\}|<\/?[0-9a-zA-Z]+\s*\/?>/g)]
    .map((match) => match[0].replace(/\s+/g, ''))
    .sort()
    .join('|');
}

const escape = (text) => text.replaceAll('\n', String.raw`\n`);
const unescape = (text) => text.replaceAll(String.raw`\n`, '\n');
const partName = (kind, index) => `${kind}-${String(index + 1).padStart(2, '0')}.tsv`;

function parts(entries) {
  return Array.from({ length: Math.ceil(entries.length / PART_SIZE) }, (_, index) =>
    entries.slice(index * PART_SIZE, (index + 1) * PART_SIZE),
  );
}

function exportLocale(locale, dir) {
  const out = join(dir, locale);
  mkdirSync(out, { recursive: true });
  const pieces = parts(missing(locale));
  pieces.forEach((piece, index) => {
    const lines = piece.map(({ key, english }, line) => `${line + 1}\t${key}\t${escape(english)}`);
    writeFileSync(join(out, partName('todo', index)), `${lines.join('\n')}\n`);
  });
  const words = new Map();
  for (const path of englishCatalogues()) {
    const translated = readJson(inLocale(path, locale));
    for (const [key, english] of Object.entries(readJson(path))) {
      const known = translated[key];
      if (known !== undefined && !words.has(english) && english.split(' ').length <= GLOSSARY_WORDS) words.set(english, known);
    }
  }
  writeFileSync(join(out, 'glossary.tsv'), `${[...words].map((pair) => pair.join('\t')).join('\n')}\n`);
  console.log(`${locale}: ${pieces.length} part(s) in ${out}`);
}

/** The translations of one part by line number, or the reasons it is refused. */
export function readPart(piece, text) {
  const done = new Map(
    text
      .split('\n')
      .filter((line) => line.trim() !== '')
      .map((line) => {
        const tab = line.indexOf('\t');
        return [line.slice(0, tab), unescape(line.slice(tab + 1).trim())];
      }),
  );
  const problems = piece.flatMap(({ key, english }, index) => {
    const value = done.get(String(index + 1));
    if (value === undefined || value === '') return [`line ${index + 1} (${key}): no translation`];
    if (tokens(value) !== tokens(english)) return [`line ${index + 1} (${key}): placeholders differ: ${tokens(english)} / ${tokens(value)}`];
    return [];
  });
  if (done.size !== piece.length) problems.push(`${done.size} lines for ${piece.length} texts`);
  return { done, problems };
}

function importLocale(locale, dir) {
  const added = new Map();
  let refused = 0;
  parts(missing(locale)).forEach((piece, index) => {
    const name = partName('done', index);
    const { done, problems } = readPart(piece, readFileSync(join(dir, locale, name), 'utf8'));
    for (const problem of problems) console.log(`${locale}/${name} ${problem}`);
    refused += problems.length;
    piece.forEach(({ path, key }, line) => {
      added.set(path, { ...added.get(path), [key]: done.get(String(line + 1)) });
    });
  });
  if (refused > 0) {
    console.log(`${locale}: nothing written, ${refused} problem(s)`);
    process.exitCode = 1;
    return;
  }
  for (const [path, entries] of added) {
    const target = inLocale(path, locale);
    const translated = { ...readJson(target), ...entries };
    // The order of the English file, so a later diff shows only what changed.
    const ordered = Object.fromEntries(Object.keys(readJson(path)).filter((key) => Object.hasOwn(translated, key)).map((key) => [key, translated[key]]));
    writeFileSync(target, `${JSON.stringify(ordered, null, 2)}\n`);
    console.log(`${relative(appRoot, target)}: ${Object.keys(entries).length} added`);
  }
}

function report() {
  const total = englishCatalogues().reduce((sum, path) => sum + Object.keys(readJson(path)).length, 0);
  for (const locale of locales()) console.log(`${locale}\t${missing(locale).length} of ${total} texts missing`);
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const [command, locale, dir] = process.argv.slice(2);
  if (command === undefined) report();
  else if (command === 'export' && dir !== undefined) exportLocale(locale, dir);
  else if (command === 'import' && dir !== undefined) importLocale(locale, dir);
  else {
    console.error('usage: i18n-translations.mjs [export|import <locale> <dir>]');
    process.exitCode = 2;
  }
}
