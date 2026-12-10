// Guided rolling update (F-03 phases 2 and 3, D-070). The checklist lives in
// this browser only (localStorage); no server holds a plan for others. The
// target is always this server's own MOS NodeControl version.

export const KEY = 'nodecontrol.rolling';

const label = node => node?.hostname || node?.id?.slice(0, 8) || 'a server';

// plan starts a checklist: every other server that answers and runs another
// version, in name order. A server that does not answer is left out (it
// could not be asked, and the checklist would wait on it); it is named
// beside the button (notAnswering).
export function plan(nodes, target) {
  const order = nodes.filter(n => !n.local && n.id && n.reachable && n.pluginVersion && n.pluginVersion !== target)
    .sort((a, b) => label(a).localeCompare(label(b))).map(n => n.id);
  return { target, order, done: [] };
}

// notAnswering names the other servers left out of a new checklist.
export const notAnswering = nodes => nodes.filter(n => !n.local && n.id && !n.reachable).map(label);

// back: the server answers, reports healthy and runs the target version.
export const back = (node, target) => !!node && node.reachable && node.status === 'ok' && node.pluginVersion === target;

// view says where the checklist stands.
export function view(state, nodes) {
  if (!state?.target || !Array.isArray(state.order)) return null;
  const byId = new Map(nodes.map(n => [n.id, n]));
  const current = state.order.find(id => !state.done.includes(id)) || '';
  const node = byId.get(current);
  const rows = state.order.map(id => {
    const n = byId.get(id);
    const state_ = state.done.includes(id) ? 'done' : id === current ? 'current' : 'waiting';
    return { id, name: n ? label(n) : id.slice(0, 8), version: n?.pluginVersion || '', state: state_ };
  });
  if (!current) return { target: state.target, rows, current: null, finished: true };
  return {
    target: state.target, rows, finished: false,
    current: { id: current, name: node ? label(node) : current.slice(0, 8), version: node?.pluginVersion || '', reachable: !!node?.reachable, back: back(node, state.target) },
  };
}

export const next = state => {
  const current = state.order.find(id => !state.done.includes(id));
  return current ? { ...state, done: [...state.done, current] } : state;
};

export const waitText = (current, target) => {
  if (current.back) return `${current.name} answers with MOS NodeControl ${target} and reports healthy. Move its workloads back if you moved them away, then go on.`;
  if (!current.reachable) return `Waiting for ${current.name} to answer again (it may be restarting MOS NodeControl).`;
  return `Waiting for ${current.name} to run ${target}; it runs ${current.version || 'an unknown version'} now.`;
};

export function load(storage) {
  try { const v = JSON.parse(storage.getItem(KEY) || 'null'); return v && typeof v.target === 'string' && Array.isArray(v.order) && Array.isArray(v.done) ? v : null; } catch { return null; }
}
export const save = (storage, state) => storage.setItem(KEY, state ? JSON.stringify(state) : '');
