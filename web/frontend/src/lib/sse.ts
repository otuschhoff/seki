import type { DaemonEvent } from '../types';

export const MAX_BUFFERED_EVENTS = 500;
const INITIAL_BACKOFF_MS = 1000;
const MAX_BACKOFF_MS = 15000;
const BACKOFF_JITTER_RATIO = 0.25;
const DEFAULT_HISTORY_COUNT = 40;

export interface EventStreamCallbacks {
  onEvents: (events: DaemonEvent[]) => void;
  onState: (state: 'connecting' | 'connected' | 'disconnected') => void;
}

export class EventRingBuffer {
  private items: DaemonEvent[] = [];
  private seenSeqs = new Set<number>();
  private lastSeq = 0;
  private readonly maxItems: number;
  paused = false;

  constructor(maxItems = MAX_BUFFERED_EVENTS) {
    this.maxItems = maxItems;
  }

  push(ev: DaemonEvent): DaemonEvent[] {
    if (this.paused) return this.items;
    // Detect daemon restart (sequence numbers reset back below the highest seen
    // seq when sekid restarts) and reset buffered history cleanly so Svelte
    // keyed loops never hit duplicate keys across reconnects or restarts.
    if (this.lastSeq > 0 && ev.seq < this.lastSeq && !this.seenSeqs.has(ev.seq)) {
      this.items = [];
      this.seenSeqs.clear();
      this.lastSeq = 0;
    }
    if (this.seenSeqs.has(ev.seq)) {
      return this.items;
    }
    const next = [...this.items, ev];
    this.seenSeqs.add(ev.seq);
    if (ev.seq > this.lastSeq) {
      this.lastSeq = ev.seq;
    }
    if (next.length > this.maxItems) {
      const removed = next.splice(0, next.length - this.maxItems);
      for (const old of removed) {
        this.seenSeqs.delete(old.seq);
      }
    }
    this.items = next;
    return this.items;
  }

  clear(): DaemonEvent[] {
    this.items = [];
    this.seenSeqs.clear();
    this.lastSeq = 0;
    return this.items;
  }

  all(): DaemonEvent[] {
    return this.items;
  }
}

export function filterDaemonEvents(events: DaemonEvent[], minLevel: string, component: string): DaemonEvent[] {
  const rank = (lvl: string): number => {
    switch (lvl.toUpperCase()) {
      case 'DEBUG':
        return 0;
      case 'WARN':
      case 'WARNING':
        return 2;
      case 'ERROR':
        return 3;
      default:
        return 1;
    }
  };
  const minRank = rank(minLevel || 'info');
  const comp = component.trim().toLowerCase();
  return events.filter((ev) => {
    if (rank(ev.level) < minRank) return false;
    if (comp && !(ev.component ?? '').toLowerCase().includes(comp)) return false;
    return true;
  });
}

export class EventStreamClient {
  private es: EventSource | null = null;
  private retryTimer: ReturnType<typeof setTimeout> | null = null;
  private backoffMs = INITIAL_BACKOFF_MS;
  private closed = false;
  readonly buffer = new EventRingBuffer();
  private readonly callbacks: EventStreamCallbacks;
  private readonly url: string;

  constructor(callbacks: EventStreamCallbacks, history = DEFAULT_HISTORY_COUNT) {
    this.callbacks = callbacks;
    this.url = `/api/v1/events?history=${history}&level=debug`;
  }

  start(): void {
    if (this.closed || this.es) return;
    this.callbacks.onState('connecting');
    const es = new EventSource(this.url, { withCredentials: true });
    this.es = es;

    es.onopen = () => {
      this.backoffMs = INITIAL_BACKOFF_MS;
      this.callbacks.onState('connected');
    };
    es.addEventListener('log', (msg: MessageEvent<string>) => {
      try {
        const ev = JSON.parse(msg.data) as DaemonEvent;
        this.callbacks.onEvents(this.buffer.push(ev));
      } catch {
        // Ignore malformed SSE payloads cleanly.
      }
    });
    es.onerror = () => {
      es.close();
      this.es = null;
      if (this.closed) return;
      this.callbacks.onState('disconnected');
      const jitter = Math.floor(Math.random() * this.backoffMs * BACKOFF_JITTER_RATIO);
      const delay = this.backoffMs + jitter;
      this.backoffMs = Math.min(this.backoffMs * 2, MAX_BACKOFF_MS);
      this.retryTimer = setTimeout(() => {
        this.retryTimer = null;
        this.start();
      }, delay);
    };
  }

  setPaused(paused: boolean): void {
    this.buffer.paused = paused;
  }

  clear(): void {
    this.callbacks.onEvents(this.buffer.clear());
  }

  close(): void {
    this.closed = true;
    if (this.retryTimer) {
      clearTimeout(this.retryTimer);
      this.retryTimer = null;
    }
    if (this.es) {
      this.es.close();
      this.es = null;
    }
    this.callbacks.onState('disconnected');
  }
}
