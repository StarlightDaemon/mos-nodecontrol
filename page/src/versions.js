// The "Versions" section of the Cluster view: which MOS and MOS NodeControl
// version every server runs, and whether that server's own MOS NodeControl
// lists its MOS version as supported. Pure functions, no dependencies.
//
// Each server is judged only by its own list. A server on 0.9.14 sends no
// list (supportedMos is null); nobody guesses for it from another server.
// Every string here may come from another server: it is only ever shown as
// text, never as markup.
import { name } from './metrics.js';

const plain = /^(\d+)\.(\d+)\.(\d+)$/;

// Plain X.Y.Z as numbers, or null for anything else.
export const parseVersion = text => {
  const m = plain.exec(typeof text === 'string' ? text : '');
  return m ? [Number(m[1]), Number(m[2]), Number(m[3])] : null;
};

// -1, 0 or 1; null when either side is not plain X.Y.Z (then they are just
// "different", never "older").
export function compareVersions(a, b) {
  const x = parseVersion(a), y = parseVersion(b);
  if (!x || !y) return null;
  for (let i = 0; i < 3; i++) if (x[i] !== y[i]) return x[i] < y[i] ? -1 : 1;
  return 0;
}

export const NOT_REPORTED = 'Not reported (older MOS NodeControl)';
export const SUPPORT_TEXT = { yes: 'Yes', no: 'No', unreported: NOT_REPORTED, unknown: 'Unknown (MOS version not known)' };

// yes / no, judged from the server's own list; unreported when it sent no
// list; unknown when the list is there but the MOS version is not.
export function supports(node) {
  if (!Array.isArray(node.supportedMos)) return 'unreported';
  if (!node.mosVersion) return 'unknown';
  return node.supportedMos.includes(node.mosVersion) ? 'yes' : 'no';
}

export const rows = nodes => nodes.map(node => ({
  id: node.id, name: name(node), local: !!node.local, reachable: !!node.reachable,
  mos: node.mosVersion || '', plugin: node.pluginVersion || '', support: supports(node),
}));

const distinct = values => [...new Set(values)];
const listed = (nodes, field) => nodes.filter(node => node[field]).map(node => `${name(node)} ${node[field]}`).join(', ');

// The warnings above the table. Each is empty (or an empty list) unless true.
export function warnings(nodes) {
  const plugins = distinct(nodes.map(node => node.pluginVersion).filter(Boolean));
  const mos = distinct(nodes.map(node => node.mosVersion).filter(Boolean));
  return {
    plugins: plugins.length > 1
      ? `Servers run different versions of MOS NodeControl: ${listed(nodes, 'pluginVersion')}. Update the older ones; until then some features are missing on them.` : '',
    unsupported: nodes.filter(node => supports(node) === 'no').map(node =>
      `${name(node)} runs MOS ${node.mosVersion}, which its MOS NodeControl ${node.pluginVersion || '(version not reported)'} does not list as supported. Its agent will not start after a restart until MOS NodeControl is updated on it.`),
    mos: mos.length > 1 ? `Servers run different MOS versions: ${listed(nodes, 'mosVersion')}.` : '',
  };
}

// "Supported by MOS NodeControl 0.9.15: 0.6.3-stable, 0.6.4-stable." once per
// distinct plugin version among the servers that sent a list.
export function supportedLines(nodes) {
  const seen = new Map();
  for (const node of nodes) {
    if (!Array.isArray(node.supportedMos)) continue;
    const key = node.pluginVersion || '';
    if (!seen.has(key)) seen.set(key, node.supportedMos);
  }
  return [...seen].map(([plugin, list]) =>
    `Supported by MOS NodeControl ${plugin || '(version not reported)'}: ${list.length ? list.join(', ') : 'no MOS version'}.`);
}
