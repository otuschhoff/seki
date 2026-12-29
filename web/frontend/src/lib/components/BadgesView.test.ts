import { flushSync, mount, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { AccessGroupInfo, BadgeDirectoryEntry } from '../../types';
import BadgesView from './BadgesView.svelte';

const sampleGroups: AccessGroupInfo[] = [
  { id: 9, code: '9', name: 'SNEU LGN', state: 'active', active: true, deleted: false, users_total: 2, active_badges: 1, door_count: 5, rule_count: 1 }
];

const sampleBadges: BadgeDirectoryEntry[] = [
  {
    company_id: 1,
    company_name: 'Socionext Langen',
    employee_no: 1,
    badge_id: '00113',
    display_name: 'Active Alice',
    ad_username: 'alice',
    access_group: '9',
    access_group_name: 'SNEU LGN',
    active: true
  },
  {
    company_id: 1,
    company_name: 'Socionext Langen',
    employee_no: 2,
    badge_id: '0',
    display_name: 'Inactive Bob',
    access_group: '9',
    access_group_name: 'SNEU LGN',
    active: false
  }
];

describe('BadgesView', () => {
  afterEach(() => {
    document.body.innerHTML = '';
    localStorage.clear();
  });

  it('links Access Group via string access_group code and dims inactive badge rows', () => {
    const onOpenGroup = vi.fn();
    const target = document.createElement('div');
    document.body.appendChild(target);

    const comp = mount(BadgesView, {
      target,
      props: {
        badges: sampleBadges,
        groups: sampleGroups,
        selectedId: null,
        onSelect: vi.fn(),
        onOpenCompany: vi.fn(),
        onOpenGroup,
        onRefresh: vi.fn()
      }
    });
    flushSync();

    const rows = target.querySelectorAll('tbody tr');
    expect(rows).toHaveLength(2);
    expect(rows[0].className).not.toContain('text-slate-500');
    expect(rows[1].className).toContain('text-slate-500');

    const groupBtn = Array.from(rows[0].querySelectorAll('button')).find((b) => b.textContent?.trim() === 'SNEU LGN') as HTMLButtonElement;
    expect(groupBtn).toBeDefined();
    groupBtn.click();
    expect(onOpenGroup).toHaveBeenCalledWith('9');

    unmount(comp);
  });
});
