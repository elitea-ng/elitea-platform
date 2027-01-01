// The cases of fixtures/golden/governed-cases.json: inputs and what the port of
// the governed modes (governed.mjs) answers for them. Main's own tests hold the
// answers to the product, so a port that differs from Main fails there.
import { LIMITS, MAX_LIST_BYTES, MIN_DESCRIPTION_CHARS, PLACEHOLDER_WORDS, buildList, governedSpec, isWeakDescription, nothingFoundNote, rankByWords, sampleNames, searchTerms, shortRows, similarWords } from './governed.mjs';

const id = (n) => `00000000-0000-4000-8000-${String(n).padStart(12, '0')}`;
const LINE = 'Checks the purchase orders of one team and lists what is missing.';
const entry = (n, over = {}) => ({ id: id(n), kind: 'agent', name: `Agent ${String(n).padStart(3, '0')}`, tags: [], summary: LINE, trust: 'trusted', ...over });
/** Main's test makes the same entries from the count, so that the file stays small. */
const many = (count, over) => Array.from({ length: count }, (_, i) => entry(i + 1, over));

const MIXED = [
  entry(4, { kind: 'pipeline', name: 'Weekly  Report\n<Builder>', summary: `Builds "the" report\tof the week & ${'sends it to the team, '.repeat(9)}` }),
  entry(1, { name: 'Refund Desk' }),
  entry(2, { name: 'Refund Desk', trust: 'untrusted' }),
  entry(3, { name: 'Übersetzer', summary: 'Übersetzt Notizen für das Team ins Englische. 日本語も' }),
  entry(5, { kind: 'skill', name: 'tone-of-voice', summary: 'x' }),
  entry(6, { kind: 'toolkit', name: 'Support Jira', tags: ['jira'] }),
  entry(7, { name: '  ' }),
];

/** The most entries that still give a form, and one more. */
function edges(form) {
  let n = 1;
  while (buildList(many(n + 1)).form === form || buildList(many(n + 1)).form === 'lines') n++;
  return [n, n + 1];
}

function listCases() {
  const [lines, names] = edges('lines');
  const [lastNames, counts] = edges('names');
  return [
    ['mixed_entries', MIXED],
    ['no_entries', []],
    ['only_skills_and_toolkits', MIXED.filter((e) => e.kind === 'skill' || e.kind === 'toolkit')],
    ['weak_descriptions_are_counted', [entry(1), entry(2, { summary: '' }), entry(3, { summary: 'A new test agent for testing' }), entry(4, { name: 'The desk of the refunds', summary: 'the DESK of the refunds' })]],
    ['all_descriptions_weak', many(3, { summary: 'Helper' })],
    ['last_with_lines', [], lines],
    ['first_with_names_only', [], names],
    ['last_with_names_only', [], lastNames],
    ['first_with_counts', [], counts],
    ['counts_of_kinds', [...Array.from({ length: 9 }, (_, i) => entry(200 + i, { kind: 'pipeline', summary: '' })), entry(300, { kind: 'skill', name: 'tone-of-voice' })], 150],
  ];
}

const WEAK_CASES = [
  ['Desk', ''],
  ['Desk', 'Nineteen characters'],
  ['Desk', 'Exactly twenty chars'],
  ['The desk of the refunds', ' THE DESK OF THE REFUNDS '],
  ['Desk', 'This is just a simple test agent.'],
  ['Desk', 'This is just a simple refund agent.'],
  ['Desk', 'Перевіряє рахунки команди'],
  ['Desk', '-------------------------'],
];

const TERM_CASES = ['send mail', 'Classify INVOICES, classify!', 'CI/CD jira_sync', 'I need a report', 'a', 'перевірити рахунки', '報 告', '', "' OR 1=1; -- & | ! ( :*", '!!! ~', `${'x'.repeat(80)} ${Array.from({ length: 20 }, (_, i) => `word${i}`).join(' ')}`, 'Bericht über Lieferungen, Lieferungen und Prüfberichte'];

const ROW_CASES = [
  ['short_rows', [entry(1, { tags: ['a'], summary: 'reads\n<orders>' }), entry(2, { kind: 'pipeline', summary: '', trust: 'untrusted' })]],
  ['lines_are_cut_first', many(12, { kind: 'pipeline', name: 'Finance Purchase Orders Summariser', summary: 'reads\norders '.repeat(20) })],
  ['similar_words_are_marked', [entry(1, { summary: 'reads orders' }), entry(2, { similar: true }), entry(3, { summary: '', similar: true })]],
  ['the_mark_stays_when_lines_are_cut', many(12, { name: 'Finance Purchase Orders Summariser', summary: 'reads\norders '.repeat(20), similar: true })],
  ['then_rows_are_dropped', many(12, { name: '<'.repeat(120) })],
];

const NOTE_CASES = [
  ['no_item', 0, []],
  ['some_names', 3, ['Refund Desk', 'Weekly\nReport', 'Помічник із рахунками']],
  ['long_names_are_cut', 500, Array.from({ length: 20 }, (_, i) => `${i} ${'long name '.repeat(12)}`)],
  ['then_names_are_dropped', 500, Array.from({ length: 20 }, () => 'довга назва помічника '.repeat(6))],
];

const SPEC_CASES = [
  { name: 'Refund Desk', description: 'Reads <orders> & refunds "them".' },
  { name: `Long\n${'name '.repeat(30)}`, description: `é${'x'.repeat(1600)}` },
  { name: 'Escapes', description: '<'.repeat(1500) },
  { name: 'Empty', description: '' },
];

const found = (n, name, summary, tag = '', kind = 'agent') => entry(n, { name, summary, kind, tags: tag === '' ? [] : [tag] });
const SEARCH_ENTRIES = [
  found(1, 'Email Sender', ''),
  found(2, 'Invoice Checker', 'Helper'),
  found(3, 'Quarterly numbers', 'Compares CI/CD spending with the invoice of the vendor.', 'money', 'pipeline'),
  found(4, 'Zeta Translator', 'Translates a text.', 'language'),
  found(5, 'Alpha Translator', 'Translates a text.', 'language'),
  found(6, 'Refund Desk', 'Handles customer refund requests: the order, the refund window and the payment method.', 'refunds'),
  found(7, 'Refund Policy Writer', 'Writes the public refund policy page.', 'policy'),
  found(8, 'Помічник із рахунками', 'Перевіряє рахунки постачальників.'),
  found(9, 'Wareneingang', 'Prüft Lieferscheine und Rechnungsbeträge.'),
  found(10, 'Plan Reader', 'Lists the constraints of a plan and collects open points.'),
];
const SEARCH_REQUESTS = [
  ['words_in_any_order_and_inside_a_word', { query: 'send mail' }],
  ['the_name_weighs_more', { query: 'checker for an invoice' }],
  ['words_that_no_field_has', { query: 'I need something that checks invoices' }],
  ['a_tie_goes_to_the_name', { query: 'translator' }],
  ['a_tag', { query: 'money' }],
  ['punctuation_in_a_description', { query: 'ci cd' }],
  ['a_rare_word_weighs_more', { query: 'refund policy' }],
  ['another_language', { query: 'рахунок' }],
  ['no_word_at_all', { query: "!!! & | :* '" }],
  ['nothing_matches', { query: 'nothingmatches' }],
  ['a_tag_filter', { tags: [' LANGUAGE '] }],
  ['one_kind', { query: 'translator quarterly', kinds: ['pipeline'] }],
  ['a_toolkit_is_not_found', { kinds: ['toolkit'] }],
  ['similar_another_form_of_a_word', { query: 'translation' }],
  ['similar_a_compound', { query: 'Lieferung' }],
  ['similar_letters_that_are_not_ascii', { query: 'постачання' }],
  ['similar_comes_after_the_words', { query: 'refund payments invoicing' }],
  ['similar_a_rare_word_weighs_more', { query: 'lieferung translations' }],
  ['similar_five_letters_are_too_few', { query: 'colleague' }],
  ['similar_less_than_sixty_percent', { query: 'constructions' }],
  ['similar_keeps_the_filters', { query: 'translation', kinds: ['pipeline'] }],
  ['similar_is_not_needed', { query: 'refund translation', limit: 2 }],
  ['similar_fills_the_limit', { query: 'policy translation', limit: 2 }],
  ['limit_one', { query: 'refund', limit: 1 }],
];

export function governedCases() {
  return {
    format: 1,
    note: 'What Main answers in the modes after legacy, for fixed inputs. Written by tools/discovery-bench (bench.mjs golden --write); checked by TestWeakDescriptionMatchesBenchGolden, TestGovernedListMatchesBenchGolden and TestPostgresGovernedSearchMatchesBenchGolden.',
    limits: LIMITS,
    max_list_bytes: MAX_LIST_BYTES,
    weak: { min_characters: MIN_DESCRIPTION_CHARS, placeholder_words: PLACEHOLDER_WORDS, cases: WEAK_CASES.map(([name, description]) => ({ name, description, weak: isWeakDescription(name, description) })) },
    generated: { name: 'Agent %03d', id: '00000000-0000-4000-8000-%012d', kind: 'agent', summary: LINE, trust: 'trusted' },
    lists: listCases().map(([name, entries, generated = 0]) => {
      const list = buildList([...many(generated), ...entries]);
      return { name, generated, entries, expect: list === null ? null : { form: list.form, complete: list.complete, text: list.text } };
    }),
    terms: TERM_CASES.map((query) => ({ query, terms: searchTerms(query), whole: similarWords(query) })),
    rows: ROW_CASES.map(([name, entries]) => ({ name, entries, expect: shortRows(entries) })),
    notes: NOTE_CASES.map(([name, items, names]) => ({ name, items, names, note: nothingFoundNote({ total: items, names }) })),
    specs: SPEC_CASES.map((item) => ({ ...item, expect: governedSpec(item) })),
    search: {
      entries: SEARCH_ENTRIES,
      sample: { generated: 47, ...sampleNames([...SEARCH_ENTRIES, ...many(47)]) },
      cases: SEARCH_REQUESTS.map(([name, request]) => {
        const out = rankByWords(SEARCH_ENTRIES, request);
        return { name, request, expect: { names: out.entries.map((e) => e.name), total: out.total, similar: out.entries.filter((e) => e.similar).length } };
      }),
    },
  };
}
