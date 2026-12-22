/**
 * One timer for everything that asks the server again: parked runs and the
 * notification count. Each job backs off from its first step to its longest
 * step, and a job never overlaps itself.
 */
interface Job {
  step: number;
  max: number;
  due: number;
  /** Return true to finish the job, false to ask again later. */
  probe: () => Promise<boolean>;
}

export class Poller {
  private readonly jobs = new Set<Job>();
  private timer: ReturnType<typeof setTimeout> | undefined;

  /** Ask until `probe` returns a value, or until `signal` aborts (then: null). A probe that throws ends the wait with its error. */
  wait<T>(signal: AbortSignal, times: { first: number; max: number }, probe: () => Promise<T | null>): Promise<T | null> {
    return new Promise((resolve, reject) => {
      if (signal.aborted) return resolve(null);
      const finish = (settle: () => void) => {
        this.jobs.delete(job);
        signal.removeEventListener("abort", onAbort);
        this.schedule();
        settle();
      };
      const onAbort = () => finish(() => resolve(null));
      const job: Job = {
        step: times.first, max: times.max, due: Date.now() + times.first,
        probe: async () => {
          try {
            const value = await probe();
            if (value === null || signal.aborted) return false;
            finish(() => resolve(value));
          } catch (error) {
            finish(() => reject(error as Error));
          }
          return true;
        },
      };
      signal.addEventListener("abort", onAbort, { once: true });
      this.jobs.add(job);
      this.schedule();
    });
  }

  /** The number of waiting jobs (tests and status). */
  get size(): number {
    return this.jobs.size;
  }

  private schedule(): void {
    clearTimeout(this.timer);
    if (this.jobs.size === 0) return;
    const next = Math.min(...[...this.jobs].map((job) => job.due));
    if (!Number.isFinite(next)) return; // every job is asking now
    this.timer = setTimeout(() => this.tick(), Math.max(next - Date.now(), 0));
    // A poll must not keep a finished Pi process alive.
    this.timer.unref?.();
  }

  private tick(): void {
    const now = Date.now();
    for (const job of this.jobs) {
      if (job.due > now) continue;
      job.due = Number.POSITIVE_INFINITY;
      void job.probe().then((done) => {
        if (done) return;
        job.step = Math.min(job.step * 2, job.max);
        job.due = Date.now() + job.step;
        this.schedule();
      });
    }
    this.schedule();
  }
}
