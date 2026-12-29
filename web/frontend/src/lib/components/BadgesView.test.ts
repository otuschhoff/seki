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

  it('filters badges by allowed Door via multi-select Doors picker', () => {
    const target = document.createElement('div');
    document.body.appendChild(target);

    const comp = mount(BadgesView, {
      target,
      props: {
        badges: [
          ...sampleBadges,
          {
            company_id: 2,
            company_name: 'Visitor Co',
            employee_no: 99,
            badge_id: '00555',
            display_name: 'No Access Carl',
            active: true
          }
        ],
        groups: [
          {
            ...sampleGroups[0],
            doors: [{ door_id: '0102', terminal_idx: 1, from_hhmm: '00:00', to_hhmm: '23:59', day_mask: '1111111', days: 'Mon-Sun' }]
          }
        ],
        doors: [
          { index: 1, door_id: '0102', address: 'AB', gid: 1, did: 2, name: 'Server Room', active: true, access_enabled: true, controller_id: '0100', source: 'sql' }
        ],
        selectedId: null,
        onSelect: vi.fn(),
        onRefresh: vi.fn()
      }
    });
    flushSync();

    expect(target.querySelectorAll('tbody tr')).toHaveLength(3);
    (target.querySelector('[data-testid="badges-door-filter-btn"]') as HTMLButtonElement).click();
    flushSync();
    const doorLbl = Array.from(target.querySelectorAll('label')).find((l) => l.textContent?.includes('Server Room'))!;
    const cb = doorLbl.querySelector('input[type="checkbox"]') as HTMLInputElement;
    cb.checked = true;
    cb.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();

    expect(target.querySelectorAll('tbody tr')).toHaveLength(2);
    expect(target.textContent).not.toContain('No Access Carl');

    unmount(comp);
  });
});
