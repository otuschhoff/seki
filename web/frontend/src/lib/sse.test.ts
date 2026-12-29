import { describe, expect, it } from 'vitest';
import type { DaemonEvent } from '../types';
import { EventRingBuffer, filterDaemonEvents } from './sse';

function makeEvent(seq: number, level = 'INFO', component = 'udp'): DaemonEvent {
  return {
    seq,
    timestamp: '2026-04-20T12:00:00Z',
    level,
    component,
    message: `event-${seq}`
  };
}

describe('EventRingBuffer', () => {
  it('bounds buffered events to maxItems', () => {
    const buf = new EventRingBuffer(3);
    buf.push(makeEvent(1));
    buf.push(makeEvent(2));
    buf.push(makeEvent(3));
    const list = buf.push(makeEvent(4));
    expect(list.map((e) => e.seq)).toEqual([2, 3, 4]);
  });

  it('drops incoming events while paused and clears cleanly', () => {
    const buf = new EventRingBuffer(10);
    buf.push(makeEvent(1));
    buf.paused = true;
    buf.push(makeEvent(2));
    expect(buf.all().map((e) => e.seq)).toEqual([1]);
    buf.paused = false;
    buf.push(makeEvent(3));
    expect(buf.all().map((e) => e.seq)).toEqual([1, 3]);
    expect(buf.clear()).toEqual([]);
  });

  it('deduplicates replayed seq numbers on SSE reconnect and resets cleanly on daemon restart', () => {
    const buf = new EventRingBuffer(10);
    buf.push(makeEvent(10));
    buf.push(makeEvent(11));
    // Reconnect replays seq 10 and 11 -> deduplicated without creating duplicates.
    buf.push(makeEvent(10));
    buf.push(makeEvent(11));
    buf.push(makeEvent(12));
    expect(buf.all().map((e) => e.seq)).toEqual([10, 11, 12]);

    // Daemon restarts and sequence resets to 1 -> old events cleared cleanly.
    buf.push(makeEvent(1));
    buf.push(makeEvent(2));
    expect(buf.all().map((e) => e.seq)).toEqual([1, 2]);
  });
});

describe('filterDaemonEvents', () => {
  it('filters by minimum severity level and component substring', () => {
    const events = [
      makeEvent(1, 'DEBUG', 'udp'),
      makeEvent(2, 'INFO', 'udp'),
      makeEvent(3, 'WARN', 'db'),
      makeEvent(4, 'ERROR', 'db-sync')
    ];
    expect(filterDaemonEvents(events, 'warn', '').map((e) => e.seq)).toEqual([3, 4]);
    expect(filterDaemonEvents(events, 'debug', 'db').map((e) => e.seq)).toEqual([3, 4]);
    expect(filterDaemonEvents(events, 'error', 'udp')).toEqual([]);
  });
});
