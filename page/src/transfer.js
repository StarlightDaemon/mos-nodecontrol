import { duration } from './metrics.js';

const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB'];
const amount = n => {
  let i = 0;
  while (n >= 1024 && i < units.length - 1) { n /= 1024; i++; }
  return n.toLocaleString(undefined, { maximumFractionDigits: 2 }) + ' ' + units[i];
};
const count = v => Number.isSafeInteger(v) && v >= 0;
const stages = new Map([
  ['waiting', 'Waiting for the destination'],
  ['sending', 'Sending the archive'],
  ['verifying', 'Awaiting destination verification'],
  ['incomplete', 'Archive stream interrupted'],
  ['handover', 'Awaiting handover confirmation'],
]);

// Read only the current authenticated history. A saved detail, old event
// or percentage is never a live measurement or an ownership decision.
export function archiveProgress(rows) {
  if (!Array.isArray(rows)) return null;
  const candidates = rows.filter(job => job?.transfer && job.state === 'running' &&
    ['move', 'auto-move', 'resume-move', 'evacuate'].includes(job.operation));
  if (candidates.length !== 1) return null;
  const job = candidates[0];
  const { stage, length, offset, sent, bytes_per_second: rate = 0, seconds_left: left = 0, idle_seconds: idle = 0 } = job.transfer;
  if (typeof job.id !== 'string' || !job.id || !stages.has(stage) ||
      ![length, offset, sent, rate, left, idle].every(count) || offset >= length || sent > length - offset ||
      (stage === 'waiting' && (sent || offset)) || (stage === 'verifying' && sent !== length - offset)) return null;

  const sending = stage === 'sending' && sent < length - offset;
  const bar = (sending || stage === 'incomplete') && sent < length - offset;
  const percent = bar ? Math.min(99, Math.floor(100 * ((offset + sent) / length))) : null;
  const title = stage === 'sending' && !sending ? 'Finishing the archive stream' : stages.get(stage);
  const measures = [amount(length) + ' archive'];
  if (offset) measures.push('Resumed at ' + amount(offset));
  if (sent) measures.push(amount(sent) + ' sent this attempt');
  if (sending && idle >= 10) measures.push('No new bytes for ' + duration(idle));
  else if (sending && rate && sent) {
    measures.push(amount(rate) + '/s average');
    if (left && left <= 86400 && Math.ceil((length - offset - sent) / rate) === left) {
      measures.push('About ' + duration(left) + ' left to send');
    }
  }
  const note = stage === 'incomplete' ? 'Wait for the task result. Check both servers before using Resume.'
    : stage === 'handover' ? 'The destination confirmed preparation. Keep both copies under move control.'
    : stage === 'waiting' ? 'The destination can request the archive or verify an existing copy.'
    : 'The source measures bytes sent. The move still needs destination confirmation.';
  return { id: job.id, job, title, measures, percent, note };
}
