import { flushSync, mount, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { TableColumn } from '../../types';
import DataTable from './DataTable.svelte';

interface SampleRow {
  id: string;
  name: string;
  count: number;
}

const columns: TableColumn<SampleRow>[] = [
  { key: 'id', label: 'ID', mono: true, value: (r) => r.id },
  { key: 'name', label: 'Name', value: (r) => r.name },
  { key: 'count', label: 'Count', align: 'right', value: (r) => r.count, sortValue: (r) => r.count }
];

const rows: SampleRow[] = [
  { id: '0002', name: 'Beta Door', count: 20 },
  { id: '0001', name: 'Alpha Door', count: 5 }
];

describe('DataTable', () => {
  afterEach(() => {
    document.body.innerHTML = '';
  });

  it('renders rows, filters by search query, sorts columns, and triggers selection', () => {
    const onSelect = vi.fn();
    const target = document.createElement('div');
    document.body.appendChild(target);

    const comp = mount(DataTable<SampleRow>, {
      target,
      props: {
        rows,
        columns,
        rowKey: (r) => r.id,
        onSelect
      }
    });

    expect(target.querySelectorAll('tbody tr')).toHaveLength(2);

    // Click sort button on ID column -> 0001 should appear first.
    const idSortBtn = Array.from(target.querySelectorAll('thead button')).find((b) => b.textContent?.includes('ID')) as HTMLButtonElement;
    idSortBtn.click();
    flushSync();
    expect(target.querySelectorAll('tbody tr')[0].textContent).toContain('0001');

    // Filter rows using search box.
    const input = target.querySelector('input[type="text"]') as HTMLInputElement;
    input.value = 'beta';
    input.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();
    expect(target.querySelectorAll('tbody tr')).toHaveLength(1);
    expect(target.querySelector('tbody tr')?.textContent).toContain('Beta Door');

    // Click row to trigger selection callback.
    (target.querySelector('tbody tr') as HTMLElement).click();
    expect(onSelect).toHaveBeenCalledWith(rows[0]);

    unmount(comp);
  });
});
