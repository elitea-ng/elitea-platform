// Search recall in the first 8 rows, in a catalogue of 5,000 items. It needs no
// model: for items picked from the catalogue, the queries a model would write
// (the words of the need, or the name as a person remembers it) go through the
// port of the search of the mode (search.mjs, or governed.mjs), and the item must be among the first
// 8 rows. Items in another language are left out: the queries are English.
import { entryOf, generateCatalogue } from './catalogue.mjs';
import { generator, seedOf, shuffle } from './rng.mjs';
import { isGoverned, rankByWords } from './governed.mjs';
import { searchCapabilities } from './search.mjs';
import { share } from './stats.mjs';

export const RECALL_SIZE = 5000;
export const RECALL_ROWS = 8;
export const TARGETS = 60;

/** The queries for one item: its need in words, and its name as it is remembered (without the word "pipeline"). */
export function queriesOf(item) {
  const name = item.name.replace(/\s+Pipeline$/i, '').toLowerCase();
  const need = item.kind === 'toolkit' ? `${item.team ?? ''} ${item.toolkitType ?? ''}`.trim().toLowerCase().replace(/_/g, ' ') : `${item.task} ${item.domain} for ${String(item.team).toLowerCase()}`;
  return [{ style: 'need', text: need }, { style: 'name', text: name }];
}

/** The items the measure asks about: unique in the catalogue by their words, English, with a topic. */
export function targets(catalogue, { seed = 20261231, count = TARGETS } = {}) {
  const random = generator(seedOf(seed, 'recall'));
  const pool = catalogue.items.filter((i) => !i.anchor && i.language === 'en' && i.kind !== 'toolkit' && i.domain);
  const good = shuffle(random, pool.filter((i) => i.quality === 'good')).slice(0, count);
  const all = shuffle(random, pool).slice(0, count);
  return { good, all };
}

export function measureRecall({ seed = 20261231, size = RECALL_SIZE, count = TARGETS, mode = 'legacy' } = {}) {
  const catalogue = generateCatalogue({ seed, size });
  const entries = catalogue.items.map(entryOf);
  const { good, all } = targets(catalogue, { seed, count });
  const search = isGoverned(mode) ? (query) => rankByWords(entries, { query, limit: RECALL_ROWS }).entries : (query) => searchCapabilities(entries, { query, limit: RECALL_ROWS }).rows;
  const run = (set) => {
    const flags = [];
    const misses = [];
    for (const item of set) {
      for (const query of queriesOf(item)) {
        const found = search(query.text).some((row) => row.id === item.id);
        flags.push(found);
        if (!found) misses.push({ name: item.name, quality: item.quality, style: query.style });
      }
    }
    return { ...share(flags), misses };
  };
  const goodResult = run(good);
  const allResult = run(all);
  const byStyle = (result, style) => result.misses.filter((m) => m.style === style).length;
  return {
    search_recall_good: { n: goodResult.n, value: goodResult.value, interval: goodResult.interval, detail: `${goodResult.n} queries; missed ${byStyle(goodResult, 'need')} of the need-style and ${byStyle(goodResult, 'name')} of the name-style` },
    search_recall_all: { n: allResult.n, value: allResult.value, interval: allResult.interval, detail: `${allResult.n} queries; missed ${byStyle(allResult, 'need')} of the need-style and ${byStyle(allResult, 'name')} of the name-style` },
  };
}
