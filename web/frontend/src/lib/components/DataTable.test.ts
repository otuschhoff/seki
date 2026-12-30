import { flushSync, mount, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { TableColumn } from '../../types';
import { api } from '../api';
import DataTable from './DataTable.svelte';

interface SampleRow {
  id: string;
  name: string;
  site: string;
  count: number;
}

const columns: TableColumn<SampleRow>[] = [
  { key: 'id', label: 'ID', mono: true, value: (r) => r.id },
  { key: 'name', label: 'Name', value: (r) => r.name },
  { key: 'site', label: 'Site', value: (r) => r.site },
  { key: 'count', label: 'Count', align: 'right', count: true, value: (r) => r.count, sortValue: (r) => r.count }
];

const rows: SampleRow[] = [
  { id: '0002', name: 'Beta Door', site: 'North', count: 0 },
  { id: '0001', name: 'Alpha Door', site: 'South', count: 5 }
];

describe('DataTable', () => {
  afterEach(() => {
    document.body.innerHTML = '';
    localStorage.clear();
    vi.restoreAllMocks();
  });

  it('renders rows, renders 0 count as grey dash in HTML, filters, sorts, and triggers selection', () => {
    const onSelect = vi.fn();
    const target = document.createElement('div');
    document.body.appendChild(target);

    const comp = mount(DataTable<SampleRow>, {
      target,
      props: {
        rows,
        columns,
        rowKey: (r) => r.id,
        exportName: 'test-basic',
        onSelect
      }
    });
    flushSync();

    expect(target.querySelectorAll('tbody tr')).toHaveLength(2);
    // Row 0 has count=0 -> HTML renders grey "-" instead of "0".
    const zeroCell = target.querySelectorAll('tbody tr')[0].querySelectorAll('td')[3];
    expect(zeroCell.textContent?.trim()).toBe('-');
    expect(zeroCell.querySelector('span.text-slate-500')).not.toBeNull();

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

  it('supports header auto-filter, column hide/reorder, and tblx export preserving numeric 0', async () => {
    const exportSpy = vi.spyOn(api, 'exportTable').mockResolvedValue({
      filename: 'test-smart.xlsx',
      blob: new Blob([new Uint8Array([0x50, 0x4b])])
    });
    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {});
    vi.stubGlobal('URL', {
      createObjectURL: vi.fn().mockReturnValue('blob:mock'),
      revokeObjectURL: vi.fn()
    });

    const target = document.createElement('div');
    document.body.appendChild(target);

    const comp = mount(DataTable<SampleRow>, {
      target,
      props: {
        rows,
        columns,
        rowKey: (r) => r.id,
        exportName: 'test-smart'
      }
    });
    flushSync();

    // 1. Auto-filter header on Site = "North" -> only Beta Door (count=0) remains.
    const filterSiteBtn = target.querySelector('button[aria-label="Filter Site"]') as HTMLButtonElement;
    filterSiteBtn.click();
    flushSync();
    const northLabel = Array.from(target.querySelectorAll('thead label')).find((l) => l.textContent?.includes('North'))!;
    const northCheckbox = northLabel.querySelector('input[type="checkbox"]') as HTMLInputElement;
    northCheckbox.checked = true;
    northCheckbox.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();
    expect(target.querySelectorAll('tbody tr')).toHaveLength(1);
    expect(target.querySelector('tbody tr')?.textContent).toContain('Beta Door');

    // 2. Open Columns menu, hide "Site", and move "Count" up.
    (target.querySelector('[data-testid="columns-menu-btn"]') as HTMLButtonElement).click();
    flushSync();
    const siteToggle = Array.from(target.querySelectorAll('label')).find((l) => l.textContent?.trim() === 'Site')?.querySelector('input') as HTMLInputElement;
    siteToggle.checked = false;
    siteToggle.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();
    (target.querySelector('button[aria-label="Move Count up"]') as HTMLButtonElement).click();
    flushSync();

    const visibleHeaders = Array.from(target.querySelectorAll('thead th')).map((th) => th.textContent?.trim());
    expect(visibleHeaders).toEqual(['ID', 'Name', 'Count']);

    // 3. Export to XLSX via tblx: receives visible headers & raw numeric 0 (NOT "-").
    (target.querySelector('[data-testid="export-menu-btn"]') as HTMLButtonElement).click();
    flushSync();
    const xlsxBtn = Array.from(target.querySelectorAll('button')).find((b) => b.textContent?.includes('Excel')) as HTMLButtonElement;
    xlsxBtn.click();
    await new Promise((r) => setTimeout(r, 0));

    expect(exportSpy).toHaveBeenCalledWith({
      format: 'xlsx',
      filename: 'test-smart',
      title: 'test-smart',
      headers: ['ID', 'Name', 'Count'],
      rows: [['0002', 'Beta Door', 0]]
    });
    expect(clickSpy).toHaveBeenCalledTimes(1);

    unmount(comp);
  });

  it('auto-scrolls to the bottom when autoScrollBottom is enabled unless sorted descending', () => {
    const target = document.createElement('div');
    document.body.appendChild(target);

    const comp = mount(DataTable<SampleRow>, {
      target,
      props: {
        rows,
        columns,
        rowKey: (r) => r.id,
        exportName: 'test-autoscroll',
        autoScrollBottom: true
      }
    });
    const scrollEl = target.querySelector('[data-testid="table-scroll"]') as HTMLElement;
    Object.defineProperty(scrollEl, 'scrollHeight', { value: 1200, configurable: true });

    // Re-trigger via search filter change -> scrolls to bottom.
    const input = target.querySelector('input[type="text"]') as HTMLInputElement;
    input.value = 'door';
    input.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();
    expect(scrollEl.scrollTop).toBe(1200);

    // Sort ID asc then desc -> descending keeps user's scroll position instead of jumping to oldest row.
    const idSortBtn = Array.from(target.querySelectorAll('thead button')).find((b) => b.textContent?.includes('ID')) as HTMLButtonElement;
    scrollEl.scrollTop = 0;
    idSortBtn.click(); // asc
    flushSync();
    expect(scrollEl.scrollTop).toBe(1200);

    scrollEl.scrollTop = 42;
    idSortBtn.click(); // desc
    flushSync();
    expect(scrollEl.scrollTop).toBe(42);

    unmount(comp);
  });
});
