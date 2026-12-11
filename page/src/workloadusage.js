// Per-workload usage and destination suggestions (F-10, D-068): wording only.
import { dash } from './metrics.js';

// usageFor finds a workload's reading; null when the server sent none for
// it (shown as a dash, never as zero).
export function usageFor(list, item) {
  if (!Array.isArray(list) || !item) return null;
  return list.find(w => w.kind === item.kind && w.name === item.name) || null;
}

export const coresText = cores => (typeof cores === 'number' && Number.isFinite(cores) && cores >= 0)
  ? `${cores < 10 ? cores.toFixed(2) : cores.toFixed(1)} cores` : dash;

// suggestionLines: the plan's advice as sentences; [] when there is none.
export function suggestionLines(plan, names = id => id) {
  const s = plan?.suggestion;
  if (!s) return [];
  // While the plan itself is refused (a refusing tie or a failed check), the
  // advice does not say the destination is chosen: nothing can move yet.
  const refused = (plan.ties || []).some(t => t.refused) || (plan.checks || []).some(c => !c.ok);
  const tail = s.pick === plan.destination ? (refused ? '' : ' That is the one chosen.') : ` You chose ${names(plan.destination)}; the choice is yours.`;
  const lines = [s.pick
    ? `Suggested destination: ${names(s.pick)}: ${s.why}.${tail}`
    : `No suggestion: ${s.why}.`];
  for (const r of s.ranked || []) lines.push(`${names(r.node)}: ${r.memory_after_mib} MiB memory and ${r.space_after_mib} MiB pool space free after the move`);
  for (const l of s.left || []) lines.push(`${names(l.node)}: left out, ${l.why}`);
  return lines;
}
