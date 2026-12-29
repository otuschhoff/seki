import { flushSync, mount, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { AccessGroupInfo } from '../../types';
import GroupsView from './GroupsView.svelte';

const sampleGroups: AccessGroupInfo[] = [
  {
    id: 1,
    code: '1',
    name: 'All Access',
    state: 'active',
    active: true,
    deleted: false,
    users_total: 3,
    active_badges: 1,
    door_count: 52,
    all_doors: true,
    rule_count: 1,
    schedule: '00:00-23:59 Mon-Sun',
    doors: [
      {
        rule_id: 'sql-1-1',
        terminal_idx: 32123,
        door_name: 'ALL doors',
        wildcard: true,
        from_hhmm: '00:00',
        to_hhmm: '23:59',
        day_mask: '1111111',
        days: 'Mon-Sun',
        source: 'sql'
      }
    ],
    members: [
      { company_id: 1, employee_no: 10, badge_id: '0', display_name: 'Unassigned A', active: false },
      { company_id: 1, employee_no: 11, badge_id: '0', display_name: 'Unassigned B', active: false },
      { company_id: 1, employee_no: 12, badge_id: '00113', display_name: 'Active User', active: true }
    ]
  }
];

describe('GroupsView', () => {
  afterEach(() => {
    document.body.innerHTML = '';
  });

  it('renders groups and members cleanly even when multiple members share badge_id "0"', () => {
    const target = document.createElement('div');
    document.body.appendChild(target);

    const comp = mount(GroupsView, {
      target,
      props: {
        groups: sampleGroups,
        selectedId: null,
        isAdmin: false,
        onSelect: vi.fn(),
        onRefresh: vi.fn()
      }
    });
    flushSync();

    expect(target.querySelectorAll('tbody tr')).toHaveLength(1);
    const headers = Array.from(target.querySelectorAll('thead th')).map((th) => th.textContent?.trim());
    expect(headers).toEqual(['Name', 'State', 'Active Badges', 'Total Users', 'Doors', 'Rules', 'ID', 'Code']);
    expect(target.textContent).toContain('All Access');
    expect(target.textContent).toContain('Unassigned A');
    expect(target.textContent).toContain('Unassigned B');
    expect(target.textContent).toContain('Active User');

    unmount(comp);
  });
});
