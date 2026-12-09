// Remote maintenance (OL-057, D-069): wording only. The receiving server
// makes every check again; the page only asks twice and names the server.

export const ACTIONS = {
  update: 'Update MOS NodeControl',
  restart: 'Restart',
  shutdown: 'Shut down',
};

// runningCount counts the running workloads a linked server reported, the
// same way the receiving server counts its own.
export const runningCount = node => (node?.workloads?.items || []).filter(w => String(w.state || '').toLowerCase() === 'running').length;

const WORDS = { update: 'update MOS NodeControl', restart: 'restart', shutdown: 'shut down' };

const plural = (n, word) => `${n} ${word}${n === 1 ? '' : 's'}`;

// confirmTexts are the two questions asked before a remote action.
export function confirmTexts(action, server, running, version) {
  const first = {
    update: `Update MOS NodeControl on ${server} to ${version}? MOS on ${server} downloads and installs it with its own plugin update, as its Update button does. Only that exact version is accepted.`,
    restart: `Restart ${server}? MOS on ${server} stops its workloads and pools in its own order and starts again. Workloads it starts at boot start again.`,
    shutdown: `Shut down ${server}? MOS on ${server} stops its workloads and pools and powers off. Nothing here can turn it on again.`,
  }[action];
  const second = `Second confirmation: ${WORDS[action]} on ${server}, where ${plural(running, 'workload')} ${running === 1 ? 'runs' : 'run'} now. ${server} checks again and refuses if anything changed.`;
  return [first, second];
}

export const remoteOutcome = (answer = {}, server) => answer.accepted
  ? `${server} accepted: ${answer.message}.`
  : `${server} refused: ${answer.message}.`;

export const allowWords = (a = {}) => {
  const on = ['update', 'restart', 'shutdown'].filter(k => a[k]);
  return on.length ? 'Linked servers may ask this server to: ' + on.map(k => WORDS[k]).join(', ') + '.' : 'Linked servers cannot ask this server for any maintenance action.';
};
