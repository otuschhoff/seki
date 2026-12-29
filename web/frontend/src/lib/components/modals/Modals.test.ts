import { flushSync, mount, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import RuleModal from './RuleModal.svelte';
import TerminalModal from './TerminalModal.svelte';

describe('CRUD Modals', () => {
  afterEach(() => {
    document.body.innerHTML = '';
  });

  it('TerminalModal validates missing IP and submits normalized payload', () => {
    const onSave = vi.fn();
    const target = document.createElement('div');
    document.body.appendChild(target);

    const comp = mount(TerminalModal, {
      target,
      props: { open: true, onSave, onCancel: vi.fn() }
    });
    flushSync();

    // Empty IP triggers alert and does not call onSave.
    const form = target.querySelector('form') as HTMLFormElement;
    form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    flushSync();
    expect(target.querySelector('[role="alert"]')?.textContent).toContain('IP address is required');
    expect(onSave).not.toHaveBeenCalled();

    // Populate IP and submit.
    const ipInput = target.querySelector('input[placeholder="192.0.2.10"]') as HTMLInputElement;
    ipInput.value = '192.0.2.42';
    ipInput.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();

    form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    flushSync();
    expect(onSave).toHaveBeenCalledTimes(1);
    expect(onSave.mock.calls[0][0]).toMatchObject({ ip: '192.0.2.42', port: 30464, gid: 0, did: 0 });
    expect(onSave.mock.calls[0][1]).toBeNull();

    unmount(comp);
  });

  it('RuleModal applies Mon-Fri day-mask preset and submits rule payload', () => {
    const onSave = vi.fn();
    const target = document.createElement('div');
    document.body.appendChild(target);

    const comp = mount(RuleModal, {
      target,
      props: { open: true, groupId: 7, onSave, onCancel: vi.fn() }
    });
    flushSync();

    const weekdayBtn = Array.from(target.querySelectorAll('button')).find((b) => b.textContent?.trim() === 'Mon-Fri') as HTMLButtonElement;
    weekdayBtn.click();
    flushSync();

    const form = target.querySelector('form') as HTMLFormElement;
    form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    flushSync();

    expect(onSave).toHaveBeenCalledTimes(1);
    expect(onSave.mock.calls[0][0]).toMatchObject({
      group_id: 7,
      door: '*',
      from: '00:00',
      to: '23:59',
      day_mask: '1111100'
    });

    unmount(comp);
  });
});
