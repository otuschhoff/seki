import { flushSync, mount, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { AccessGroupInfo, BadgeDirectoryEntry } from '../../types';
import { summarizeCompanies } from '../companies';
import CompaniesView from './CompaniesView.svelte';

const sampleBadges: BadgeDirectoryEntry[] = [
  { company_id: 1, company_name: 'Acme GmbH', employee_no: 1, badge_id: '00113', display_name: 'Alice', ad_username: 'alice', access_group_id: 7, access_group_name: 'Engineering', active: true },
  { company_id: 1, company_name: 'Acme GmbH', employee_no: 2, badge_id: '00114', display_name: 'Bob', access_group_id: 7, access_group_name: 'Engineering', active: false },
  { company_id: 2, company_name: 'Contractor AG', employee_no: 9, badge_id: '00900', display_name: 'Carol', access_group_id: 9, active: true }
];

const sampleGroups: AccessGroupInfo[] = [
  { id: 7, name: 'Engineering', state: 'active', active: true, deleted: false, users_total: 2, active_badges: 1, door_count: 4, rule_count: 1 },
  { id: 9, name: 'Contractors', state: 'active', active: true, deleted: false, users_total: 1, active_badges: 1, door_count: 2, rule_count: 1 }
];

describe('CompaniesView & summarizeCompanies', () => {
  afterEach(() => {
    document.body.innerHTML = '';
    localStorage.clear();
  });

  it('aggregates companies with active badges, AD counts, and clickable links to groups and members', () => {
    const companies = summarizeCompanies(sampleBadges, sampleGroups);
    expect(companies).toHaveLength(2);
    expect(companies[0]).toMatchObject({ id: 1, name: 'Acme GmbH', active_badges: 1, badges_total: 2, ad_matched: 1 });
    expect(companies[0].groups).toEqual([{ id: 7, name: 'Engineering', members: 2 }]);

    const onOpenGroup = vi.fn();
    const onOpenBadge = vi.fn();
    const target = document.createElement('div');
    document.body.appendChild(target);

    const comp = mount(CompaniesView, {
      target,
      props: {
        companies,
        selectedId: '1',
        onSelect: vi.fn(),
        onOpenGroup,
        onOpenBadge,
        onRefresh: vi.fn()
      }
    });
    flushSync();

    const groupLink = Array.from(target.querySelectorAll('aside button')).find((b) => b.textContent?.includes('Engineering')) as HTMLButtonElement;
    groupLink.click();
    expect(onOpenGroup).toHaveBeenCalledWith('7');

    const memberLink = Array.from(target.querySelectorAll('aside button')).find((b) => b.textContent?.includes('Alice')) as HTMLButtonElement;
    memberLink.click();
    expect(onOpenBadge).toHaveBeenCalledWith('00113');

    unmount(comp);
  });
});
