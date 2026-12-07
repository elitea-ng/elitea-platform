/**
 * Image guard (ADR-0058 E3.11c, issue 2385): rendered markdown never loads a remote image. An image
 * address in model output is a way to carry data out (the fetch needs no tap), so the markdown
 * feature renders every image as a text chip (SafeRenderer) and no file under
 * src/features/markdown/ may import React Native's `Image` or `ImageBackground`, or anything from
 * `expo-image`. Type-only names (`ImageStyle`, `ImageSourcePropType`) are allowed. Test files are
 * not checked: they import `Image` to prove nothing calls it.
 */
declare const __dirname: string;
const fs = require('fs') as {
  readdirSync(path: string, options: { withFileTypes: true }): { name: string; isDirectory(): boolean }[];
  readFileSync(path: string, encoding: 'utf8'): string;
};
const path = require('path') as { join(...parts: string[]): string; relative(from: string, to: string): string };

const MARKDOWN = __dirname;
const FORBIDDEN_NAMES = ['Image', 'ImageBackground'];

function sources(dir: string): string[] {
  const out: string[] = [];
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      out.push(...sources(full));
    } else if (/\.(ts|tsx|js|jsx)$/.test(entry.name) && !/\.test\.(ts|tsx|js|jsx)$/.test(entry.name)) {
      out.push(full);
    }
  }
  return out;
}

/** Every import or require of `text`, as [module, imported names]. */
function imports(text: string): { from: string; names: string[] }[] {
  const out: { from: string; names: string[] }[] = [];
  const statement = /import\s+(type\s+)?([\s\S]*?)\s+from\s+['"]([^'"]+)['"]/g;
  for (const match of text.matchAll(statement)) {
    if (match[1]) continue; // `import type { ... }` brings no value
    const clause = match[2] ?? '';
    const names: string[] = [];
    const braces = /\{([\s\S]*?)\}/.exec(clause);
    if (braces) {
      for (const part of (braces[1] ?? '').split(',')) {
        const name = part.trim();
        if (name === '' || name.startsWith('type ')) continue;
        names.push(name.split(/\s+as\s+/)[0]!.trim());
      }
    }
    const outside = clause.replace(/\{[\s\S]*?\}/, '').replace(/,/g, ' ').trim();
    if (outside !== '') names.push(outside.startsWith('* as') ? '*' : outside.split(/\s+/)[0]!);
    out.push({ from: match[3] ?? '', names });
  }
  for (const match of text.matchAll(/require\(\s*['"]([^'"]+)['"]\s*\)/g)) {
    out.push({ from: match[1] ?? '', names: ['*'] });
  }
  for (const match of text.matchAll(/import\(\s*['"]([^'"]+)['"]\s*\)/g)) {
    out.push({ from: match[1] ?? '', names: ['*'] });
  }
  return out;
}

/** The offences of one source: a forbidden image import, or a namespace import of react-native used for one. */
function offences(text: string): string[] {
  const found: string[] = [];
  for (const { from, names } of imports(text)) {
    if (from === 'expo-image' || from.startsWith('expo-image/')) {
      found.push(`imports ${from}`);
    }
    if (from === 'react-native') {
      for (const name of names) {
        if (FORBIDDEN_NAMES.includes(name)) found.push(`imports ${name} from react-native`);
      }
    }
  }
  // A namespace or default import reaches the component without naming it in braces.
  if (/\b(?:RN|ReactNative)\.(?:Image|ImageBackground)\b/.test(text)) found.push('uses a react-native image component');
  if (/<(?:Image|ImageBackground)[\s/>]/.test(text)) found.push('renders an image element');
  return found;
}

describe('markdown never loads an image', () => {
  it('no markdown source imports or renders Image, ImageBackground or expo-image', () => {
    const files = sources(MARKDOWN);
    // The feature exists: a guard that reads no file proves nothing.
    expect(files.length).toBeGreaterThan(3);
    const found: string[] = [];
    for (const file of files) {
      for (const offence of offences(fs.readFileSync(file, 'utf8'))) {
        found.push(`${path.relative(MARKDOWN, file)}: ${offence}`);
      }
    }
    expect(found).toEqual([]);
  });

  it('catches every forbidden form', () => {
    expect(offences(`import { Image } from 'react-native';`)).not.toEqual([]);
    expect(offences(`import { Text, ImageBackground as Bg } from 'react-native';`)).not.toEqual([]);
    expect(offences(`import { Image as ExpoImage } from 'expo-image';`)).not.toEqual([]);
    expect(offences(`import ExpoImage from 'expo-image';`)).not.toEqual([]);
    expect(offences(`const { Image } = require('expo-image');`)).not.toEqual([]);
    expect(offences(`import * as RN from 'react-native';\nconst x = <RN.Image />;`)).not.toEqual([]);
    expect(offences(`const x = <Image source={{ uri }} />;`)).not.toEqual([]);
  });

  it('allows the type-only names the renderer needs', () => {
    expect(offences(`import { Text, type ImageStyle, type TextStyle } from 'react-native';`)).toEqual([]);
    expect(offences(`import type { ImageSourcePropType } from 'react-native';`)).toEqual([]);
    expect(offences(`// renders an image as a text chip\nconst chip = '[image]';`)).toEqual([]);
  });
});
