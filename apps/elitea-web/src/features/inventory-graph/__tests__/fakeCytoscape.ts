/**
 * A stand-in for a Cytoscape `Core`, enough of it for the bridge and the
 * canvas: elements with data, classes and selection; batch; add; zoom;
 * style; layouts that settle when the test says so. Cytoscape draws on a
 * canvas jsdom does not have, so the logic is tested against this and the
 * drawing is left to the browser journeys.
 */
import type { Core, ElementDefinition, LayoutOptions } from 'cytoscape';

export class FakeElement {
  readonly classes = new Set<string>();
  selectedFlag = false;
  readonly definition: ElementDefinition;
  private readonly owner: FakeCore;

  constructor(definition: ElementDefinition, owner: FakeCore) {
    this.definition = definition;
    this.owner = owner;
  }

  id(): string {
    return String(this.definition.data.id);
  }
  data(key: string): unknown {
    return (this.definition.data as Record<string, unknown>)[key];
  }
  isNode(): boolean {
    return this.definition.group === 'nodes';
  }
  remove(): void {
    this.owner.elementsById.delete(this.id());
  }
  select(): void {
    this.selectedFlag = true;
  }
  unselect(): void {
    this.selectedFlag = false;
  }
  addClass(name: string): void {
    this.classes.add(name);
  }
  removeClass(name: string): void {
    this.classes.delete(name);
  }
}

export interface FakeLayout {
  readonly options: LayoutOptions;
  running: boolean;
  stopped: boolean;
  /** Finish the layout as Cytoscape would: fire `layoutstop`. */
  settle: () => void;
}

class Collection {
  readonly items: readonly FakeElement[];

  constructor(items: readonly FakeElement[]) {
    this.items = items;
  }
  forEach(callback: (element: FakeElement) => void): void {
    this.items.forEach(callback);
  }
  filter(predicate: (element: FakeElement) => boolean): Collection {
    return new Collection(this.items.filter(predicate));
  }
  empty(): boolean {
    return this.items.length === 0;
  }
  nonempty(): boolean {
    return this.items.length > 0;
  }
  get length(): number {
    return this.items.length;
  }
}

export class FakeCore {
  readonly elementsById = new Map<string, FakeElement>();
  readonly layouts: FakeLayout[] = [];
  readonly listeners: { event: string; selector: string | null; handler: (event: unknown) => void }[] = [];
  zoomLevel = 1;
  styleSheet: unknown = null;
  fits = 0;
  destroyed = false;
  /**
   * Fire `layoutstop` INSIDE `run()`, as Cytoscape does for a layout that is
   * not animated (a fresh fcose, the grid fallback): the caller's callback
   * runs before `run()` returns.
   */
  settleOnRun = false;

  elements(): Collection {
    return new Collection([...this.elementsById.values()]);
  }
  nodes(): Collection {
    return new Collection([...this.elementsById.values()].filter((element) => element.isNode()));
  }
  edges(): Collection {
    return new Collection([...this.elementsById.values()].filter((element) => !element.isNode()));
  }
  getElementById(id: string): Collection {
    const element = this.elementsById.get(id);
    return new Collection(element === undefined ? [] : [element]);
  }
  add(definitions: readonly ElementDefinition[]): void {
    for (const definition of definitions) {
      this.elementsById.set(String(definition.data.id), new FakeElement(definition, this));
    }
  }
  batch(callback: () => void): void {
    callback();
  }
  zoom(options?: { level: number }): number {
    if (options !== undefined) this.zoomLevel = options.level;
    return this.zoomLevel;
  }
  width(): number {
    return 800;
  }
  height(): number {
    return 600;
  }
  readonly animations: unknown[] = [];
  readonly centred: unknown[] = [];
  animate(options: unknown): void {
    this.animations.push(options);
  }
  center(target: unknown): void {
    this.centred.push(target);
  }
  png(options: unknown): Blob {
    return new Blob([JSON.stringify(options)], { type: 'image/png' });
  }
  /** Fire `event` on the node `id` (or on the background with null), as a tap would. */
  emit(event: string, id: string | null, renderedPosition = { x: 10, y: 20 }): void {
    for (const listener of this.listeners) {
      if (listener.event !== event) continue;
      const target = id === null ? this : this.elementsById.get(id);
      if (listener.selector === 'node' && (id === null || target === undefined)) continue;
      listener.handler({ target, renderedPosition });
    }
  }
  container(): HTMLElement | null {
    return null;
  }
  style(sheet: unknown): void {
    this.styleSheet = sheet;
  }
  fit(..._args: unknown[]): void {
    this.fits += 1;
  }
  layout(options: LayoutOptions): {
    run: () => void;
    stop: () => void;
    one: (event: string, handler: () => void) => void;
  } {
    let onStop: (() => void) | null = null;
    const record: FakeLayout = {
      options,
      running: false,
      stopped: false,
      settle: () => {
        record.running = false;
        onStop?.();
      },
    };
    this.layouts.push(record);
    return {
      run: () => {
        record.running = true;
        if (this.settleOnRun) record.settle();
      },
      stop: () => {
        record.stopped = true;
      },
      one: (_event, handler) => {
        onStop = handler;
      },
    };
  }
  on(event: string, selectorOrHandler: string | ((event: unknown) => void), maybeHandler?: (event: unknown) => void): void {
    if (typeof selectorOrHandler === 'function') this.listeners.push({ event, selector: null, handler: selectorOrHandler });
    else if (maybeHandler !== undefined) this.listeners.push({ event, selector: selectorOrHandler, handler: maybeHandler });
  }
  destroy(): void {
    this.destroyed = true;
  }

  /** This fake, typed as the Core the code under test takes. */
  asCore(): Core {
    return this as unknown as Core;
  }
}
