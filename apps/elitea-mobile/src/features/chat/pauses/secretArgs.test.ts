import { isSecretArg } from '@/features/chat/pauses/secretArgs';

it.each([
  ['password', 'x'],
  ['api_key', 'x'],
  ['githubToken', 'x'],
  ['headers', { Authorization: 'x' }],
  ['headers', '{"X-Api-Key": "x"}'],
  ['command', "curl -H 'Authorization: Bearer abcdefghijklmnop'"],
  ['url', 'https://ann:hunter2@example.com/'],
  ['steps', [{ env: { DB_PASSWORD: 'x' } }]],
])('hides %s', (name, value) => expect(isSecretArg(name, value)).toBe(true));

it.each([
  ['branch', 'main'],
  ['max_tokens', 500],
  ['summary', 'Reset the login page'],
  ['body', { title: 'Hello', labels: ['bug'] }],
  ['path', 'src/keys.ts'],
  ['password', ''],
  ['query', '{not json'],
])('shows %s', (name, value) => expect(isSecretArg(name, value)).toBe(false));
