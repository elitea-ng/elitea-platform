#!/usr/bin/env node
// What each shipped language lacks, and a way to fill it.
//
//   node scripts/i18n-translations.mjs                         one line per language
//   node scripts/i18n-translations.mjs export <locale> <dir>   the missing texts, in parts
//   node scripts/i18n-translations.mjs check <locale> <dir>    what is wrong with the translations
//   node scripts/i18n-translations.mjs import <locale> <dir>   check, then write them
//
// Export writes `<dir>/<locale>/todo-NN.tsv` (number, key, English) and
// `glossary.tsv` (English, the word the language already uses). A translator
// writes `done-NN.tsv` beside it (number, translation). A line break inside a
// text is written `\n`. Import takes a part only when every line is there and
// every `{{placeholder}}` and `<0>` tag is unchanged, and changes no text the
// language already has.
import { existsSync, mkdirSync, readFileSync, readdirSync, writeFileSync } from 'node:fs';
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
    const number = String(index + 1);
    const value = done.get(number);
    if (value === undefined || value === '') return [`line ${index + 1} (${key}): no translation`];
    if (tokens(value) !== tokens(english)) return [`line ${index + 1} (${key}): placeholders differ: ${tokens(english)} / ${tokens(value)}`];
    // A space at the end of the English joins the text to what follows it.
    done.set(number, `${/^\s*/.exec(english)[0]}${value}${/\s*$/.exec(english)[0]}`);
    return [];
  });
  if (done.size !== piece.length) problems.push(`${done.size} lines for ${piece.length} texts`);
  return { done, problems };
}

/** The texts a part asked for, as they were exported: English may have moved on since. */
function readTodo(text) {
  return text
    .split('\n')
    .filter((line) => line !== '')
    .map((line) => {
      const [, key, english] = line.split('\t');
      return { key, english: unescape(english) };
    });
}

/** Every translated part of a language, checked. A part not translated yet is a problem too. */
function readDone(locale, dir) {
  const added = {};
  let refused = 0;
  for (const name of readdirSync(join(dir, locale)).filter((file) => file.startsWith('todo-')).sort()) {
    const piece = readTodo(readFileSync(join(dir, locale, name), 'utf8'));
    const doneName = name.replace('todo-', 'done-');
    const file = join(dir, locale, doneName);
    const { done, problems } = existsSync(file) ? readPart(piece, readFileSync(file, 'utf8')) : { done: new Map(), problems: ['not translated yet'] };
    for (const problem of problems) console.log(`${locale}/${doneName} ${problem}`);
    refused += problems.length;
    piece.forEach(({ key, english }, line) => {
      added[key] = { english, translation: done.get(String(line + 1)) };
    });
  }
  console.log(`${locale}: ${refused} problem(s)`);
  if (refused > 0) process.exitCode = 1;
  return refused > 0 ? undefined : added;
}

function importLocale(locale, dir) {
  const added = readDone(locale, dir);
  if (added === undefined) return;
  for (const path of englishCatalogues()) {
    const target = inLocale(path, locale);
    const translated = readJson(target);
    // A text whose English changed after the export stays missing: its translation says the old thing.
    const fresh = Object.entries(readJson(path)).filter(([key, english]) => !Object.hasOwn(translated, key) && added[key]?.english === english);
    if (fresh.length === 0) continue;
    for (const [key] of fresh) translated[key] = added[key].translation;
    writeFileSync(target, `${JSON.stringify(translated, null, 2)}\n`);
    console.log(`${relative(appRoot, target)}: ${fresh.length} added`);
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
  else if (command === 'check' && dir !== undefined) readDone(locale, dir);
  else if (command === 'import' && dir !== undefined) importLocale(locale, dir);
  else {
    console.error('usage: i18n-translations.mjs [export|check|import <locale> <dir>]');
    process.exitCode = 2;
  }
}
