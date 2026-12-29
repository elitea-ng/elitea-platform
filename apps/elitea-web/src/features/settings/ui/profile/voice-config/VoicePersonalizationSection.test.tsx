/**
 * Regression coverage for two defects in the Settings > Profile > Voice
 * Personalization panel.
 *
 * 1. The panel resolved its "TTS model" from the UNSECTIONED model list.
 *    It called `useListModelsQuery({projectId, include_shared:true})`, whose
 *    fetcher sends no `section` at all, then took the first / default row of
 *    that mixed list. In a project that owns an LLM configuration and a TTS
 *    configuration, the LLM row won, so the voice request asked for the
 *    voices of an LLM and came back empty.
 *
 * 2. The browser-voice fallback was gated on `hasModelTTS`, so it was skipped
 *    exactly when the model voice list came back empty. The Voice dropdown
 *    then had nothing in it and Preview was a silent no-op. The voice route
 *    answers 501 for every project today (#466), so this is the normal case,
 *    not an edge case.
 */
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import CssBaseline from '@mui/material/CssBaseline';
import { ThemeProvider } from '@mui/material/styles';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { SocketClientContext } from '@/shared/api/socket/client';
import { createTestSocketClient } from '@/shared/api/socket/testing';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';

import { server } from '../../../../../test/setup';

import { VOICE_SPEED_MARKS, VOICE_VOLUME_MARKS } from './voiceConfig.helpers';
import { expectBox, role } from '../../../__tests__/settingsRules';
import { VoicePersonalizationSection } from './VoicePersonalizationSection';

const BASE = '/api/v2';
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

function renderPanel(): void {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const socket = createTestSocketClient();
  render(
    <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
      <CssBaseline />
      <QueryClientProvider client={queryClient}>
        <SocketClientContext.Provider value={socket}>
          <VoicePersonalizationSection projectId={'00000001-0000-4000-8001-000000000000'} />
        </SocketClientContext.Provider>
      </QueryClientProvider>
    </ThemeProvider>,
  );
}

/** Reports every model-catalogue URL the panel requested. */
function captureModelRequests(): string[] {
  const requested: string[] = [];
  server.use(
    http.get(`${BASE}/configurations/models/00000001-0000-4000-8001-000000000000`, ({ request }) => {
      requested.push(request.url);
      const section = new URL(request.url).searchParams.get('section');
      // The backend answers the section it was asked for. With no `section`
      // the caller gets the mixed catalogue, LLM row first — the defect.
      const items = section === 'tts'
        ? [{ name: 'azure-tts', project_id: '00000001-0000-4000-8001-000000000000', default: true }]
        : [{ name: 'gpt-4o', project_id: '00000001-0000-4000-8001-000000000000', default: true }];
      return HttpResponse.json({ items, total: items.length });
    }),
  );
  return requested;
}

/** Serves the voice list for `modelName`; every other model gets an empty list. Reports every voice URL requested. */
function serveVoices(modelName: string, voices: readonly { id: string; name: string }[]): string[] {
  const requested: string[] = [];
  server.use(
    http.get(`${BASE}/configurations/tts_voices/00000001-0000-4000-8001-000000000000`, ({ request }) => {
      requested.push(request.url);
      const asked = new URL(request.url).searchParams.get('model_name');
      return HttpResponse.json({ voices: asked === modelName ? voices : [] });
    }),
  );
  return requested;
}

// jsdom ships no Web Speech API. Installed once for the whole file, not per
// test: React's unmount cleanup runs inside `afterEach` and reads
// `window.speechSynthesis` again, so a per-test teardown of the stub throws.
Object.defineProperty(window, 'speechSynthesis', {
  configurable: true,
  value: {
    getVoices: () => [{ name: 'Daniel', localService: true }],
    addEventListener: () => {},
    removeEventListener: () => {},
    speak: () => {},
  },
});

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
});

afterEach(() => {
  resetGeneratedClient();
});

describe('VoicePersonalizationSection', () => {
  it('asks the model catalogue for the tts section, so an LLM cannot be picked as the TTS model', async () => {
    const requested = captureModelRequests();
    const voiceRequests = serveVoices('azure-tts', [{ id: 'v1', name: 'Aria' }]);

    renderPanel();

    await waitFor(() => expect(requested.length).toBeGreaterThan(0));
    expect(requested[0]).toContain('section=tts');
    await waitFor(() => expect(voiceRequests.length).toBeGreaterThan(0));

    // "Aria" is only reachable when the panel asked for `azure-tts`, the TTS
    // row. The LLM row (`gpt-4o`) resolves to an empty voice list.
    const user = userEvent.setup();
    await user.click(await screen.findByRole('combobox'));
    expect(await screen.findByRole('option', { name: 'Aria' })).toBeInTheDocument();
  });

  it('falls back to the browser voices when the model voice list resolves empty', async () => {
    captureModelRequests();
    // The live route answers 501 / an empty list for every project (#466).
    const voiceRequests = serveVoices('nothing-matches', []);

    renderPanel();

    // The select unmounts while the voice list is in flight, so settle the
    // network before querying it.
    await waitFor(() => expect(voiceRequests.length).toBeGreaterThan(0));

    // Before the fix `hasModelTTS` stayed true, so the browser voices were
    // never offered and the Voice select never rendered at all.
    const user = userEvent.setup();
    await user.click(await screen.findByRole('combobox'));
    expect(await screen.findByRole('option', { name: 'Daniel' })).toBeInTheDocument();
  });

  it('pulls the first and last mark label of each slider inside the rail', async () => {
    // The rule is written on the `markLabel` SLOT and picked out by the
    // slot's own `data-index`, because reaching down from the slider root
    // names a MUI internal class (R-T6, theme-gate check 4). A slot that
    // stops accepting `sx`, or an `sx` that lands at a losing specificity,
    // leaves both end labels on MUI's default `translateX(-50%)` and they
    // overhang the column — which no other assertion here would notice.
    captureModelRequests();
    serveVoices('nothing-matches', []);

    renderPanel();

    // `aria-hidden` narrows the `data-index` set to the mark LABELS: the
    // tick marks and the thumb carry `data-index` too, and both sit on
    // MUI's own `translate(-50%, -50%)`.
    const labels = await waitFor(() => {
      const found = Array.from(document.querySelectorAll<HTMLElement>('[data-index][aria-hidden="true"]'));
      expect(found.length).toBe(VOICE_SPEED_MARKS.length + VOICE_VOLUME_MARKS.length);
      return found;
    });
    const labelled = (text: string): HTMLElement => {
      const found = labels.filter((node) => node.textContent === text);
      expect(found).toHaveLength(1);
      return found[0] as HTMLElement;
    };

    // Speed runs 0.5x..2x, volume 0%..100%. Each row's OWN ends move; the
    // marks between them keep MUI's centring.
    expect(window.getComputedStyle(labelled('0.5x')).transform).toBe('translateX(0)');
    expect(window.getComputedStyle(labelled('2x')).transform).toBe('translateX(-100%)');
    expect(window.getComputedStyle(labelled('0%')).transform).toBe('translateX(0)');
    expect(window.getComputedStyle(labelled('100%')).transform).toBe('translateX(-100%)');
    expect(window.getComputedStyle(labelled('1x')).transform).toBe('translateX(-50%)');
    expect(window.getComputedStyle(labelled('50%')).transform).toBe('translateX(-50%)');
  });

  describe('Preview with a model voice', () => {
    interface PlayedAudio {
      readonly decoded: ArrayBuffer[];
      started: number;
      volume: number | null;
    }

    /** jsdom ships no Web Audio. A stub that records what was decoded and played, and ends playback at once. */
    function stubAudioContext(decodeFails = false): PlayedAudio {
      const played: PlayedAudio = { decoded: [], started: 0, volume: null };
      class FakeAudioContext {
        readonly destination = {};
        decodeAudioData(audio: ArrayBuffer): Promise<object> {
          played.decoded.push(audio);
          return decodeFails ? Promise.reject(new DOMException('bad audio', 'EncodingError')) : Promise.resolve({});
        }
        createGain() {
          const gain = { value: 1 };
          return {
            gain,
            connect: () => {
              played.volume = gain.value;
            },
          };
        }
        createBufferSource() {
          const source = {
            buffer: null as unknown,
            onended: null as null | (() => void),
            connect: () => undefined,
            start: () => {
              played.started += 1;
              queueMicrotask(() => source.onended?.());
            },
          };
          return source;
        }
        close(): Promise<void> {
          return Promise.resolve();
        }
      }
      vi.stubGlobal('AudioContext', FakeAudioContext);
      return played;
    }

    afterEach(() => {
      vi.unstubAllGlobals();
    });

    it('plays the model voice over HTTPS instead of doing nothing', async () => {
      captureModelRequests();
      const voiceRequests = serveVoices('azure-tts', [{ id: 'v1', name: 'Aria' }]);
      const speech: Array<{ body: unknown; project: string | null }> = [];
      server.use(
        http.post('*/llm/v1/audio/speech', async ({ request }) => {
          speech.push({ body: await request.json(), project: request.headers.get('X-Project-Id') });
          return new HttpResponse(new Uint8Array([1, 2, 3]), { status: 200, headers: { 'Content-Type': 'audio/mpeg' } });
        }),
      );
      const played = stubAudioContext();

      renderPanel();
      await waitFor(() => expect(voiceRequests.length).toBeGreaterThan(0));
      await screen.findByRole('combobox');

      const user = userEvent.setup();
      await user.click(screen.getByTestId('voice-preview-button'));

      await waitFor(() => expect(played.started).toBe(1));
      expect(speech).toHaveLength(1);
      expect(speech[0]?.project).toBe('00000001-0000-4000-8001-000000000000');
      const body = speech[0]?.body as { model?: unknown; input?: unknown } | undefined;
      expect(body?.model).toBe('azure-tts');
      expect(typeof body?.input).toBe('string');
      expect(new Uint8Array(played.decoded[0] ?? new ArrayBuffer(0))).toEqual(new Uint8Array([1, 2, 3]));
      expect(screen.queryByTestId('voice-preview-error')).toBeNull();
    });

    it('says why the preview failed when the speech route refuses it', async () => {
      captureModelRequests();
      const voiceRequests = serveVoices('azure-tts', [{ id: 'v1', name: 'Aria' }]);
      server.use(
        http.post('*/llm/v1/audio/speech', () =>
          HttpResponse.json({ error: { code: 'unsupported_operation' } }, { status: 501 }),
        ),
      );
      const played = stubAudioContext();

      renderPanel();
      await waitFor(() => expect(voiceRequests.length).toBeGreaterThan(0));
      await screen.findByRole('combobox');

      const user = userEvent.setup();
      await user.click(screen.getByTestId('voice-preview-button'));

      expect(await screen.findByTestId('voice-preview-error')).toHaveTextContent(
        'The speech model is not available. Check the AI configuration.',
      );
      expectBox(screen.getByTestId('voice-preview-error'), { color: role('danger') });
      expect(played.started).toBe(0);
    });
  });
});
