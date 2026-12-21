// The automatic pairing lock (OL-030): what the page offers and says. The
// agent decides when to lock; the page only shows what the agent reports
// under `pairing_auto_lock` and sends the chosen period. Pure functions.

// The agent counts the period from the last pairing, the last unlock of
// pairing or the last change of this setting, whichever is latest
// (federation/autolock.go); the words say so (OL-065 as seen in MOS).
export const COUNTED = 'after the last pairing, unlock or change of this setting, whichever was latest';

export const AUTOLOCK_CHOICES = [
  { minutes: 0, label: 'Never (lock it yourself)' },
  { minutes: 15, label: '15 minutes' },
  { minutes: 60, label: '1 hour' },
  { minutes: 240, label: '4 hours' },
  { minutes: 1440, label: '24 hours' },
];

// period says a number of minutes the way a person would.
export function period(minutes) {
  const n = Number(minutes) || 0;
  if (n > 0 && n % 1440 === 0) return n === 1440 ? '24 hours' : `${n / 1440} days`;
  if (n > 0 && n % 60 === 0) return n === 60 ? '1 hour' : `${n / 60} hours`;
  return n === 1 ? '1 minute' : `${n} minutes`;
}

// choices: the fixed list, plus the period in force when it is not on it.
export function autoLockChoices(status, limit = 0) {
  const now = Number(status?.minutes) || 0;
  if (limit) {
    const choices = [{minutes: 0,label: 'Use the full ' + period(limit)}, {minutes: 5,label: 'After 5 minutes without a new link'}];
    if (now && now !== 5) choices.push({minutes: now,label: now < limit ? 'After ' + period(now) : 'Earlier setting capped at ' + period(limit)});
    return choices;
  }
  if (AUTOLOCK_CHOICES.some(c => c.minutes === now)) return AUTOLOCK_CHOICES;
  return [...AUTOLOCK_CHOICES, { minutes: now, label: period(now) }].sort((a, b) => a.minutes - b.minutes);
}

const clock = (time, show) => {
  const d = new Date(time);
  return Number.isNaN(d.getTime()) ? String(time) : show(d);
};

// autoLockLines: the sentences under the pairing lock. `locked` is the lock
// as the agent reports it now; `show` formats a Date.
export function autoLockLines(status, locked, show = d => d.toLocaleString(), limit = 0) {
  const s = status || {};
  const lines = [];
  if (limit) {
    if (s.problem) return [{warn:true,text:'The shorter timeout is unavailable. Choose a setting again. Pairing still closes after ' + period(limit) + ' at most.'}];
    if (locked && s.locked_at) lines.push({text:'This server closed pairing at ' + clock(s.locked_at,show) + '.'});
    if (s.minutes >= limit) lines.push({text:'The earlier setting of ' + period(s.minutes) + ' cannot extend pairing beyond ' + period(limit) + '.'});
    if (!locked && s.minutes > 0 && s.minutes < limit) lines.push({text:'Pairing can close earlier, after ' + period(s.minutes) + ' without a new link.'});
    return lines;
  }
  if (s.problem) {
    lines.push({ warn: true, text: `The automatic pairing lock is off, because its setting could not be read (${s.problem}). Choose a period again to turn it on. A lock that is on stays on.` });
    return lines;
  }
  if (locked && s.locked_at) {
    lines.push({ text: `This server locked pairing by itself at ${clock(s.locked_at, show)}, ${period(s.locked_after)} ${COUNTED}. Unlock pairing to add another server.` });
  }
  if (!s.minutes) return lines;
  if (!locked && s.at) {
    lines.push({ text: `Pairing will lock itself at ${clock(s.at, show)}, ${period(s.minutes)} ${COUNTED}. A new pairing or unlock moves that time.` });
  } else if (locked && !s.locked_at) {
    lines.push({ text: `The automatic lock is set to ${period(s.minutes)}. It starts to count when pairing is unlocked.` });
  }
  return lines;
}
