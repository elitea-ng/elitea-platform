/**
 * The run evidence of a signal in its drawer (ADR-0058 E5.4b, issue 2669):
 * a Security auditor with no project membership reaches the referenced
 * step through the central route after stating a reason (the reason and
 * the reference in the request body, never the URL; an empty reason is
 * refused); a project member reads the step list and the step through the
 * project routes; an expired reference shows the expiry, not an error; and
 * a signal with no reference shows no link and says why.
 */
import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { getGetSecuritySignalResponseMock, getResolveCentralEvidenceReferenceResponseMock } from '@/shared/api/generated/admin/admin.msw';
import type { EvidenceReferenceContent, SecuritySignalDetail } from '@/shared/api/generated/model';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { setActions } from './__tests__/accessHarness';
import { renderAdminRoute } from './__tests__/testRouter';
import { SecuritySignalEvidence } from './SecuritySignalEvidence';
import { SIGNAL_ACTION } from './securitySignalAccess';

const STEP = '0b7c2f4e-6d1a-4b8e-9f3a-2c5d7e9a1b3c';
const REFERENCE = 'cGF5bG9hZA.c2lnbmF0dXJl';
const BASE = getGetSecuritySignalResponseMock();

const SIGNAL: SecuritySignalDetail = {
  ...BASE,
  project_id: '00000007-0000-4000-8001-000000000000',
  derived: false,
  correlation: { execution_id: 'exec-1', conversation_id: null, trace_id: null },
  signal: { ...BASE.signal, locator: { step_ref: `${STEP}:inputs` }, evidence: { ref: REFERENCE } },
};

interface Read {
  readonly url: string;
  readonly query: string;
  readonly body: Record<string, unknown>;
}

function serveResolve(answer: EvidenceReferenceContent = getResolveCentralEvidenceReferenceResponseMock()): Read[] {
  const reads: Read[] = [];
  const handler = async ({ request }: { request: Request }) => {
    const url = new URL(request.url);
    reads.push({ url: url.pathname, query: url.search, body: (await request.json()) as Record<string, unknown> });
    return HttpResponse.json(answer);
  };
  server.use(
    http.post('*/admin/evidence_references/administration/resolve', handler),
    http.post('*/elitea_core/evidence_references/prompt_lib/:project/resolve', handler),
  );
  return reads;
}

/** The caller's own permissions in project 7: a non-member gets []. */
function servePermissions(names: readonly string[]): void {
  server.use(http.get('*/auth/permissions/prompt_lib/00000007-0000-4000-8001-000000000000', () => HttpResponse.json(names.map((name) => ({ name, enabled: true })))));
}

function render(detail: SecuritySignalDetail = SIGNAL, projectView = false) {
  return renderAdminRoute(<SecuritySignalEvidence detail={detail} projectView={projectView} />);
}

function serveSteps(nextAfterSeq: number | null, stepId: string = STEP): void {
  server.use(
    http.get('*/elitea_core/run_steps/prompt_lib/00000007-0000-4000-8001-000000000000/exec-1', () =>
      HttpResponse.json({
        run: {},
        next_after_seq: nextAfterSeq,
        steps: [
          {
            seq: 1, step_id: stepId, kind: 'tool_call', name: 'search',
            inputs: { status: 'stored', digest: 'abcdef0123456789', size: 42, original_size: 42, truncated: false, filtered: false, media_type: 'application/json' },
            outputs: { status: 'empty', digest: null, size: 0, original_size: 0, truncated: false, filtered: false, media_type: 'application/json' },
          },
        ],
      }),
    ),
  );
}

/** Clicks the link once the membership is known and it is on. */
async function openLink(): Promise<void> {
  const open = await screen.findByTestId('security-signal-evidence-open');
  await waitFor(() => expect(open).toBeEnabled());
  fireEvent.click(open);
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: 'https://elitea.example' });
  setActions([SIGNAL_ACTION.evidenceRead]);
  servePermissions([]);
});

afterEach(() => {
  resetGeneratedClient();
});

describe('the evidence link', () => {
  it('takes an auditor with no membership to the referenced step after a reason', async () => {
    const reads = serveResolve();
    render();
    await openLink();
    const dialog = await screen.findByTestId('security-signal-evidence-dialog');
    const confirm = within(dialog).getByRole('button', { name: 'Read the step' });
    // The dialog refuses an empty reason: nothing is sent.
    expect(confirm).toBeDisabled();
    fireEvent.click(confirm);
    expect(reads).toEqual([]);

    fireEvent.change(screen.getByTestId('security-signal-evidence-dialog-reason'), { target: { value: 'incident_investigation' } });
    await waitFor(() => expect(confirm).toBeEnabled());
    fireEvent.click(confirm);
    await waitFor(() => expect(reads).toHaveLength(1));
    expect(reads[0]).toEqual({
      url: '/admin/evidence_references/administration/resolve',
      query: '',
      body: { reference: REFERENCE, reason_code: 'incident_investigation' },
    });
    const content = await screen.findByTestId('security-signal-evidence-content');
    expect(content).toHaveAttribute('data-step-id', STEP);
    expect(content).toHaveTextContent('{"tool_result":"..."}');
    // A non-member never reads the run's step list.
    expect(screen.queryByTestId('security-signal-steps')).not.toBeInTheDocument();
  });

  it('reads the step list and the step through the project routes for a member', async () => {
    servePermissions(['runs.evidence.read']);
    const reads = serveResolve();
    server.use(
      http.get('*/elitea_core/run_steps/prompt_lib/00000007-0000-4000-8001-000000000000/exec-1', () =>
        HttpResponse.json({
          run: {},
          next_after_seq: null,
          steps: [
            {
              seq: 1, step_id: STEP, kind: 'tool_call', name: 'search',
              inputs: { status: 'stored', digest: 'abcdef0123456789', size: 42, original_size: 42, truncated: false, filtered: false, media_type: 'application/json' },
              outputs: { status: 'empty', digest: null, size: 0, original_size: 0, truncated: false, filtered: false, media_type: 'application/json' },
            },
          ],
        }),
      ),
    );
    render();
    const step = await screen.findByTestId('security-signal-step-1');
    expect(step).toHaveAttribute('data-referenced', 'true');
    expect(step).toHaveTextContent('Tool call');
    expect(step).not.toHaveTextContent('tool_result');
    fireEvent.click(screen.getByTestId('security-signal-evidence-open'));
    await waitFor(() => expect(reads).toHaveLength(1));
    expect(reads[0]).toEqual({ url: '/elitea_core/evidence_references/prompt_lib/00000007-0000-4000-8001-000000000000/resolve', query: '', body: { reference: REFERENCE } });
    expect(screen.queryByTestId('security-signal-evidence-dialog')).not.toBeInTheDocument();
  });

  it('shows an expired reference as the expiry, not an error', async () => {
    serveResolve({
      ...getResolveCentralEvidenceReferenceResponseMock(),
      status: 'expired', content: null, encoding: null, digest: null,
      expired_at: '2026-12-01T00:00:00Z', policy: 'step_content',
    });
    render();
    await openLink();
    fireEvent.change(await screen.findByTestId('security-signal-evidence-dialog-reason'), { target: { value: 'routine_review' } });
    const dialog = screen.getByTestId('security-signal-evidence-dialog');
    await waitFor(() => expect(within(dialog).getByRole('button', { name: 'Read the step' })).toBeEnabled());
    fireEvent.click(within(dialog).getByRole('button', { name: 'Read the step' }));
    const unavailable = await screen.findByTestId('security-signal-evidence-unavailable');
    expect(unavailable).toHaveAttribute('data-status', 'expired');
    expect(unavailable).toHaveTextContent('The step content expired.');
    expect(unavailable).toHaveTextContent('step_content');
    expect(screen.queryByTestId('security-signal-evidence-error')).not.toBeInTheDocument();
  });

  it('shows no link for a signal with no reference, and says why', async () => {
    render({ ...SIGNAL, correlation: { execution_id: null, conversation_id: null, trace_id: null }, signal: { ...BASE.signal } });
    expect(await screen.findByTestId('security-signal-evidence-none')).toHaveTextContent('names no run step');
    expect(screen.queryByTestId('security-signal-evidence-open')).not.toBeInTheDocument();
  });

  it('disables the central read without the evidence read action', async () => {
    setActions([]);
    render();
    await waitFor(() => expect(screen.getByTestId('security-signal-evidence-open')).toBeDisabled());
  });

  it('keeps the link off while the membership is not known', async () => {
    let answer: (() => void) | undefined;
    server.use(
      http.get('*/auth/permissions/prompt_lib/00000007-0000-4000-8001-000000000000', () => new Promise<Response>((resolve) => {
        answer = () => resolve(HttpResponse.json([{ name: 'runs.evidence.read', enabled: true }]));
      })),
    );
    serveSteps(null);
    render();
    const open = await screen.findByTestId('security-signal-evidence-open');
    expect(open).toBeDisabled();
    await waitFor(() => expect(answer).toBeDefined());
    answer?.();
    await waitFor(() => expect(screen.getByTestId('security-signal-evidence-open')).toBeEnabled());
    expect(await screen.findByTestId('security-signal-step-1')).toBeInTheDocument();
  });

  it('uses the project route with no dialog in the project view, and never reads the console document', async () => {
    let selfReads = 0;
    server.use(http.get('*/auth/permissions/prompt_lib/00000007-0000-4000-8001-000000000000', () => { selfReads += 1; return HttpResponse.json([]); }));
    setActions([]);
    // The project view (E5.11, issue 2413) calls no central route.
    let consoleReads = 0;
    server.use(http.get('*/admin/console', () => { consoleReads += 1; return HttpResponse.json({}); }));
    serveSteps(null);
    const reads = serveResolve();
    render(SIGNAL, true);
    const open = await screen.findByTestId('security-signal-evidence-open');
    await waitFor(() => expect(open).toBeEnabled());
    fireEvent.click(open);
    await waitFor(() => expect(reads).toHaveLength(1));
    expect(reads[0]?.url).toBe('/elitea_core/evidence_references/prompt_lib/00000007-0000-4000-8001-000000000000/resolve');
    expect(screen.queryByTestId('security-signal-evidence-dialog')).not.toBeInTheDocument();
    expect(selfReads).toBe(0);
    expect(consoleReads).toBe(0);
  });

  it('says when the run has more steps than the first page', async () => {
    servePermissions(['runs.evidence.read']);
    serveSteps(1);
    render();
    expect(await screen.findByTestId('security-signal-steps-more')).toHaveTextContent('more steps than shown here.');
  });

  it('says the referenced step is past the first page when it is not shown', async () => {
    servePermissions(['runs.evidence.read']);
    serveSteps(1, '9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d');
    render();
    expect(await screen.findByTestId('security-signal-steps-more')).toHaveTextContent('the referenced step is among them');
  });

  it('labels base64, truncated and filtered content', async () => {
    serveResolve({ ...getResolveCentralEvidenceReferenceResponseMock(), status: 'stored', encoding: 'base64', truncated: true, filtered: true, content: 'AAEC' });
    render();
    await openLink();
    fireEvent.change(await screen.findByTestId('security-signal-evidence-dialog-reason'), { target: { value: 'routine_review' } });
    const dialog = screen.getByTestId('security-signal-evidence-dialog');
    await waitFor(() => expect(within(dialog).getByRole('button', { name: 'Read the step' })).toBeEnabled());
    fireEvent.click(within(dialog).getByRole('button', { name: 'Read the step' }));
    const notes = await screen.findByTestId('security-signal-evidence-notes');
    expect(notes).toHaveTextContent('base64-encoded');
    expect(notes).toHaveTextContent('Truncated at capture');
    expect(notes).toHaveTextContent('Filtered at capture');
  });

  it('shows no notes for whole utf-8 content', async () => {
    serveResolve({ ...getResolveCentralEvidenceReferenceResponseMock(), status: 'stored', encoding: 'utf-8', truncated: false, filtered: false });
    render();
    await openLink();
    fireEvent.change(await screen.findByTestId('security-signal-evidence-dialog-reason'), { target: { value: 'routine_review' } });
    const dialog = screen.getByTestId('security-signal-evidence-dialog');
    await waitFor(() => expect(within(dialog).getByRole('button', { name: 'Read the step' })).toBeEnabled());
    fireEvent.click(within(dialog).getByRole('button', { name: 'Read the step' }));
    await screen.findByTestId('security-signal-evidence-content');
    expect(screen.queryByTestId('security-signal-evidence-notes')).not.toBeInTheDocument();
  });

  it('asks nothing about membership for a signal with no reference', async () => {
    let selfReads = 0;
    server.use(http.get('*/auth/permissions/prompt_lib/00000007-0000-4000-8001-000000000000', () => { selfReads += 1; return HttpResponse.json([]); }));
    render({ ...SIGNAL, signal: { ...SIGNAL.signal, evidence: { digest: 'sha256:abc' } } });
    expect(await screen.findByTestId('security-signal-evidence-none')).toHaveTextContent('could not be prepared');
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(selfReads).toBe(0);
  });
});
