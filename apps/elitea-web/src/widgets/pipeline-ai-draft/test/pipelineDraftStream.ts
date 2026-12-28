import { HttpResponse } from 'msw';

/** The frames of a draft stream, as the draft routes write them. */
const encoder = new TextEncoder();

/** A text/event-stream answer made of the given frames. */
export function sse(frames: string[]): HttpResponse<ReadableStream> {
  const body = new ReadableStream({
    start(controller) {
      for (const frame of frames) controller.enqueue(encoder.encode(frame));
      controller.close();
    },
  });
  return new HttpResponse(body, { headers: { 'Content-Type': 'text/event-stream' } });
}

export const tokenFrame = (text: string): string => `event: draft.token\ndata: ${JSON.stringify({ text })}\n\n`;
export const completeFrame = (value: unknown): string => `event: draft.complete\ndata: ${JSON.stringify(value)}\n\n`;
export const errorFrame = (code: string, status: number, message = 'x', issues?: unknown): string =>
  `event: draft.error\ndata: ${JSON.stringify({ code, status, message, ...(issues === undefined ? {} : { issues }) })}\n\n`;
