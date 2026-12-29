import { describe, expect, it } from 'vitest';
import { buildCSV, formatBytes, formatTimestamp, formatUptime, neutralizeCSVCell } from './format';

describe('format helpers', () => {
  it('neutralizes spreadsheet formula prefixes and escapes quotes in CSV cells', () => {
    expect(neutralizeCSVCell('=CMD()')).toBe("'=CMD()");
    expect(neutralizeCSVCell('+1+2')).toBe("'+1+2");
    expect(neutralizeCSVCell('-100')).toBe("'-100");
    expect(neutralizeCSVCell('@SUM(A1)')).toBe("'@SUM(A1)");
    expect(neutralizeCSVCell('Main, "North"')).toBe('"Main, ""North"""');
    expect(buildCSV(['A', 'B'], [['=1', 'ok']])).toBe("A,B\r\n'=1,ok\r\n");
  });

  it('formats bytes, uptime, and ISO timestamps cleanly', () => {
    expect(formatBytes(0)).toBe('0 B');
    expect(formatBytes(1536)).toBe('1.5 KiB');
    expect(formatUptime(90061)).toBe('1d 1h 1m');
    expect(formatUptime(42)).toBe('42s');
    expect(formatTimestamp('2026-04-20T09:30:00Z')).toBe('2026-04-20 09:30:00Z');
    expect(formatTimestamp('0001-01-01T00:00:00Z')).toBe('-');
  });
});
