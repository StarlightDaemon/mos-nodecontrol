// Storage health on the Cluster view (D-063): what MOS already knows about
// each server's disks and parity, and when each pool will be full at its
// recent rate. Plain functions, so the tests run them under Node.

const plural = (n, word) => `${n} ${word}${n === 1 ? '' : 's'}`;

// ago says how long before now (Unix seconds) a time was, roughly.
export function ago(time, now = Date.now() / 1000) {
  if (!time) return '';
  const s = Math.max(0, now - time);
  if (s < 3600) return 'less than an hour ago';
  if (s < 86400 * 2) return plural(Math.floor(s / 3600), 'hour') + ' ago';
  return plural(Math.floor(s / 86400), 'day') + ' ago';
}

// diskHealth is one short sentence about a disk's sector counts.
export function diskHealth(d = {}) {
  const parts = [];
  if (d.reallocated > 0) parts.push(plural(d.reallocated, 'reallocated sector'));
  if (d.pending > 0) parts.push(plural(d.pending, 'pending sector'));
  if (d.uncorrectable > 0) parts.push(plural(d.uncorrectable, 'uncorrectable sector'));
  if (d.reported > 0) parts.push(plural(d.reported, 'reported uncorrectable error'));
  if (parts.length) return 'Needs attention: ' + parts.join(', ');
  if (d.reallocated == null && d.pending == null && d.uncorrectable == null) return 'No sector counts from MOS';
  return 'No sector problems reported';
}

export function temperature(d = {}) {
  return d.temp_c == null ? '—' : `${d.temp_c} °C`;
}

function run(word, r, now) {
  if (!r) return `No ${word} seen yet`;
  return `Last ${word} ${ago(r.time, now)}${r.outcome === 'ok' ? '' : ', failed'}`;
}

// parity is what the Parity column says for a pool.
export function parity(p, now) {
  if (!p) return 'No SnapRAID parity';
  const parts = [];
  if (p.running) parts.push('SnapRAID is running now');
  parts.push(run('sync', p.sync, now));
  if (p.sync && p.sync.outcome !== 'ok' && p.good_sync) parts.push(`last successful sync ${ago(p.good_sync, now)}`);
  parts.push(run('scrub', p.scrub, now));
  if (p.check) {
    const errors = (p.check.errors || 0) + (p.check.unrecoverable || 0);
    parts.push(errors ? `last check found ${plural(errors, 'error')}` : `last check: ${p.check.status || 'no errors'}`);
  }
  return parts.join('; ');
}

// forecast is what the Forecast column says for a pool.
export function forecast(f = {}) {
  switch (f.state) {
    case 'rising': return f.days === 0 ? 'Full within a day at the rate of the last two weeks' : `Full in about ${plural(f.days, 'day')} at the rate of the last two weeks`;
    case 'steady': return 'Not expected to fill within a year';
    case 'learning': return 'Forecast after a week of readings';
    default: return 'No forecast: plugin storage is not on a pool';
  }
}

// servers turns the agent's answer into one block per server.
export function servers(answer = {}, now = Date.now() / 1000) {
  return (answer.nodes || []).map(n => {
    const block = { id: n.node_id, name: n.hostname || (n.local ? 'this server' : 'A linked server'), local: !!n.local, note: '', disks: [], pools: [] };
    if (!n.reachable) { block.note = 'Not answering.'; return block; }
    if (!n.supported) { block.note = 'Update MOS NodeControl on this server to see its storage.'; return block; }
    if (!n.observed_at) { block.note = 'Not read yet: the first reading is taken 30 seconds after the plugin starts.'; return block; }
    if (n.smart !== 'smartd') block.note = 'MOS’s disk monitor (smartd) has no readings on this server.';
    block.disks = (n.disks || []).map(d => ({ name: d.name || 'unknown disk', model: d.model || '—', temp: temperature(d), health: diskHealth(d), attention: !!d.attention,
      updated: d.updated ? `MOS read it ${ago(d.updated, now)}` : '' }));
    block.pools = (n.pools || []).map(p => ({ name: p.name, parity: parity(p.parity, now), forecast: forecast(p.forecast), soon: p.forecast?.state === 'rising' && p.forecast.days <= 14 }));
    return block;
  });
}

// attention counts what needs a look, for the line above the blocks.
export function attention(blocks = []) {
  let disks = 0, pools = 0;
  for (const b of blocks) { disks += b.disks.filter(d => d.attention).length; pools += b.pools.filter(p => p.soon).length; }
  const parts = [];
  if (disks) parts.push(`${plural(disks, 'disk')} need${disks === 1 ? 's' : ''} attention`);
  if (pools) parts.push(`${plural(pools, 'pool')} may be full within 14 days`);
  return parts.join('; ');
}
