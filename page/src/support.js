// This is a new, closed projection. Never spread an inventory, task, error,
// audit entry or view into a shareable report. Even map keys must be ours.
const choice = (value, allowed) => allowed.includes(value) ? value : 'unknown';
const version = value => typeof value === 'string' && /^\d{1,4}\.\d{1,4}\.\d{1,4}(-stable)?$/.test(value) ? value : 'unknown';

function counts(items, field, allowed) {
  const totals = {};
  for (const item of items || []) {
    const key = choice(item?.[field], allowed);
    totals[key] = (totals[key] || 0) + 1;
  }
  return totals;
}

function server(snapshot, alias) {
  return {
    server: alias,
    status: choice(snapshot.status, ['ok', 'stopped', 'degraded', 'error', 'warning', 'unreachable']),
    inventory: choice(snapshot.inventory_status, ['ok', 'partial', 'locked', 'restricted', 'unavailable', 'error']),
    workloads: snapshot.inventory_status === 'ok'
      ? counts(snapshot.workloads, 'kind', ['lxc', 'docker', 'compose', 'vm']) : null,
  };
}

export function supportReport(data) {
  const index = data.peer_error || !data.task_node ? -1 : data.peers.findIndex(p => p.id === data.task_node);
  return {
    format: 'mos-nodecontrol-support-1',
    plugin: version(data.plugin_version),
    mos: version(data.mos_version),
    local: server(data.local, 'local'),
    peers: data.peer_error ? null : data.peers.map((peer, i) => ({
      // The peer list can contain the last successful reading after a
      // disconnect. Only a current response can supply health and counts.
      ...server(peer.reachable === true ? peer : {
        status: peer.reachable === false ? 'unreachable' : 'unknown', inventory_status: 'unavailable',
      }, 'peer-' + (i + 1)),
      reachable: typeof peer.reachable === 'boolean' ? peer.reachable : null,
    })),
    selected_server: data.task_node && data.task_node === data.local.id ? 'local'
      : index >= 0 ? 'peer-' + (index + 1) : 'unknown',
    migrations: data.control_error ? null : counts(data.migrations, 'phase',
      ['owner', 'fencing', 'fenced', 'relinquished', 'transferred', 'cleaned']),
    tasks: data.task_error ? null : counts(data.tasks, 'state',
      ['queued', 'running', 'succeeded', 'failed', 'interrupted', 'cancelled']),
    needs_resume: data.task_error ? null : data.tasks.filter(t => t.needs_resume === true).length,
  };
}
