// The automatic pairing lock (OL-030): what the page offers and says. The
// agent decides when to lock; the page only shows what the agent reports
// under `pairing_auto_lock` and sends the chosen period. Pure functions.

export const AUTOLOCK_CHOICES = [
  { minutes: 0, label: 'Never (lock it yourself)' },
  { minutes: 15, label: '15 minutes after the last pairing' },
  { minutes: 60, label: '1 hour after the last pairing' },
  { minutes: 240, label: '4 hours after the last pairing' },
  { minutes: 1440, label: '24 hours after the last pairing' },
];

// period says a number of minutes the way a person would.
export function period(minutes) {
  const n = Number(minutes) || 0;
  if (n > 0 && n % 1440 === 0) return n === 1440 ? '24 hours' : `${n / 1440} days`;
  if (n > 0 && n % 60 === 0) return n === 60 ? '1 hour' : `${n / 60} hours`;
  return n === 1 ? '1 minute' : `${n} minutes`;
}

// choices: the fixed list, plus the period in force when it is not on it.
export function autoLockChoices(status) {
  const now = Number(status?.minutes) || 0;
  if (AUTOLOCK_CHOICES.some(c => c.minutes === now)) return AUTOLOCK_CHOICES;
  return [...AUTOLOCK_CHOICES, { minutes: now, label: `${period(now)} after the last pairing` }].sort((a, b) => a.minutes - b.minutes);
}

const clock = (time, show) => {
  const d = new Date(time);
  return Number.isNaN(d.getTime()) ? String(time) : show(d);
};

// autoLockLines: the sentences under the pairing lock. `locked` is the lock
// as the agent reports it now; `show` formats a Date.
export function autoLockLines(status, locked, show = d => d.toLocaleString()) {
  const s = status || {};
  const lines = [];
  if (s.problem) {
    lines.push({ warn: true, text: `The automatic pairing lock is off, because its setting could not be read (${s.problem}). Choose a period again to turn it on. A lock that is on stays on.` });
    return lines;
  }
  if (locked && s.locked_at) {
    lines.push({ text: `This server locked pairing by itself at ${clock(s.locked_at, show)}, ${period(s.locked_after)} after the last pairing. Unlock pairing to add another server.` });
  }
  if (!s.minutes) return lines;
  if (!locked && s.at) {
    lines.push({ text: `Pairing will lock itself at ${clock(s.at, show)}, ${period(s.minutes)} after the last pairing. A new pairing moves that time.` });
  } else if (locked && !s.locked_at) {
    lines.push({ text: `The automatic lock is set to ${period(s.minutes)}. It starts to count when pairing is unlocked.` });
  }
  return lines;
}
