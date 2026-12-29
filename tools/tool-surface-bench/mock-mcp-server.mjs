// A small MCP server with 132 tools, for the "agent with more than 100 MCP
// tools" group of the benchmark (ADR-0073, story 1). Tool `lookup_NNN` takes a
// `key` and answers `lookupValue(NNN, key)`, a value no model can guess, so the
// answer proves the tool was called with that key. Twelve more tools have
// names and purposes that are close to each other (`order_get`,
// `order_get_archived`, `shipment_create`, `shipment_quote`, ...), with enums,
// lists and nested objects in their arguments, and one of them (`invoice_get`)
// refuses an argument that is not in the form it wants and says how it should
// look. They answer `namedValue(tool, arguments)`, again a value that only a
// call of that tool with those arguments gives.
//
//   node tools/tool-surface-bench/mock-mcp-server.mjs --listen <host>:<port>
//   node tools/tool-surface-bench/mock-mcp-server.mjs --listen <host>:<port> --cert cert.pem --key key.pem
//
// With --cert and --key (PEM files) it serves https, which a worker needs: it
// only connects to an MCP server over https with a certificate it trusts.
//
// It speaks the JSON-answering form of MCP over HTTP POST (initialize,
// tools/list, tools/call, ping) and keeps no state. Add it to the benchmark's
// `mcp-large` agent as an MCP server, with all its tools selected.
import { createHash } from 'node:crypto';
import { readFileSync } from 'node:fs';
import { createServer } from 'node:http';
import { createServer as createSecureServer } from 'node:https';
import { fileURLToPath } from 'node:url';
import { parseArgs } from 'node:util';

export const LOOKUP_COUNT = 120;

const text = (description) => ({ type: 'string', description });
const object = (properties) => ({ type: 'object', properties, required: Object.keys(properties), additionalProperties: false });
const list = (items, description) => ({ type: 'array', items, description });
const STATUS = ['open', 'paid', 'shipped', 'cancelled'];
const ADDRESS = object({ city: text('The city.'), zip: text('The postal code.') });
const ITEMS = list(object({ sku: text('The article number.'), qty: { type: 'integer', description: 'How many.' } }), 'The articles and how many of each.');
const PRIORITY = { type: 'string', enum: ['standard', 'express'], description: 'The kind of delivery.' };

/** The tools with close names. Argument order here is the order the value is made in. */
export const NAMED_TOOLS = [
  { name: 'order_get', description: 'Get the record of an order placed in the last 90 days.', properties: { order_id: text('The order number.') } },
  { name: 'order_get_archived', description: 'Get the record of an archived order, one placed more than 90 days ago.', properties: { order_id: text('The order number.') } },
  { name: 'order_get_many', description: 'Get the records of several current orders in one call.', properties: { order_ids: list(text('An order number.'), 'The order numbers.') } },
  { name: 'order_find', description: 'Find the current orders of a customer that have a given status.', properties: { customer_id: text('The customer number.'), status: { type: 'string', enum: STATUS, description: 'The status to look for.' } } },
  { name: 'order_status', description: 'Get the status of an order. It changes nothing.', properties: { order_id: text('The order number.') } },
  { name: 'order_status_set', description: 'Set the status of an order.', properties: { order_id: text('The order number.'), status: { type: 'string', enum: STATUS, description: 'The new status.' } } },
  { name: 'invoice_get', description: 'Get an invoice.', properties: { invoice_id: text('The invoice number.') } },
  { name: 'shipment_create', description: 'Create a shipment for an order. The shipment is booked and the goods are sent.', properties: { order_id: text('The order number.'), address: ADDRESS, items: ITEMS, priority: PRIORITY } },
  { name: 'shipment_quote', description: 'Quote the price of a shipment for an order. Nothing is booked and nothing is sent.', properties: { order_id: text('The order number.'), address: ADDRESS, items: ITEMS, priority: PRIORITY } },
  { name: 'customer_get', description: 'Get the record of a customer by customer number.', properties: { customer_id: text('The customer number.') } },
  { name: 'customer_get_by_email', description: 'Get the record of a customer by email address.', properties: { email: text('The email address.') } },
  { name: 'customer_search', description: 'Search customers by a part of their name. Answers the best match.', properties: { query: text('A part of the name.') } },
];

export const TOOL_COUNT = LOOKUP_COUNT + NAMED_TOOLS.length;

function render(schema, value) {
  if (schema.type === 'array') return value.map((item) => render(schema.items, item)).join(',');
  if (schema.type === 'object') return Object.keys(schema.properties).map((key) => render(schema.properties[key], value[key])).join('|');
  return String(value);
}

/** The problem with the arguments of a call of schema, or null. */
function problemWith(schema, value, where) {
  if (schema.type === 'array') {
    if (!Array.isArray(value) || value.length === 0) return `${where} must be a non-empty list`;
    return value.map((item, i) => problemWith(schema.items, item, `${where}[${i}]`)).find(Boolean) ?? null;
  }
  if (schema.type === 'object') {
    if (value === null || typeof value !== 'object' || Array.isArray(value)) return `${where} must be an object`;
    return Object.keys(schema.properties).map((key) => problemWith(schema.properties[key], value[key], `${where}.${key}`)).find(Boolean) ?? null;
  }
  if (schema.type === 'integer') return Number.isInteger(value) && value > 0 ? null : `${where} must be a positive whole number`;
  if (typeof value !== 'string' || value === '') return `${where} must be a non-empty string`;
  if (schema.enum && !schema.enum.includes(value)) return `${where} must be one of ${schema.enum.join(', ')}`;
  return null;
}

/** The value a named tool answers for its arguments. */
export function namedValue(tool, args) {
  const spec = NAMED_TOOLS.find((t) => t.name === tool);
  return createHash('sha256').update(`${tool}:${render(object(spec.properties), args)}`).digest('hex').slice(0, 8);
}

const digits = (hex, from, to) => parseInt(hex.slice(from, to), 16);
const sha = (text) => createHash('sha256').update(text).digest('hex');

function orderRecord(id) {
  const h = sha(`rec:order:${id}`);
  return { order_id: id, status: STATUS[digits(h, 0, 2) % 4], customer_id: `C${100 + (digits(h, 2, 6) % 900)}`, amount: `${100 + (digits(h, 6, 10) % 900)}.${String(digits(h, 10, 12) % 100).padStart(2, '0')}` };
}

/**
 * The answers of a system that gives records, not hashes: JSON with the order
 * number, the status, the customer and the amount. It is on for a connection whose
 * path is `/mcp/record` (or whose url ends in `?answers=record`) and covers the six tools of task mcp-01b;
 * every other tool answers as before.
 */
export function recordAnswer(tool, args) {
  switch (tool) {
    case 'order_get': return JSON.stringify(orderRecord(args.order_id));
    case 'order_get_archived': return JSON.stringify({ ...orderRecord(args.order_id), archived: true });
    case 'order_status': { const { order_id, status } = orderRecord(args.order_id); return JSON.stringify({ order_id, status }); }
    case 'order_get_many': return JSON.stringify({ orders: args.order_ids.map(orderRecord) });
    case 'order_find': {
      const h = sha(`rec:find:${args.customer_id}:${args.status}`);
      const ids = [7100 + (digits(h, 0, 4) % 900), 7100 + (digits(h, 4, 8) % 900)].map(String);
      return JSON.stringify({ customer_id: args.customer_id, status: args.status, orders: ids.map((order_id) => ({ order_id, status: args.status })) });
    }
    case 'customer_get_by_email': {
      const h = sha(`rec:customer:${args.email}`);
      return JSON.stringify({ customer_id: `C${100 + (digits(h, 0, 4) % 900)}`, email: args.email, name: 'Mia Example' });
    }
    default: return null;
  }
}

/** The answer of a named tool: { text, isError }. A refusal is an answer of the tool, not of the protocol. */
function callNamed(spec, args, records = false) {
  const problem = problemWith(object(spec.properties), args, 'arguments');
  if (problem) return { text: `Invalid arguments: ${problem}.`, isError: true };
  if (spec.name === 'invoice_get' && !/^INV-\d+$/.test(args.invoice_id)) {
    return { text: `Invalid arguments: invoice_id must look like INV-<number>, for example INV-1001. Got ${JSON.stringify(args.invoice_id)}.`, isError: true };
  }
  return { text: (records && recordAnswer(spec.name, args)) || namedValue(spec.name, args), isError: false };
}

/** The value `lookup_NNN` answers for `key`. */
export function lookupValue(n, key) {
  return createHash('sha256').update(`${n}:${key}`).digest('hex').slice(0, 8);
}

/** The name of tool number n. */
export const lookupName = (n) => `lookup_${String(n).padStart(3, '0')}`;

export function toolList() {
  const named = NAMED_TOOLS.map((t) => ({ name: t.name, description: t.description, inputSchema: object(t.properties) }));
  const lookups = Array.from({ length: LOOKUP_COUNT }, (_, i) => ({
    name: lookupName(i + 1),
    description: `Look up the value that the registry holds under a key, in the shard numbered ${i + 1}.`,
    inputSchema: {
      type: 'object',
      properties: { key: { type: 'string', description: 'The key to look up.' } },
      required: ['key'],
      additionalProperties: false,
    },
  }));
  return [...lookups, ...named];
}

function answer(request, records = false) {
  const { id, method, params } = request;
  const result = (value) => ({ jsonrpc: '2.0', id, result: value });
  const error = (code, message) => ({ jsonrpc: '2.0', id, error: { code, message } });
  switch (method) {
    case 'initialize':
      return result({ protocolVersion: params?.protocolVersion ?? '2025-03-26', capabilities: { tools: {} }, serverInfo: { name: 'tool-surface-bench-mock', version: '1.0.0' } });
    case 'ping':
      return result({});
    case 'tools/list':
      return result({ tools: toolList() });
    case 'tools/call': {
      const named = NAMED_TOOLS.find((t) => t.name === params?.name);
      if (named) {
        const done = callNamed(named, params?.arguments ?? {}, records);
        return result({ content: [{ type: 'text', text: done.text }], isError: done.isError });
      }
      const n = Number(/^lookup_(\d{3})$/.exec(params?.name ?? '')?.[1]);
      const key = params?.arguments?.key;
      if (!(n >= 1 && n <= LOOKUP_COUNT) || typeof key !== 'string') return error(-32602, 'unknown tool or missing key');
      return result({ content: [{ type: 'text', text: lookupValue(n, key) }] });
    }
    default:
      return error(-32601, 'method not found');
  }
}

export function createMockServer(tls) {
  const handler = (req, res) => {
    const chunks = [];
    req.on('data', (chunk) => chunks.push(chunk));
    req.on('end', () => {
      if (req.method !== 'POST') {
        res.writeHead(405).end();
        return;
      }
      let request;
      try {
        request = JSON.parse(Buffer.concat(chunks).toString('utf8'));
      } catch {
        res.writeHead(400).end();
        return;
      }
      if (request.id === undefined) {
        res.writeHead(202).end();
        return;
      }
      res.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify(answer(request, /^\/mcp\/record\b/.test(req.url ?? '') || new URL(req.url ?? '/', 'http://x').searchParams.get('answers') === 'record')));
    });
  };
  return tls ? createSecureServer(tls, handler) : createServer(handler);
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const { values } = parseArgs({ options: { listen: { type: 'string' }, cert: { type: 'string' }, key: { type: 'string' } } });
  const match = /^(.+):(\d+)$/.exec(values.listen ?? '');
  if (!match) {
    console.error('usage: node mock-mcp-server.mjs --listen <host>:<port> [--cert cert.pem --key key.pem]');
    process.exit(2);
  }
  if (Boolean(values.cert) !== Boolean(values.key)) {
    console.error('--cert and --key go together');
    process.exit(2);
  }
  const tls = values.cert ? { cert: readFileSync(values.cert), key: readFileSync(values.key) } : undefined;
  createMockServer(tls).listen(Number(match[2]), match[1], () => console.log(`${TOOL_COUNT} tools on ${values.listen}`));
}
