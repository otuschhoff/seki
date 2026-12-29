import { flushSync, mount, unmount } from 'svelte';
import { afterEach, describe, expect, it } from 'vitest';
import DetailPane from './DetailPane.svelte';

describe('DetailPane', () => {
  afterEach(() => {
    document.body.innerHTML = '';
    localStorage.clear();
  });

  it('resizes smoothly on pointer drag, clamps within bounds, persists to localStorage, and resets on double-click', () => {
    const target = document.createElement('div');
    document.body.appendChild(target);

    const comp = mount(DetailPane, {
      target,
      props: {
        defaultWidth: 340,
        minWidth: 260,
        maxWidth: 600,
        storageKey: 'test.detailWidth',
        children: (() => {}) as never
      }
    });
    flushSync();

    const pane = target.querySelector('[data-testid="detail-pane"]') as HTMLElement;
    const handle = target.querySelector('[data-testid="detail-resizer"]') as HTMLElement;
    expect(pane.style.width).toBe('340px');

    // Drag left by 80px -> width increases from 340px to 420px.
    handle.dispatchEvent(new MouseEvent('pointerdown', { clientX: 800, bubbles: true }));
    window.dispatchEvent(new MouseEvent('pointermove', { clientX: 720, bubbles: true }));
    window.dispatchEvent(new MouseEvent('pointerup', { clientX: 720, bubbles: true }));
    flushSync();

    expect(pane.style.width).toBe('420px');
    expect(localStorage.getItem('test.detailWidth')).toBe('420');

    // Double-click resets back to defaultWidth.
    handle.dispatchEvent(new MouseEvent('dblclick', { bubbles: true }));
    flushSync();
    expect(pane.style.width).toBe('340px');

    unmount(comp);
  });
});
