import { describe, expect, it } from 'vitest';
import { createNavHistory, pushNavHistory, stepNavHistory, type NavEntry } from './history';

const dash: NavEntry = { section: 'dashboard', selectedId: null, doorTerminalFilter: null, doorGroupFilter: null };
const term: NavEntry = { section: 'terminals', selectedId: '0100', doorTerminalFilter: null, doorGroupFilter: null };
const doors: NavEntry = { section: 'doors', selectedId: null, doorTerminalFilter: 'SiteA', doorGroupFilter: null };
const grp: NavEntry = { section: 'groups', selectedId: '9', doorTerminalFilter: null, doorGroupFilter: null };

describe('NavHistory', () => {
  it('supports push, back, forward, deduplication, and branch truncation', () => {
    let h = createNavHistory(dash);
    h = pushNavHistory(h, dash); // duplicate ignored
    expect(h.stack).toHaveLength(1);

    h = pushNavHistory(h, term);
    h = pushNavHistory(h, doors);
    expect(h.index).toBe(2);

    h = stepNavHistory(h, -1);
    expect(h.stack[h.index]).toEqual(term);

    h = stepNavHistory(h, 1);
    expect(h.stack[h.index]).toEqual(doors);

    // Go back once, then navigate to a new branch -> forward entry is truncated.
    h = stepNavHistory(h, -1);
    h = pushNavHistory(h, grp);
    expect(h.stack).toEqual([dash, term, grp]);
    expect(h.index).toBe(2);
  });
});
