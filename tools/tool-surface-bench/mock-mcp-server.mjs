// A small MCP server with 120 tools, for the "agent with more than 100 MCP
// tools" group of the benchmark (ADR-0073, story 1). Tool `lookup_NNN` takes a
// `key` and answers `lookupValue(NNN, key)`, a value no model can guess, so the
// answer proves the tool was called with that key.
//
//   node tools/tool-surface-bench/mock-mcp-server.mjs --listen <host>:<port>
//
// It speaks the JSON-answering form of MCP over HTTP POST (initialize,
// tools/list, tools/call, ping) and keeps no state. Add it to the benchmark's
// `mcp-large` agent as an MCP server, with all its tools selected.
import { createHash } from 'node:crypto';
import { createServer } from 'node:http';
import { fileURLToPath } from 'node:url';
import { parseArgs } from 'node:util';

export const TOOL_COUNT = 120;

/** The value `lookup_NNN` answers for `key`. */
export function lookupValue(n, key) {
  return createHash('sha256').update(`${n}:${key}`).digest('hex').slice(0, 8);
}

const name = (n) => `lookup_${String(n).padStart(3, '0')}`;

export function toolList() {
  return Array.from({ length: TOOL_COUNT }, (_, i) => ({
    name: name(i + 1),
    description: `Look up the value that the registry holds under a key, in the shard numbered ${i + 1}.`,
    inputSchema: {
      type: 'object',
      properties: { key: { type: 'string', description: 'The key to look up.' } },
      required: ['key'],
      additionalProperties: false,
    },
  }));
}

function answer(request) {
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
      const n = Number(/^lookup_(\d{3})$/.exec(params?.name ?? '')?.[1]);
      const key = params?.arguments?.key;
      if (!(n >= 1 && n <= TOOL_COUNT) || typeof key !== 'string') return error(-32602, 'unknown tool or missing key');
      return result({ content: [{ type: 'text', text: lookupValue(n, key) }] });
    }
    default:
      return error(-32601, 'method not found');
  }
}

export function createMockServer() {
  return createServer((req, res) => {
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
      res.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify(answer(request)));
    });
  });
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const { values } = parseArgs({ options: { listen: { type: 'string' } } });
  const match = /^(.+):(\d+)$/.exec(values.listen ?? '');
  if (!match) {
    console.error('usage: node mock-mcp-server.mjs --listen <host>:<port>');
    process.exit(2);
  }
  createMockServer().listen(Number(match[2]), match[1], () => console.log(`${TOOL_COUNT} tools on ${values.listen}`));
}
