import assert from 'node:assert/strict';
import { quotaReferences, quotaFlatTailTarget } from '../server/public/account-history.js';
const day = 86400_000, week = 7 * day;
const p = (at, remaining, resetsAt = week) => ({ at, remaining, resetsAt });
const lines = points => quotaReferences(points, 0, 14 * day);
assert.deepEqual(lines([p(0, 100), p(day, 100), p(2 * day, 80)]),
  [{ from: 0, to: week, remainingFrom: 100, remainingTo: 0 }], 'full plateau keeps original anchor');
const extra = lines([p(0, 100), p(day, 40), p(2 * day, 100), p(3 * day, 100)]);
assert.equal(extra.length, 2);
assert.equal(extra[0].to, 2 * day, 'early reset cuts off old line');
assert.equal(extra[1].from, 2 * day, 'unchanged deadline does not override observed refill');
assert.equal(extra[1].to, 9 * day);
assert.equal(extra[1].remainingFrom, 100);
assert.equal(extra[1].remainingTo, 0);
assert.equal(lines([p(0, 100), p(day, 20), p(2 * day, 95)])[1].from, 2 * day, 'refill can be sampled below 100');
assert.equal(lines([p(6 * day, 50), p(8 * day, 40, 14 * day)])[1].from, week, 'changed window detects a reset even after heavy use');
assert.equal(lines([p(2 * day, 60)])[0].from, 0, 'deadline reconstructs missed start');
assert.equal(lines([p(0, 100), p(day, null), p(2 * day, 70)]).length, 1);
assert.deepEqual(lines([p(0, 80, null)]), [], 'no fabricated cycle without evidence');
assert.deepEqual(lines([]), []);
for (const span of [day, week, 30 * day]) {
 const [line] = quotaReferences([p(0, 100)], day / 2, span);
 assert.equal(line.from, day / 2);
 assert.equal(line.to, Math.min(week, span));
 assert.ok(Math.abs((line.remainingFrom - line.remainingTo) / (line.to - line.from) - 100 / week) < 1e-12);
}
assert.equal(lines([p(0, 100), p(day, 80, week + 1000), p(2 * day, 60, week - 1000), p(3 * day, 40, week + 3000)]).length, 1, 'deadline jitter does not restart references');
const plateau = lines([p(0, 100), p(day, 20), p(2 * day, 100, 9 * day), p(3 * day, 100, 10 * day), p(4 * day, 90, 10 * day + 1000)]);
assert.equal(plateau.length, 2, 'advancing full-quota deadline is still one refill');
assert.equal(plateau[1].from, 2 * day);
assert.equal(plateau[1].to, 9 * day, 'full plateau must retain the first refill anchor');
assert.equal(lines([p(0, 100), p(day, 80), p(2 * day, 60, 9 * day)]).length, 1, 'deadline correction without refill or expiry cannot start a cycle');
// Google can revise remaining quota upwards without moving the reset deadline.
const hour = day / 24, fiveHours = 5 * hour;
const google = (points, window, from = 0, to = day) => quotaReferences(points, from, to, window);
const shortCycle = [p(hour, 65, fiveHours), p(2 * hour, 68, fiveHours)];
const [clipped] = google(shortCycle, '5h', hour, 3 * hour);
assert.deepEqual(clipped, { from: hour, to: 3 * hour, remainingFrom: 80, remainingTo: 40 });
assert.deepEqual(google([...shortCycle, p(6 * hour, 75, 10 * hour)], '5h'), [
  { from: 0, to: fiveHours, remainingFrom: 100, remainingTo: 0 },
  { from: fiveHours, to: 10 * hour, remainingFrom: 100, remainingTo: 0 },
]);
assert.deepEqual(google([p(day, 78), p(2 * day, 79)], 'weekly', 0, week), [
  { from: 0, to: week, remainingFrom: 100, remainingTo: 0 },
]);
const idle = [p(hour, 100, 6 * hour), p(2 * hour, 100, 7 * hour), p(3 * hour, 90, 7.5 * hour)];
assert.equal(google(idle.slice(0, 2), '5h')[0].from, hour, 'rolling idle deadlines keep one reference');
assert.deepEqual(google(idle, '5h'), [
  { from: 2.5 * hour, to: 7.5 * hour, remainingFrom: 100, remainingTo: 0 },
], 'first use fixes the deadline after an idle period');
assert.deepEqual(google([p(hour, 80, null), p(2 * hour, 100, null)], '5h'), [
  { from: 2 * hour, to: 7 * hour, remainingFrom: 100, remainingTo: 0 },
], 'an observed refill can anchor a window without a reported reset');
assert.deepEqual(google([p(hour, 80, null), p(2 * hour, 80, fiveHours)], '5h'), [
  { from: 0, to: fiveHours, remainingFrom: 100, remainingTo: 0 },
], 'a later deadline can identify the active cycle');
const early = google([p(hour, 40, fiveHours), p(2 * hour, 100, null), p(3 * hour, 90, 7.5 * hour)], '5h');
assert.equal(early[0].to, 2.5 * hour);
assert.equal(early[1].from, early[0].to, 'the corrected Google cycle does not overlap its predecessor');
for (const value of [80, 100]) assert.deepEqual(google([p(hour, value, null)], '5h'), []);
for (const window of ['daily', null]) assert.deepEqual(google(shortCycle, window), []);
// Idle periods hold the last observed quota horizontally up to `to`, without
// extending across error gaps or long offline windows.
const twoHours = 2 * hour;
assert.equal(quotaFlatTailTarget([p(0, 80)], hour, twoHours), hour, 'flat tail extends inside the 2h idle window');
assert.equal(quotaFlatTailTarget([p(0, 80)], twoHours + 6 * 60_000, twoHours), null, 'stale offline tail is not fabricated');
assert.equal(quotaFlatTailTarget([p(0, 80), { at: hour, remaining: null }], hour + 60_000, twoHours), null, 'error tail stays a gap');
assert.equal(quotaFlatTailTarget([p(hour, 80)], hour, twoHours), null, 'no zero-width tail');
console.log('quota reference tests passed');
