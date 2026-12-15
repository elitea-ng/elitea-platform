import { describe, expect, it } from 'vitest';

import {
  OPEN_IMAGE_POLICY,
  closedImagePolicy,
  imageAllowed,
  imagePolicyFromSettings,
  parseHostEntry,
  srcsetAddresses,
  srcsetAllowed,
  type ImagePolicy,
} from './imagePolicy';

const ORIGIN = 'https://elitea.example.org';

const policy = (hosts: readonly string[]): ImagePolicy => ({ mode: 'allowlist', origins: [ORIGIN, 'https://api.example.org'], hosts });

const LIST = policy(['images.example.com', '*.cdn.example.com', 'port.example.com:8443', '192.0.2.7', '::1', 'xn--bcher-kva.example']);

describe('imageAllowed', () => {
  it.each([
    ['an exact host', 'https://images.example.com/a.png', true],
    ['an exact host over http', 'http://images.example.com/a.png', true],
    ['an uppercase host', 'https://IMAGES.Example.COM/a.png', true],
    ['a trailing dot', 'https://images.example.com./a.png', true],
    ['a subdomain of a wildcard', 'https://a.cdn.example.com/a.png', true],
    ['a deeper subdomain of a wildcard', 'https://x.y.cdn.example.com/a.png', true],
    ['the wildcard domain itself', 'https://cdn.example.com/a.png', false],
    ['a look-alike suffix', 'https://evilcdn.example.com/a.png', false],
    ['a host not on the list', 'https://evil.example.net/a.png', false],
    ['a host that ends with an allowed one', 'https://notimages.example.com/a.png', false],
    ['an allowed host as a prefix of another', 'https://images.example.com.evil.example/a.png', false],
    ['userinfo naming an allowed host', 'https://images.example.com@evil.example.net/a.png', false],
    ['userinfo and password naming an allowed host', 'https://images.example.com:x@evil.example.net/a.png', false],
    ['userinfo on an allowed host', 'https://someone@images.example.com/a.png', true],
    ['a port the entry pins', 'https://port.example.com:8443/a.png', true],
    ['another port than the entry pins', 'https://port.example.com/a.png', false],
    ['an entry with no port allows any port', 'https://images.example.com:8080/a.png', true],
    ['an IPv4 literal written exactly', 'https://192.0.2.7/a.png', true],
    ['an IPv4 literal in another notation', 'https://3221225991/a.png', true],
    ['another IPv4 literal', 'https://192.0.2.8/a.png', false],
    ['an IPv6 literal', 'https://[::1]/a.png', true],
    ['an IPv6 literal in a longer form', 'https://[0:0:0:0:0:0:0:1]/a.png', true],
    ['an internationalised host in its Unicode form', 'https://bücher.example/a.png', true],
    ['a relative address', 'diagram.png', true],
    ['a root-relative artifact link', '/api/v2/artifacts/artifact/default/7/conv/a.png', true],
    ['a protocol-relative address to another host', '//evil.example.net/a.png', false],
    ['the page origin', `${ORIGIN}/a.png`, true],
    ['the API origin', 'https://api.example.org/a.png', true],
    ['the page host on another port', 'https://elitea.example.org:8443/a.png', false],
    ['a data image', 'data:image/png;base64,iVBORw0KGgo=', true],
    ['a data URI that is not an image', 'data:text/html;base64,PGgxPg==', false],
    ['a non-web scheme', 'ftp://images.example.com/a.png', false],
    ['an address that does not parse', 'https://[bad/a.png', false],
  ])('%s', (_name, src, expected) => {
    expect(imageAllowed(src, LIST)).toBe(expected);
  });

  it('never lets a wildcard match an IP address', () => {
    expect(imageAllowed('https://10.0.0.1/a.png', policy(['*.0.0.1']))).toBe(false);
  });

  it('allows everything in open mode', () => {
    expect(imageAllowed('https://evil.example.net/a.png', OPEN_IMAGE_POLICY)).toBe(true);
  });

  it('allows only the origins and data images while closed', () => {
    const closed = closedImagePolicy([ORIGIN]);
    expect(imageAllowed(`${ORIGIN}/a.png`, closed)).toBe(true);
    expect(imageAllowed('/a.png', closed)).toBe(true);
    expect(imageAllowed('data:image/gif;base64,R0lGOD', closed)).toBe(true);
    expect(imageAllowed('https://images.example.com/a.png', closed)).toBe(false);
  });
});

describe('srcsetAllowed', () => {
  it('needs every candidate to be allowed', () => {
    expect(srcsetAllowed('https://images.example.com/a.png 1x, /b.png 2x', LIST)).toBe(true);
    expect(srcsetAllowed('https://images.example.com/a.png 1x, https://evil.example.net/b.png 2x', LIST)).toBe(false);
  });

  it('reads a candidate after a comma with no space, as the browser does', () => {
    expect(srcsetAllowed('/ok.png 1x,https://evil.example.net/?q=SECRET 2x', LIST)).toBe(false);
    // No white space after the comma inside the address: the browser reads one same-origin address.
    expect(srcsetAddresses('/ok.png,https://evil.example.net/b.png 2x')).toEqual(['/ok.png,https://evil.example.net/b.png']);
    expect(srcsetAllowed('/a.png 1x,/b.png 2x', LIST)).toBe(true);
  });

  it('keeps a data: URI with its comma, and fails closed on a srcset with no address', () => {
    expect(srcsetAddresses('data:image/png;base64,AAAA 1x, /b.png 2x')).toEqual(['data:image/png;base64,AAAA', '/b.png']);
    expect(srcsetAllowed(' , ,', LIST)).toBe(false);
  });
});

describe('parseHostEntry', () => {
  it.each([
    ['images.example.com', { wildcard: false, host: 'images.example.com', port: '' }],
    ['Images.Example.com.', { wildcard: false, host: 'images.example.com', port: '' }],
    ['*.example.com', { wildcard: true, host: '.example.com', port: '' }],
    ['*.example.com.:8443', { wildcard: true, host: '.example.com', port: '8443' }],
    ['[::1]:8443', { wildcard: false, host: '::1', port: '8443' }],
    ['*.', null],
    ['a.*.example.com', null],
    ['host:port', null],
  ])('%s', (raw, expected) => {
    expect(parseHostEntry(raw)).toEqual(expected);
  });
});

describe('imagePolicyFromSettings', () => {
  it('is open only for an explicit open', () => {
    expect(imagePolicyFromSettings('open', [], [ORIGIN])).toEqual(OPEN_IMAGE_POLICY);
  });

  it('fails closed when the mode is missing or null (a server before the setting)', () => {
    const closed = { mode: 'allowlist', origins: [ORIGIN], hosts: [] };
    expect(imagePolicyFromSettings(undefined, undefined, [ORIGIN])).toEqual(closed);
    expect(imagePolicyFromSettings(null, null, [ORIGIN])).toEqual(closed);
    expect(imagePolicyFromSettings('', undefined, [ORIGIN])).toEqual(closed);
    expect(imagePolicyFromSettings('OPEN', undefined, [ORIGIN])).toEqual(closed);
  });

  it('reads allowlist, and a mode it does not know, as allowlist', () => {
    expect(imagePolicyFromSettings('allowlist', ['a.example'], [ORIGIN])).toEqual({ mode: 'allowlist', origins: [ORIGIN], hosts: ['a.example'] });
    expect(imagePolicyFromSettings('strict', undefined, [ORIGIN])).toEqual({ mode: 'allowlist', origins: [ORIGIN], hosts: [] });
  });
});
