import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { screen, waitFor } from '@testing-library/react';
import { HttpResponse, delay, http } from 'msw';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { Markdown } from '@/shared/ui/Markdown';
import { renderWithQueryAndTheme } from '@/test/renderWithQueryAndTheme';
import { server } from '@/test/setup';

import { ImagePolicyBoundary, deploymentOrigins } from './ImagePolicyBoundary';

const SETTINGS = '/api/v2/elitea_core/platform_settings/prompt_lib';

const SOURCE = [
  '![remote](https://images.example.com/a.png)',
  `![own](${window.location.origin}/own.png)`,
  '![data](data:image/png;base64,iVBORw0KGgo=)',
].join(' ');

function renderMarkdown(enabled = true) {
  return renderWithQueryAndTheme(
    <ImagePolicyBoundary enabled={enabled}>
      <div data-testid="md">
        <Markdown>{SOURCE}</Markdown>
      </div>
    </ImagePolicyBoundary>,
  );
}

const srcs = (): (string | null)[] => Array.from(screen.getByTestId('md').querySelectorAll('img')).map((img) => img.getAttribute('src'));

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
});

afterEach(() => {
  resetGeneratedClient();
});

describe('ImagePolicyBoundary', () => {
  it('renders only same-origin and data: images before the settings load, then the listed host', async () => {
    server.use(
      http.get(SETTINGS, async () => {
        await delay(50);
        return HttpResponse.json({ markdown_image_mode: 'allowlist', markdown_image_hosts: ['images.example.com'] });
      }),
    );
    renderMarkdown();
    expect(srcs()).toEqual([`${window.location.origin}/own.png`, 'data:image/png;base64,iVBORw0KGgo=']);
    expect(screen.getByRole('link', { name: 'remote' })).toBeInTheDocument();
    await waitFor(() => expect(srcs()).toContain('https://images.example.com/a.png'));
  });

  it('keeps an unlisted host a link under allowlist', async () => {
    server.use(http.get(SETTINGS, () => HttpResponse.json({ markdown_image_mode: 'allowlist', markdown_image_hosts: ['other.example.com'] })));
    renderMarkdown();
    await waitFor(() => expect(srcs()).toHaveLength(2));
    expect(screen.getByRole('link', { name: 'remote' })).toHaveAttribute('href', 'https://images.example.com/a.png');
  });

  it('renders every image once the settings say open', async () => {
    server.use(http.get(SETTINGS, () => HttpResponse.json({ markdown_image_mode: 'open', markdown_image_hosts: [] })));
    renderMarkdown();
    await waitFor(() => expect(srcs()).toHaveLength(3));
  });

  it('fails closed when the server sends no mode, a null mode or a mode it does not know', async () => {
    for (const body of [{}, { markdown_image_mode: null }, { markdown_image_mode: 'wide-open' }]) {
      let answered = false;
      server.use(
        http.get(SETTINGS, () => {
          answered = true;
          return HttpResponse.json({ ...body, markdown_image_hosts: [] });
        }),
      );
      const { unmount } = renderMarkdown();
      // The loading state is closed too, so wait for the answer to be applied before asserting.
      await waitFor(() => expect(answered).toBe(true));
      await delay(100);
      expect(srcs()).toHaveLength(2);
      expect(screen.getByRole('link', { name: 'remote' })).toBeInTheDocument();
      unmount();
    }
  });

  it('stays closed when the settings read fails', async () => {
    let answered = false;
    server.use(
      http.get(SETTINGS, () => {
        answered = true;
        return HttpResponse.json({ error: 'boom' }, { status: 500 });
      }),
    );
    renderMarkdown();
    await waitFor(() => expect(answered).toBe(true));
    await delay(100);
    expect(srcs()).toHaveLength(2);
    expect(screen.getByRole('link', { name: 'remote' })).toBeInTheDocument();
  });

  it('stays closed with no session (the settings are not read)', () => {
    renderMarkdown(false);
    expect(srcs()).toHaveLength(2);
  });
});

describe('deploymentOrigins', () => {
  it('adds the API origin when it is another one', () => {
    expect(deploymentOrigins('https://app.example', 'https://api.example/api/v2')).toEqual(['https://app.example', 'https://api.example']);
  });

  it('keeps one origin for a relative API URL', () => {
    expect(deploymentOrigins('https://app.example', '/api/v2')).toEqual(['https://app.example']);
    expect(deploymentOrigins('https://app.example', undefined)).toEqual(['https://app.example']);
  });
});
