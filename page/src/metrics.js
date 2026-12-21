// Shared logic for the cluster dashboard and the MOS Dashboard card: asking
// the agent, merging history deltas, polling politely, and formatting.
// No dependencies; everything here also runs under plain Node for the tests.

// createLimiter lets at most `perSecond` requests start in any `window` ms:
// each start holds a slot that is given back `window` ms later. Waiting
// requests start in priority order (0 first), in order of asking within
// one priority. `take` answers null when a slot is free at once (so the
// caller need not wait a turn), else a promise. Timers are looked up when
// used, so tests can replace them.
export function createLimiter({ perSecond, window = 1000 }) {
  const waiting = [];
  let held = 0;
  const hold = () => {
    if (limiter.perSecond === Infinity) return;
    held++;
    globalThis.setTimeout(() => { held--; pump(); }, window);
  };
  const pump = () => {
    while (held < limiter.perSecond && waiting.length) {
      let best = 0;
      for (let i = 1; i < waiting.length; i++) if (waiting[i].priority < waiting[best].priority) best = i;
      const [next] = waiting.splice(best, 1);
      hold();
      next.resolve();
    }
  };
  const limiter = {
    perSecond,
    take(priority = 1) {
      if (!waiting.length && held < limiter.perSecond) { hold(); return null; }
      return new Promise(resolve => { waiting.push({ priority, resolve }); pump(); });
    },
    get waiting() { return waiting.length; },
  };
  return limiter;
}

// MOS allows its whole API 20 requests a second from one browser, MOS's own
// pages included (D-082). This page starts at most 6 in any second, so MOS's
// own pages keep at least 14. What the user sees first (status, servers,
// current metrics) and an administrator's own action go before the other
// reads when the page has to wait its turn.
export const QUERY_PER_SECOND = 6;
export const queryLimiter = createLimiter({ perSecond: QUERY_PER_SECOND });
const FIRST = new Set(['status', 'peers', 'workloads', 'metrics', 'challenge', 'desktop']);
export const queryPriority = args => FIRST.has(args[0]) ? 0 : 1;
// A request MOS answers with HTTP 429 (too many requests) is asked again:
// at most twice, after 1 and then 1.5 seconds; MOS's window is one second.
// MOS's limit stands in front of every route, so a refused request never
// reached the plugin; an administrator's sealed request is still unused and
// valid for a minute, and the agent would refuse a second use anyway.
export const RETRY_WAITS = [1000, 1500];
const ACTIONS = new Set(['challenge', 'desktop']);
export const BUSY = 'MOS is busy; try again.';

// The page never talks to the agent directly. It asks MOS to run
// `nodecontrol-ctl`, which reads the agent's root-only Unix socket.
export async function query(...args) {
  const priority = queryPriority(args);
  let res;
  for (let attempt = 0; ; attempt++) {
    const turn = queryLimiter.take(priority);
    if (turn) await turn;
    res = await fetch('/api/v1/mos/plugins/query', {
      method: 'POST',
      headers: {
        Authorization: 'Bearer ' + localStorage.getItem('authToken'),
        'Content-Type': 'application/json',
      },
      body: JSON.stringify({ command: 'nodecontrol-ctl', args, timeout: 10, parse_json: false }),
    });
    if (res.status !== 429 || attempt >= RETRY_WAITS.length) break;
    await new Promise(resolve => globalThis.setTimeout(resolve, RETRY_WAITS[attempt]));
  }
  if (res.status === 429 && ACTIONS.has(args[0])) throw new Error(BUSY);
  if (!res.ok) throw new Error('HTTP ' + res.status);
  const data = await res.json();
  if (!data.success) throw new Error(String(data.output || 'command failed'));
  return JSON.parse(String(data.output).trim());
}

// One colour per server, the same everywhere on the page. The set is the
// Okabe-Ito colour-blind-safe palette without its yellow and black, which
// do not read on both light and dark themes. Names always accompany colours.
export const PALETTE = ['#0072B2', '#E69F00', '#009E73', '#CC79A7', '#56B4E9', '#D55E00', '#7F7F7F', '#8C6BB1'];

export const LIMITS = { fine: 360, coarse: 1440, '5m': 2016, '1h': 2160 };
// Per range: the ring it reads, the window, the longest time between two
// points that is still drawn as a line (`gap`), the name of the dashed CPU
// peak line (none for 1 hour, which has no peaks), and the empty-chart text.
export const RANGES = {
  '1h': { res: 'fine', seconds: 3600, label: '1 hour', span: '1-hour', gap: 35, peak: '', empty: 'History appears within a few seconds.' },
  '24h': { res: 'coarse', seconds: 86400, label: '24 hours', span: '24-hour', gap: 150, peak: 'CPU peak in each minute', empty: 'The 24-hour history fills in one point a minute.' },
  '7d': { res: '5m', seconds: 604800, label: '7 days', span: '7-day', gap: 750, peak: 'CPU peak in each 5 minutes', empty: 'The 7-day history fills in one point every 5 minutes.' },
  '90d': { res: '1h', seconds: 7776000, label: '90 days', span: '90-day', gap: 9000, peak: 'CPU peak in each hour', empty: 'The 90-day history fills in one point an hour.' },
};

// Which ranges the switch offers: 1 hour and 24 hours always; a long range
// only when at least one server (this one included) keeps that history.
export const offeredRanges = nodes => Object.keys(RANGES).filter(key => {
  const res = RANGES[key].res;
  return res === 'fine' || res === 'coarse' || nodes.some(node => node.history?.includes(res));
});
// The range to show: the remembered one if offered, else 24 hours.
export const shownRange = (range, nodes) => offeredRanges(nodes).includes(range) ? range : '24h';

const emptySeries = () => ({ first: 0, t: [], cols: {} });
const emptyRings = () => ({ fine: emptySeries(), coarse: emptySeries(), '5m': emptySeries(), '1h': emptySeries() });

// merge adds a history answer to what is already held. It returns false when
// the answer does not continue the held points, so the caller asks again
// without a cursor.
export function merge(held, incoming, limit) {
  // An answer with nothing new may carry empty lists, null or no lists at all.
  const t = incoming.t || [];
  const cols = incoming.cols || {};
  if (incoming.full || !held.t.length) {
    held.first = incoming.first_seq || 0;
    held.t = [...t];
    held.cols = Object.fromEntries(Object.entries(cols).map(([name, values]) => [name, [...(values || [])]]));
  } else {
    if (incoming.first_seq !== held.first + held.t.length) return false;
    held.t.push(...t);
    for (const name of Object.keys(held.cols)) {
      held.cols[name].push(...(cols[name] || t.map(() => null)));
    }
  }
  const drop = held.t.length - limit;
  if (drop > 0) {
    held.first += drop;
    held.t.splice(0, drop);
    for (const values of Object.values(held.cols)) values.splice(0, drop);
  }
  return true;
}

// The versions a server says its MOS NodeControl supports. null (not an
// empty list) when it sent none, so "not reported" differs from "supports
// nothing". Entries are kept only as plain strings.
export const supportedList = value => Array.isArray(value) ? value.filter(v => typeof v === 'string') : null;

// createStore holds every server's facts, latest sample and history, and the
// cursors that make the next answer a delta.
export function createStore() {
  const store = {
    nodes: new Map(), // node ID -> node
    cursors: { fine: '', coarse: '', '5m': '', '1h': '' },
    colors: new Map(),
    ready: true,
    observedAt: 0,
    apply(answer, res = 'fine') {
      const present = new Set();
      for (const id of (answer.nodes || []).map(row => row.node_id || 'local').sort()) {
        if (!store.colors.has(id)) store.colors.set(id, store.colors.size);
      }
      let continuous = true;
      for (const row of answer.nodes || []) {
        const id = row.node_id || 'local';
        present.add(id);
        let node = store.nodes.get(id);
        // A server that had no identity yet is the same server once it has one.
        if (!node && row.local && store.nodes.has('local')) { node = store.nodes.get('local'); store.nodes.delete('local'); }
        if (!node) node = emptyRings();
        Object.assign(node, {
          id, local: !!row.local, reachable: !!row.reachable, lastSeen: row.last_seen || 0, legacy: !!row.legacy, restricted: !!row.restricted,
          hostname: row.hostname || node.hostname || '', status: row.status || '', pluginVersion: row.plugin_version || '',
          mosVersion: row.mos_version || '', supportedMos: supportedList(row.supported_mos), historySince: row.history_since || 0,
          history: Array.isArray(row.history) ? row.history.filter(r => typeof r === 'string') : [], epoch: row.epoch || '',
          resources: row.resources || null, pool: row.pool || null, color: PALETTE[store.colors.get(id) % PALETTE.length],
          dashed: store.colors.get(id) >= PALETTE.length,
        });
        if (row.static) node.static = row.static;
        if (row.current) node.current = row.current;
        // Per-workload usage (D-068); a server on an older version sends none.
        // Cleared when a server that answers sends none; for a server that is
        // off, the agent keeps sending what it last reported.
        node.workloadUsage = Array.isArray(row.workload_usage) ? row.workload_usage : null;
        if (row.legacy || row.restricted) { node.static = null; node.current = null; Object.assign(node, emptyRings()); }
        if (row.restricted) {
          node.resources = node.pool = node.workloadUsage = null;
          node.history = []; node.historySince = 0; node.supportedMos = []; node.epoch = '';
        } else if (row.series && !merge(node[res], row.series, LIMITS[res])) continuous = false;
        store.nodes.set(id, node);
      }
      for (const id of [...store.nodes.keys()]) if (!present.has(id)) store.nodes.delete(id);
      store.cursors[res] = continuous ? (answer.cursor || '') : '';
      store.ready = answer.ready !== false;
      store.observedAt = answer.observed_at || 0;
      return store.list();
    },
    // This server first, then the others by name.
    list() {
      return [...store.nodes.values()].sort((a, b) => (b.local - a.local) || name(a).localeCompare(name(b)) || a.id.localeCompare(b.id));
    },
    reset() { store.nodes.clear(); for (const key of Object.keys(store.cursors)) store.cursors[key] = ''; },
  };
  return store;
}

export const name = node => node.hostname || (node.id === 'local' ? 'This server' : node.id.slice(0, 8));

// state: online, offline (shown with its last data) or update (an older
// MOS NodeControl that cannot send full metrics).
export const state = node => !node.reachable ? 'offline' : node.restricted ? 'restricted' : node.legacy ? 'update' : 'online';

// Said where a pool percentage is shown.
export const POOL_HINT = 'Pool percent: space in use out of the space that can be used, as the df command shows it. Space a filesystem keeps back for the system is not counted.';

// One pool in numbers. `reserved_bytes` is free space only root may use (the
// 5 % an ext4 filesystem keeps back); servers up to 0.9.15 do not send it.
// In use is what holds data. The percentage is the one `df` prints: in use
// out of in use plus available, so the reserve counts on neither side.
export function poolFacts(pool) {
  const total = pool?.total_bytes || 0, available = pool?.available_bytes || 0;
  const reserved = Math.min(Math.max(pool?.reserved_bytes || 0, 0), Math.max(total - available, 0));
  const used = Math.max(total - available - reserved, 0), usable = total - reserved;
  return { total, available, reserved, used, usable, pct: total ? (usable ? Math.min(100, 100 * used / usable) : 100) : null };
}

// The plain numbers the cards and the summary show, whichever kind of
// answer the server gave.
export function facts(node) {
  const c = node.current, r = node.resources;
  const pools = c?.pools?.length ? c.pools : node.pool ? [node.pool] : [];
  const out = {
    threads: node.static?.threads || r?.logical_cpus || 0,
    cpu: c ? c.cpu : null,
    steal: c?.cpu_steal > 0 ? c.cpu_steal : null,
    load: c ? c.load : r?.load_1m != null ? [r.load_1m, null, null] : null,
    memTotal: c?.memory_total_bytes ?? r?.memory_total_bytes ?? null,
    memUsed: c ? c.memory_used_bytes : (r?.memory_total_bytes != null && r?.memory_available_bytes != null ? r.memory_total_bytes - r.memory_available_bytes : null),
    memCached: c?.memory_cached_bytes ?? null,
    swapTotal: c?.swap_total_bytes ?? null, swapUsed: c?.swap_used_bytes ?? null,
    rx: c?.rx_primary ?? null, tx: c?.tx_primary ?? null, rxAll: c?.rx_all ?? null, txAll: c?.tx_all ?? null,
    temp: c?.temp_c ?? null, uptime: c?.uptime_seconds ?? null,
    pools,
    // The server started a moment ago and has not found its pools yet: an
    // empty list then means "not known", not "none".
    poolsPending: c?.pools_pending === true,
    poolTotal: pools.reduce((sum, p) => sum + poolFacts(p).total, 0),
    poolUsed: pools.reduce((sum, p) => sum + poolFacts(p).used, 0),
    poolUsable: pools.reduce((sum, p) => sum + poolFacts(p).usable, 0),
  };
  out.memPct = out.memTotal ? 100 * out.memUsed / out.memTotal : null;
  out.poolPct = out.poolTotal ? (out.poolUsable ? Math.min(100, 100 * out.poolUsed / out.poolUsable) : 100) : null;
  return out;
}

// summary adds up the servers that are online. Cluster CPU is weighted by
// each server's thread count.
export function summary(nodes) {
  const out = { total: nodes.length, online: 0, threads: 0, cpu: null, memUsed: 0, memTotal: 0, poolUsed: 0, poolTotal: 0, poolsPending: 0, rx: 0, tx: 0, net: false };
  let busy = 0, weighed = 0;
  for (const node of nodes) {
    if (!node.reachable) continue;
    out.online++;
    const f = facts(node);
    out.threads += f.threads;
    if (f.cpu != null && f.threads) { busy += f.cpu * f.threads; weighed += f.threads; }
    if (f.memTotal != null && f.memUsed != null) { out.memTotal += f.memTotal; out.memUsed += f.memUsed; }
    out.poolTotal += f.poolTotal; out.poolUsed += f.poolUsed;
    // Servers whose pools are not read yet are missing from the two sums.
    if (f.poolsPending) out.poolsPending++;
    if (f.rx != null) { out.rx += f.rx; out.tx += f.tx; out.net = true; }
  }
  if (weighed) out.cpu = busy / weighed;
  return out;
}

// column returns one history column as chart points [{t, v}]; derive lets a
// caller compute a value from several columns (memory percent, for one).
export function column(node, res, pick) {
  const held = node[res];
  if (!held?.t.length) return [];
  const get = typeof pick === 'function' ? i => pick(held.cols, i, node) : i => held.cols[pick]?.[i];
  const out = [];
  for (let i = 0; i < held.t.length; i++) {
    const v = get(i);
    if (v != null && Number.isFinite(v)) out.push({ t: held.t[i], v });
  }
  return out;
}

export const METRICS = {
  cpu: { label: 'CPU', unit: '%', max: 100, pick: 'cpu', format: v => pct(v) },
  memory: {
    label: 'Memory', unit: '%', max: 100, format: v => pct(v),
    pick: (cols, i, node) => {
      const total = (node.static?.memory_total_bytes || node.current?.memory_total_bytes || 0) / 2 ** 20;
      return total ? Math.min(100, 100 * cols.mem_used?.[i] / total) : null;
    },
  },
  network: { label: 'Network', unit: 'B/s', pick: (cols, i) => (cols.rx?.[i] ?? 0) + (cols.tx?.[i] ?? 0), format: v => rate(v) },
};

// createPoller runs `run` every `interval` ms while the document is visible:
// never two at once, paused while hidden, resumed at once when shown again,
// and slowed to `slow` ms after `failures` errors in a row.
export function createPoller(run, opts = {}) {
  const { interval = 5000, slow = 30000, failures = 3 } = opts;
  const doc = 'doc' in opts ? opts.doc : globalThis.document;
  const setTimer = opts.setTimer || ((fn, ms) => globalThis.setTimeout(fn, ms));
  const clearTimer = opts.clearTimer || (id => globalThis.clearTimeout(id));
  let timer = null, flying = false, failed = 0, stopped = true, again = false;
  const visible = () => !doc || doc.visibilityState !== 'hidden';
  const tick = async () => {
    timer = null;
    if (stopped || !visible()) return;
    if (flying) { again = true; return; }
    flying = true;
    try { await run(); failed = 0; } catch { failed++; }
    flying = false;
    if (stopped || !visible()) return;
    if (again) { again = false; tick(); return; }
    timer = setTimer(tick, failed >= failures ? slow : interval);
  };
  const cancel = () => { if (timer !== null) { clearTimer(timer); timer = null; } };
  const onVisibility = () => { if (!visible()) cancel(); else if (!stopped && timer === null && !flying) tick(); };
  return {
    start() {
      if (!stopped) return;
      stopped = false; failed = 0;
      doc?.addEventListener?.('visibilitychange', onVisibility);
      tick();
    },
    stop() {
      stopped = true; again = false;
      cancel();
      doc?.removeEventListener?.('visibilitychange', onVisibility);
    },
    // Ask now (a range or view change), without waiting for the next turn.
    now() { if (stopped) return; cancel(); tick(); },
    get failures() { return failed; },
    get running() { return !stopped; },
  };
}

// Formatting: %, GiB, MB/s, °C and plain durations.
const fixed = (v, digits) => v.toLocaleString(undefined, { maximumFractionDigits: digits, minimumFractionDigits: 0 });
export const dash = '—';
export const pct = v => v == null || !Number.isFinite(v) ? dash : fixed(v, v < 10 ? 1 : 0) + ' %';
export function bytes(v) {
  if (v == null || !Number.isFinite(v)) return dash;
  const gib = v / 2 ** 30;
  if (gib >= 1024) return fixed(gib / 1024, 2) + ' TiB';
  if (gib >= 1) return fixed(gib, gib < 10 ? 2 : 1) + ' GiB';
  return fixed(v / 2 ** 20, 0) + ' MiB';
}
export const usage = (used, total) => used == null || !total ? dash : `${bytes(used)} of ${bytes(total)}`;
export function rate(v) {
  if (v == null || !Number.isFinite(v)) return dash;
  if (v >= 1e6) return fixed(v / 1e6, v < 1e7 ? 2 : 1) + ' MB/s';
  if (v >= 1e3) return fixed(v / 1e3, 0) + ' kB/s';
  return fixed(v, 0) + ' B/s';
}
export const temp = v => v == null ? dash : fixed(v, 0) + ' °C';
export const load = values => !values ? dash : values.filter(v => v != null).map(v => v.toFixed(2)).join(' · ');
export function duration(seconds) {
  if (seconds == null || !Number.isFinite(seconds) || seconds < 0) return dash;
  const d = Math.floor(seconds / 86400), h = Math.floor(seconds % 86400 / 3600), m = Math.floor(seconds % 3600 / 60);
  if (d) return `${d} d ${h} h`;
  if (h) return `${h} h ${m} min`;
  return m ? `${m} min` : `${Math.floor(seconds)} s`;
}
export const clock = seconds => seconds ? new Date(seconds * 1000).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) : dash;
export const dateTime = seconds => seconds ? new Date(seconds * 1000).toLocaleString() : dash;
export function ago(seconds, now = Date.now() / 1000) {
  if (!seconds) return 'never';
  const gone = Math.max(0, now - seconds);
  return gone < 90 ? 'just now' : duration(gone) + ' ago';
}
