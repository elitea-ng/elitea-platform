import { fireEvent, render, screen } from '@testing-library/react-native';
import * as Clipboard from 'expo-clipboard';

import { BLOCKED_NOTICE_HEADLINES, BLOCKED_NOTICE_KINDS, type BlockedNoticeKind } from '@elitea/client-core/stream';

import { fetchGuardrailNotices, NO_RUN_NOTICES, type RunNotices } from '@/api/queries/guardrailNotices';
import { CAP_ASK_ADMIN, capLabel, kindOfFailureCode } from '@/features/chat/blockedNotice';
import { COPY_REFERENCE, referenceLine } from '@/features/chat/BlockedNoticeRows';
import type { Frame } from '@/features/chat/frames';
import { BLOCKED_STOPPED } from '@/features/chat/guardrailNotice';
import { GuardrailNoticeRows, LiveReply } from '@/features/chat/ThreadRows';
import type { LiveTurn } from '@/features/chat/turnController';
import { INITIAL_TURN, reduceTurn } from '@/features/chat/turnReducer';
import { readGuardrailNotices, turnNotices, type TurnGuardrailNotices } from '@/features/chat/useGuardrailNotices';
import { sampleLive } from '@/features/designGallery/chatFixtures';
import { blockedNoticeWireByKind } from '@/test/blockedNoticeExamples';
import { FAKE_ORIGIN, fakeServer, type FakeServer } from '@/test/fakeServer';
import { selectableTexts } from '@/test/selectable';
import { __resetSessionForTests, setCredential, setSession } from '@/state/session';
import { gid } from '@/test/ids';

jest.mock('expo-secure-store', () => require('@/test/fakeSecureStore').fakeSecureStoreModule());
jest.mock('expo-clipboard', () => ({ setStringAsync: jest.fn(async () => true) }));

/**
 * One journey per blocked notice kind on mobile (ADR-0058 E6.6 #2426): the
 * kind's contract example (v2.yaml `BlockedNotice*`) drives the turn reducer
 * through its failure, the notice shows at once, then the notices route,
 * served by the fake server, answers with the example and the reference
 * appears, selectable, with a copy action. Markers planted in the old notice
 * fields and in the failure text must never be rendered.
 */

const MARKERS = ['DETECTOR-MARKER-7f3a', 'LABEL-MARKER-c21e', 'ENTRY-MARKER-90bd', 'SCORE-0.9137'];

/** An old notice whose entry, detector and labels are markers (a server that still sends them). */
const plantedOldNotice = (kind: string) => ({
  kind, stage: 'input', action: 'block', guardrail: MARKERS[2], detector: MARKERS[0],
  labels: [MARKERS[1], MARKERS[3]], requests: 1, first_seen_at: '2026-12-06T10:00:00Z',
});

const WIRE = blockedNoticeWireByKind();

function wireOf(kind: BlockedNoticeKind): Record<string, unknown> {
  const wire = WIRE.get(kind);
  if (wire === undefined) throw new Error(`v2.yaml has no BlockedNotice example of kind ${kind}`);
  return wire;
}

/** The frame notice carries no reference: the refusal's signal does not exist yet when it is written. */
function withoutReference(wire: Record<string, unknown>): Record<string, unknown> {
  const { reference: _reference, ...rest } = wire;
  return rest;
}

/** The failure that ends a turn of this kind, as the server sends it. */
function failureFrame(kind: BlockedNoticeKind): Frame {
  const leak = `${MARKERS[0]} ${MARKERS[1]}`;
  switch (kind) {
    case 'cap_reached':
      return { kind: 'failed', failure: { code: 'CAP_REACHED', cap: 'max_tool_calls', safe_message: leak, retryable: false } };
    case 'budget_exceeded':
      return { kind: 'failed', failure: { code: 'MEMBER_BUDGET_EXHAUSTED', safe_message: leak, retryable: false } };
    default:
      return { kind: 'node', node: { type: 'error', content: leak, response_metadata: { blocked_notice: withoutReference(wireOf(kind)) } } };
  }
}

function liveFailed(frame: Frame): LiveTurn {
  const base = sampleLive('thinking');
  const turn = reduceTurn({ ...INITIAL_TURN, phase: 'streaming' }, frame);
  return {
    ...base,
    settled: true,
    failure: 'turn',
    execution: { executionId: 'run-1', eventsPath: '/executions/run-1/events', responseMessageId: null, created: true },
    turn,
  };
}

async function readRoute(server: FakeServer): Promise<RunNotices> {
  return readGuardrailNotices(gid(7), 'run-1', new AbortController().signal, (projectId, runId, _client, signal) =>
    fetchGuardrailNotices(projectId, runId, server.client, signal, 0),
  );
}

async function draw(found: TurnGuardrailNotices | null) {
  if (found === null) throw new Error('expected notices');
  return render(<GuardrailNoticeRows notices={found.notices} blocked={found.blocked} cap={found.cap ?? null} />);
}

function headlineOf(kind: BlockedNoticeKind, wire: Record<string, unknown>): string {
  const key = kind === 'guardrail' && typeof wire.stage === 'string' ? `blockedNotice.guardrail.${wire.stage}` : `blockedNotice.${kind}`;
  return BLOCKED_NOTICE_HEADLINES[key] as string;
}

beforeEach(() => {
  __resetSessionForTests();
  setSession({ serverOrigin: FAKE_ORIGIN, projectId: gid(7) });
  setCredential({ kind: 'pat', token: 't' });
  jest.mocked(Clipboard.setStringAsync).mockClear();
});

describe('one blocked notice per kind on mobile (ADR-0058 E6.6)', () => {
  it('has a contract example for each of the nine kinds', () => {
    expect([...WIRE.keys()].sort()).toEqual([...BLOCKED_NOTICE_KINDS].sort());
  });

  it.each([...BLOCKED_NOTICE_KINDS])('%s: shows the notice at once, then the reference from the route', async (kind) => {
    const wire = wireOf(kind);
    const live = liveFailed(failureFrame(kind));

    // At once, before the route answers: the notice of the failure, without a reference. A budget
    // refusal's frame (`execution.failed`) carries none: its notice comes with the route.
    const early = turnNotices(live, NO_RUN_NOTICES);
    if (kind === 'budget_exceeded') {
      expect(early).toBeNull();
    } else {
      expect(early?.blocked.map((n) => n.kind)).toEqual([kind]);
      expect(early?.explainsFailure).toBe(true);
      const first = await draw(early);
      expect(screen.getByText(headlineOf(kind, wire))).toBeTruthy();
      expect(screen.queryByTestId('blocked-notice-reference')).toBeNull();
      await first.unmount();
    }

    // The route answers with the contract example (and an old notice full of markers).
    const server = fakeServer();
    server.on('GET', `/elitea_core/guardrail_notices/prompt_lib/${gid(7)}/run-1`, {
      status: 200,
      body: { run_id: 'run-1', notices: [plantedOldNotice('blocked')], blocked_notices: [wire] },
    });
    const found = turnNotices(live, await readRoute(server));
    expect(found?.blocked.map((n) => n.kind)).toEqual([kind]);
    await draw(found);

    expect(screen.getByTestId(`blocked-notice-${kind}`)).toBeTruthy();
    expect(screen.getByText(headlineOf(kind, wire))).toBeTruthy();
    if (typeof wire.policy === 'string') expect(screen.getByText(`Control: ${wire.policy}`)).toBeTruthy();
    if (typeof wire.retry_after === 'number') expect(screen.getByText(`Try again in ${wire.retry_after} seconds.`)).toBeTruthy();
    if (wire.reported === true) expect(screen.getByText('Refusals are reported to your administrators.')).toBeTruthy();
    if (kind === 'cap_reached') {
      expect(screen.getByText(`Limit: ${capLabel('max_tool_calls')}`)).toBeTruthy();
      expect(screen.getByText(CAP_ASK_ADMIN)).toBeTruthy();
    }

    if (typeof wire.reference === 'string') {
      expect(selectableTexts(screen.toJSON())).toContain(referenceLine(wire.reference));
      await fireEvent.press(screen.getByLabelText(COPY_REFERENCE));
      expect(Clipboard.setStringAsync).toHaveBeenCalledWith(wire.reference);
    } else {
      // BlockedNoticeApprovalRejected has no reference: nothing to copy.
      expect(screen.queryByTestId('blocked-notice-reference')).toBeNull();
      expect(screen.queryByLabelText(COPY_REFERENCE)).toBeNull();
    }

    // Never the entry, the detector, a label or a score, nor the failure text that held them.
    const shown = JSON.stringify(screen.toJSON());
    for (const marker of MARKERS) expect(shown).not.toContain(marker);

    // The failed answer itself: a short line (the notice says why), or the budget's own text.
    await render(
      <LiveReply live={live} author="Research" onRetry={jest.fn()} onReconnect={jest.fn()} onDismiss={jest.fn()} onOpenTool={jest.fn()} usageAvailable noticeExplains={found?.explainsFailure ?? false} />,
    );
    const answer = JSON.stringify(screen.toJSON());
    for (const marker of MARKERS) expect(answer).not.toContain(marker);
    if (kind === 'budget_exceeded') expect(screen.getByText('View usage')).toBeTruthy();
    else expect(screen.getByText(BLOCKED_STOPPED)).toBeTruthy();
  });

  it('never renders a detector, a label or a score for any kind, from the frame or the route', async () => {
    for (const kind of BLOCKED_NOTICE_KINDS) {
      const server = fakeServer();
      // Markers planted in the notice's own fields too: the parser keeps only the typed ones.
      server.on('GET', `/elitea_core/guardrail_notices/prompt_lib/${gid(7)}/run-1`, {
        status: 200,
        body: {
          run_id: 'run-1',
          notices: [plantedOldNotice('blocked'), plantedOldNotice('unavailable')],
          blocked_notices: [{ ...wireOf(kind), detector: MARKERS[0], labels: [MARKERS[1]], score: MARKERS[3], guardrail: MARKERS[2] }],
        },
      });
      const found = turnNotices(liveFailed(failureFrame(kind)), await readRoute(server));
      const view = await draw(found);
      const shown = JSON.stringify(screen.toJSON());
      for (const marker of MARKERS) expect(shown).not.toContain(marker);
      await view.unmount();
    }
  });

  it('a server before 1.72 shows an old block as the guardrail notice of its stage, without the entry', async () => {
    const server = fakeServer();
    server.on('GET', `/elitea_core/guardrail_notices/prompt_lib/${gid(7)}/run-1`, {
      status: 200,
      body: { run_id: 'run-1', notices: [plantedOldNotice('blocked')] },
    });
    const live = liveFailed({ kind: 'failed', failure: { code: 'MODEL_REQUEST_REJECTED', safe_message: 'x' } });
    const found = turnNotices(live, await readRoute(server));
    expect(found?.blocked).toEqual([{ kind: 'guardrail', stage: 'input', reported: false }]);
    expect(found?.explainsFailure).toBe(true);
    await draw(found);
    expect(screen.getByText(BLOCKED_NOTICE_HEADLINES['blockedNotice.guardrail.input'] as string)).toBeTruthy();
    for (const marker of MARKERS) expect(JSON.stringify(screen.toJSON())).not.toContain(marker);
  });

  it('maps the typed guardrail failure code to the guardrail notice (issue 4232)', () => {
    expect(kindOfFailureCode('MODEL_GUARDRAIL_BLOCKED')).toBe('guardrail');
    expect(kindOfFailureCode('MODEL_TIMEOUT')).toBeUndefined();
  });

  it('a notice from another refusal in the run does not explain a model failure', () => {
    const live = liveFailed({ kind: 'failed', failure: { code: 'MODEL_ACCESS_DENIED', safe_message: 'x' } });
    const route: RunNotices = { notices: [], blocked: [{ kind: 'tool_denied', reported: false }] };
    expect(turnNotices(live, route)?.explainsFailure).toBe(false);
    expect(turnNotices(live, { notices: [], blocked: [{ kind: 'access_denied', reported: false }] })?.explainsFailure).toBe(true);
  });

  it('keeps the budget text and the usage action: a budget notice does not hide it', () => {
    const live = liveFailed(failureFrame('budget_exceeded'));
    expect(live.turn.error).toMatchObject({ budget: 'member', retryable: false });
    expect(turnNotices(live, { notices: [], blocked: [{ kind: 'budget_exceeded', reported: false }] })?.explainsFailure).toBe(false);
  });
});
