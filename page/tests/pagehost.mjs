// A MOS host double for tests of the whole plugin page: it answers the
// page's `nodecontrol-ctl` queries from a table the test owns, opens the
// sealed administrator requests the way the agent would, and records both.
// Timers run only when the test says so. No browser, no network.
import assert from 'node:assert/strict';
import { webcrypto } from 'node:crypto';
import { readFile } from 'node:fs/promises';
import { createRenderer, h } from 'vue';
import { element, load, settle } from './host.mjs';

// Like host.mjs's renderer, but an element also keeps its tag under tagName,
// as in a browser: host.mjs stores props on the node itself, so an input's
// "type" attribute overwrites the node's own type.
const tagged = (type, value) => Object.assign(element(type, value), { tagName: type.toUpperCase() });
function remove(child) {
  if (child.parent) child.parent.children.splice(child.parent.children.indexOf(child), 1);
  child.parent = null;
}
const renderer = createRenderer({
  createElement: type => tagged(type), createText: value => element('#text', value),
  createComment: () => element('#comment'), patchProp(node, key, _previous, value) { node[key] = value; },
  parentNode: node => node.parent,
  nextSibling: node => node.parent?.children[node.parent.children.indexOf(node) + 1],
  setText: (node, value) => { node.text = value; },
  setElementText: (node, value) => { node.text = value; node.children = []; },
  remove,
  insert(node, parent, anchor) {
    remove(node);
    node.parent = parent;
    if (anchor) parent.children.splice(parent.children.indexOf(anchor), 0, node);
    else parent.children.push(node);
  },
});

export const pin = letter => letter.repeat(64);

export function removalFacts(request, overrides = {}) {
  return { node_id: request.id, fingerprint: request.pin, allow: {}, profiles: [], tasks: [],
    notify: request.tell ? ['id-nas-c'] : [], review: { review_id: 'sample-local-review' }, ...overrides };
}

export function removalRequests(letter, tell = false) {
  const fields = { pin: pin(letter), id: 'id-nas-' + letter, ...(tell ? { tell } : {}) };
  return [{ action: 'removal-review', ...fields }, { action: 'remove', ...fields, removal_review: 'sample-local-review' }];
}
export const messages = JSON.parse(await readFile(new URL('../src/locales/en.json', import.meta.url))).plugin_nodecontrol;

// openPage mounts Plugin.vue. `replies` maps the first query word to an
// answer or to a function of the arguments; `onAdmin(request)` answers a
// sealed administrator action (throw a string to refuse it). With `clock`
// (see tests/ratelimit.mjs), timers under 2 seconds wait for that clock and
// each query's start time is kept in host.times; `refuse(args)` may answer a
// query with an HTTP status (as MOS's request limit does, before the agent).
export async function openPage({ replies, onAdmin = () => true, stored = {}, http = false, clock = null, refuse = () => 0 } = {}) {
  const key = await webcrypto.subtle.generateKey({ name: 'ECDH', namedCurve: 'P-256' }, false, ['deriveBits']);
  const serverPublic = Buffer.from(await webcrypto.subtle.exportKey('raw', key.publicKey)).toString('base64url');
  if (!globalThis.crypto) globalThis.crypto = webcrypto;
  globalThis.Document = class {}; globalThis.ShadowRoot = class {};
  const token = 'fixture.' + Buffer.from(JSON.stringify({ id: 7, username: 'fixture-admin' })).toString('base64url') + '.fixture';
  const store = new Map([['authToken', token], ...Object.entries(stored)]);
  globalThis.localStorage = { getItem: k => store.get(k) ?? null, setItem: (k, v) => store.set(k, String(v)) };
  const host = { sent: [], queries: [], times: [], confirms: [], confirm: true, store, tick: null, polls: [] };
  globalThis.confirm = text => { host.confirms.push(text); return host.confirm; };
  const realTimeout = globalThis.setTimeout, realInterval = globalThis.setInterval, realClear = globalThis.clearInterval, realClearTimeout = globalThis.clearTimeout;
  globalThis.setInterval = fn => { host.tick ??= fn; return 1; };
  globalThis.clearInterval = () => {};
  globalThis.setTimeout = (fn, ms) => { if (ms >= 2000) { host.polls.push(fn); return host.polls.length; } return clock ? clock.add(fn, ms) : realTimeout(fn, 0); };
  globalThis.clearTimeout = id => { if (typeof id === 'string') clock?.clear(id); else if (host.polls[id - 1]) host.polls[id - 1] = null; };
  if (http) globalThis.location = { protocol: 'http:', href: 'http://nas-a/plugins/nodecontrol', hostname: 'nas-a' };
  globalThis.fetch = async (path, opts) => {
    assert.equal(path, '/api/v1/mos/plugins/query');
    const { command, args } = JSON.parse(opts.body);
    assert.equal(command, 'nodecontrol-ctl');
    host.queries.push(args.join(' '));
    if (clock) host.times.push(clock.now);
    const status = refuse(args);
    if (status) return { ok: false, status, json: async () => ({}) };
    let result = replies[args[0]];
    if (typeof result === 'function') result = result(args);
    if (args[0] === 'challenge') result = serverPublic;
    if (args[0] === 'desktop') {
      assert.ok(!args.join(' ').includes(token), 'the MOS session must stay inside the sealed request');
      const client = await webcrypto.subtle.importKey('raw', Buffer.from(args[2], 'base64url'), { name: 'ECDH', namedCurve: 'P-256' }, false, []);
      const shared = await webcrypto.subtle.deriveBits({ name: 'ECDH', public: client }, key.privateKey, 256);
      const aes = await webcrypto.subtle.importKey('raw', await webcrypto.subtle.digest('SHA-256', shared), 'AES-GCM', false, ['decrypt']);
      const request = JSON.parse(new TextDecoder().decode(await webcrypto.subtle.decrypt({ name: 'AES-GCM', iv: Buffer.from(args[3], 'base64url') }, aes, Buffer.from(args[4], 'base64url'))));
      assert.equal(request.token, token);
      delete request.token;
      host.sent.push(request);
      try { result = await onAdmin(request); } catch (refusal) { return { ok: true, json: async () => ({ success: false, output: String(refusal) }) }; }
    }
    if (result === undefined) return { ok: true, json: async () => ({ success: false, output: 'unknown command ' + args[0] }) };
    return { ok: true, json: async () => ({ success: true, output: JSON.stringify(result) }) };
  };
  const { component: Page } = await load('Plugin.vue');
  const app = renderer.createApp(Page);
  app.config.globalProperties.$t = (key, params = {}) => {
    const id = key.split('.')[1];
    assert.ok(Object.hasOwn(messages, id), 'missing translation ' + key);
    return messages[id].replace(/\{(\w+)\}/g, (_, field) => params[field]);
  };
  // Stand-ins for MOS's Vuetify components, with the element and class the
  // real ones render, so the page's text form sees buttons as buttons.
  const stand = (tag, cls) => ({ setup: (_, { slots }) => () => h(tag, cls ? { class: cls } : null, slots.default?.()) });
  for (const [name, tag, cls] of [['VCard', 'div', 'v-card'], ['VCardTitle', 'div', 'v-card-title'], ['VCardText', 'div', 'v-card-text'], ['VChip', 'span', 'v-chip'],
    ['VSpacer', 'div', 'v-spacer'], ['VBtn', 'button', 'v-btn'], ['VIcon', 'i', 'v-icon'], ['VAlert', 'div', 'v-alert'], ['VTable', 'table', 'v-table']]) app.component(name, stand(tag, cls));
  const root = element('root');
  app.mount(root);
  await settle(12);
  host.app = app; host.root = root;
  // refresh plays the page's 10-second tick.
  host.refresh = async () => { await host.tick(); await settle(12); };
  host.settle = () => settle(12);
  host.close = () => {
    app.unmount();
    Object.assign(globalThis, { setTimeout: realTimeout, setInterval: realInterval, clearInterval: realClear, clearTimeout: realClearTimeout });
    delete globalThis.location;
  };
  return host;
}
