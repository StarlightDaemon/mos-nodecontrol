// A comparison belongs to a single unlocked interval and request. Only
// the agent authorizes enrollment. The page can shorten what it shows
// while waiting for a fresh answer, never extend the agent's time limit.
export function sameComparison(before, current) {
  return !!before && !!current && before.state === 'pending' && current.state === 'pending' &&
    ['id', 'hostname', 'endpoint', 'fingerprint', 'code'].every(k => before[k] && before[k] === current[k]) &&
    (before.code_digits ?? 6) === (current.code_digits ?? 6);
}

// Keep only display metadata for the current visit. A name or address
// cannot establish a link. Require a later registry reading and an exact
// fingerprint, keeping local membership distinct from peer reachability.
export function trackComparisons(previous, state, reading) {
  const tracked = new Map(previous.map(item => [item.fingerprint, item]));
  for (const { fingerprint, hostname, endpoint } of [...state.requests, ...state.outgoing]) {
    if (!fingerprint) continue;
    tracked.delete(fingerprint);
    tracked.set(fingerprint, { fingerprint, hostname, endpoint, reading });
  }
  return [...tracked.values()].slice(-40); // 32 outgoing plus eight incoming
}

export function pairingProgress(tracked, state, peers, reading, unavailable) {
  const pending = state?.requests || [];
  const waiting = state?.outgoing || [];
  const comparing = waiting.length > 0 || pending.some(r => r.state === 'pending');
  const active = new Set([...pending, ...waiting].map(r => r.fingerprint));
  const outcomes = tracked.filter(item => !active.has(item.fingerprint)).map(item => {
    const entry = peers.find(p => p.peer?.fingerprint === item.fingerprint);
    const status = unavailable ? 'Linked server list unavailable' :
      reading <= item.reading ? 'Checking the local link' :
      !entry ? 'No local link confirmed' :
      entry.reachable === true ? 'Linked here and reachable' : 'Linked here, reachability unconfirmed';
    return { ...item, status };
  });
  const step = comparing ? 2 : pending.length || outcomes.length ? 3 : 1;
  return { step, outcomes };
}

const validCode = item => {
  const digits = item.code_digits ?? 6;
  return typeof item.code === 'string' && (digits === 6 && /^\d{3} \d{3}$/.test(item.code) ||
    digits === 10 && /^\d{3} \d{3} \d{4}$/.test(item.code));
};

// Return the earliest local deadline. A relative lifetime avoids relying
// on the browser and server agreeing about wall time. Older agents supply
// only individual request lifetimes. They round the current second down.
export function comparisonLifetime(state) {
  if (!state || !Array.isArray(state.requests) || !Array.isArray(state.outgoing) ||
      !Array.isArray(state.servers) || !state.scan || !state.discovery) return 0;
  const pending = state.requests.filter(r => r.state === 'pending');
  const items = [...pending, ...state.outgoing];
  if (state.pairing_locked) return items.length ? 0 : Infinity;
  let seconds = state.pairing_seconds_left ?? Infinity;
  if (seconds !== Infinity && (!Number.isSafeInteger(seconds) || seconds <= 0 || seconds > 600)) return 0;
  const known = new Set();
  for (const item of items) {
    if (!item.id || known.has(item.id) || !item.fingerprint || !item.hostname || !item.endpoint ||
        !validCode(item) || !Number.isSafeInteger(item.seconds_left) || item.seconds_left > 600 || item.seconds_left < 2) return 0;
    known.add(item.id);
    seconds = Math.min(seconds, item.seconds_left - 1);
  }
  return seconds * 1000;
}

// A delayed read must never restore an expired code or a superseded
// selection. Start counting before the query, including any queue delay.
export function pairingReader({ read, apply, clear, available }) {
  let version = 0, poll, expiry, valid = () => false;
  const reset = (message = '') => {
    version++;
    clearTimeout(poll);
    clearTimeout(expiry);
    valid = () => false;
    clear(message);
  };
  const expired = 'The comparison time ended. Check pairing again before continuing.';
  const unavailable = 'Pairing status is unavailable. Check again before comparing codes.';
  const current = () => available() && valid();
  const load = async (...args) => {
    if (!available()) { reset(); return false; }
    const requested = ++version;
    clearTimeout(poll);
    const started = Date.now();
    const tick = performance.now();
    try {
      const state = await read(...args);
      if (requested !== version) return false;
      if (!available()) { reset(); return false; }
      const lifetime = comparisonLifetime(state);
      const remaining = () => lifetime - Math.max(0, Date.now() - started, performance.now() - tick);
      if (!(remaining() > 0)) { reset(lifetime ? expired : unavailable); return false; }
      clearTimeout(expiry);
      const fresh = () => remaining() > 0;
      valid = fresh;
      apply(state);
      // Retain the old deadline while another query is outstanding. An
      // unanswered refresh must never leave a code available indefinitely.
      if (Number.isFinite(lifetime)) expiry = setTimeout(() => {
        if (valid === fresh) reset(expired);
      }, Math.max(0, Math.ceil(remaining())));
      if (state.outgoing.length || state.requests.some(r => r.state !== 'one-sided') || state.scan.running) {
        poll = setTimeout(() => requested === version && load(), 2000);
      }
      return true;
    } catch {
      if (requested === version) reset(unavailable);
      return false;
    }
  };
  return { load, current, reset };
}
