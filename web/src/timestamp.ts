export function parseRFC3339Nano(raw: unknown) {
  if (typeof raw !== "string" || raw.trim() !== raw) return undefined;
  // The Go read handler formats RFC3339Nano. Date.parse alone also accepts
  // incomplete dates, normalized invalid days and loses sub-ms precision.
  const match = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.(\d{1,9}))?(Z|[+-](?:[01]\d|2[0-3]):[0-5]\d)$/.exec(raw);
  if (!match) return undefined;
  const [, y, m, d, h, min, sec, fraction = "", zone] = match;
  const year = Number(y), month = Number(m), day = Number(d);
  const leap = year % 4 === 0 && (year % 100 !== 0 || year % 400 === 0);
  const days = [31, leap ? 29 : 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31];
  if (month < 1 || month > 12 || day < 1 || day > days[month - 1] ||
      Number(h) > 23 || Number(min) > 59 || Number(sec) > 59) return undefined;
  const milliseconds = Date.parse(`${y}-${m}-${d}T${h}:${min}:${sec}${zone}`);
  if (!Number.isFinite(milliseconds)) return undefined;
  return { raw, nanos: BigInt(milliseconds) * 1_000_000n + BigInt(fraction.padEnd(9, "0")) };
}
