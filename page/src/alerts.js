// The Notifications section of Manage: what the agent's alert settings look
// like on the form and back. A limit of 0 means "off" to the agent; the form
// keeps a number in the box either way so turning a limit on has a start value.
export const LIMITS = [
  { key: 'pool_percent', label: 'The pool is at least this full', unit: '%', min: 50, max: 99, start: 90 },
  { key: 'cpu_temp_c', label: 'The CPU is at least this warm', unit: '°C', min: 40, max: 110, start: 85 },
  { key: 'memory_percent', label: 'Memory in use is at least', unit: '%', min: 50, max: 99, start: 95 },
];

// The storage notices (D-063): parity without a successful sync for a number
// of days, and a pool expected to fill within two weeks. Both are left out of
// the settings while off.
export const PARITY = { key: 'parity_days', label: 'A pool with parity has had no successful sync for', unit: 'days', min: 1, max: 90, start: 7 };

export function fromSettings(settings = {}) {
  const form = { peers: !!settings.peers, send: ['always', 'never'].includes(settings.send) ? settings.send : 'auto', pool_missing: !!settings.pool_missing, tasks: !!settings.tasks, grace: !!settings.grace, forecast: !!settings.forecast };
  const on = {}, values = {};
  for (const limit of LIMITS) {
    const value = Number(settings[limit.key]) || 0;
    on[limit.key] = value > 0;
    values[limit.key] = value > 0 ? value : limit.start;
  }
  // Kept on the form, not with the limits above, so on and values hold
  // exactly the three limits of the This server list.
  const days = Number(settings[PARITY.key]) || 0;
  form.parity = days > 0;
  form.parity_days = days > 0 ? days : PARITY.start;
  return { form, on, values };
}

// toSettings checks the numbers here so the message names the field; the
// agent checks them again.
export function toSettings(form, on, values) {
  const out = { peers: !!form.peers, send: form.send, pool_missing: !!form.pool_missing };
  // Left out while off, so the settings keep the form a 0.9.15 agent knows.
  if (form.tasks) out.tasks = true;
  if (form.grace) out.grace = true; // D-061, also left out while off
  for (const limit of LIMITS) {
    if (!on[limit.key]) { out[limit.key] = 0; continue; }
    const value = Number(values[limit.key]);
    if (!Number.isInteger(value) || value < limit.min || value > limit.max) {
      throw new Error(`${limit.label}: enter a whole number from ${limit.min} to ${limit.max}.`);
    }
    out[limit.key] = value;
  }
  if (form.forecast) out.forecast = true;
  if (form.parity) {
    const value = Number(form.parity_days);
    if (!Number.isInteger(value) || value < PARITY.min || value > PARITY.max) {
      throw new Error(`${PARITY.label}: enter a whole number of days from ${PARITY.min} to ${PARITY.max}.`);
    }
    out[PARITY.key] = value;
  }
  return out;
}

// watchState is the one line under the buttons.
export function watchState(view = {}) {
  const s = view.settings || {};
  const storage = s[PARITY.key] > 0 || !!s.forecast;
  const local = LIMITS.some(limit => s[limit.key] > 0) || s.pool_missing || storage;
  const tasks = s.tasks ? 'A task that finishes or fails on this server gives a notification.' : '';
  if (!s.peers && !local) return tasks ? `No server or limit is being watched. ${tasks}` : 'Nothing is being watched.';
  const parts = [];
  if (s.peers) {
    const n = view.watching || 0;
    parts.push(n ? `Watching ${n} linked server${n === 1 ? '' : 's'}. ${view.sender ? 'This server sends the notice when one stops answering.' : 'Another server sends the notice when one stops answering.'}`
      : 'No linked server to watch yet.');
  }
  if (local) parts.push('Limits for this server are checked once a minute.');
  if (storage) parts.push('Parity and pool growth are read from MOS every 30 minutes.');
  if (tasks) parts.push(tasks);
  return parts.join(' ');
}
