// Mount the actual compiled Vue page with a small MOS host double. The host
// supplies translations, Vuetify slots and the plugin query response envelope.
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { createRenderer, h, nextTick } from 'vue';
import { compileScript, parse } from 'vue/compiler-sfc';

const source = await readFile(new URL('../src/Plugin.vue', import.meta.url), 'utf8');
const messages = JSON.parse(await readFile(new URL('../src/locales/en.json', import.meta.url)));
const { descriptor, errors } = parse(source);
assert.deepEqual(errors, []);
const compiled = compileScript(descriptor, { id: 'test', inlineTemplate: true });
const code = compiled.content.replace(/from ['"]vue['"]/g, 'from ' + JSON.stringify(import.meta.resolve('vue')));
const { default: Page } = await import('data:text/javascript;base64,' + Buffer.from(code).toString('base64'));

function element(type, text = '') { return { type, text, children: [], parent: null }; }
function remove(child) {
  if (child.parent) child.parent.children.splice(child.parent.children.indexOf(child), 1);
  child.parent = null;
}
const renderer = createRenderer({
  createElement: element, createText: text => element('#text', text),
  createComment: () => element('#comment'), patchProp() {},
  parentNode: node => node.parent,
  nextSibling: node => node.parent?.children[node.parent.children.indexOf(node) + 1],
  setText: (node, text) => { node.text = text; },
  setElementText: (node, text) => { node.text = text; node.children = []; },
  remove,
  insert(node, parent, anchor) {
    remove(node);
    node.parent = parent;
    if (anchor) parent.children.splice(parent.children.indexOf(anchor), 0, node);
    else parent.children.push(node);
  },
});
function text(node) { return [node.text, ...node.children.map(text)].join(' '); }
const workloads = { status: 'ok', items: [{ name: 'frontend', kind: 'docker', state: 'running', compose: 'project' }] };
const replies = {
  status: { status: 'ok', node_id: 'local-node', resources: { logical_cpus: 4 }, pool: { name: 'pool', state: 'mounted' } },
  peers: [{ peer: { node_id: 'remote-node', fingerprint: 'pin' }, reachable: false,
    node: { resources: {}, workloads: { status: 'partial', items: [], unavailable: ['lxc'] } } }],
  workloads, tasks: [{ id: 'job', operation: 'inventory-refresh', state: 'succeeded', progress: 100, updated_at: new Date().toISOString() }],
};
let refresh;
globalThis.setInterval = callback => { refresh = callback; return 1; };
globalThis.clearInterval = () => {};
globalThis.localStorage = { getItem: () => null };
globalThis.fetch = async (path, opts) => {
  assert.equal(path, '/api/v1/mos/plugins/query');
  assert.equal(opts.method, 'POST');
  const { command, args } = JSON.parse(opts.body);
  assert.equal(command, 'nodecontrol-ctl');
  return { ok: true, json: async () => ({ success: true, output: JSON.stringify(replies[args[0]]) }) };
};
const app = renderer.createApp(Page);
app.config.globalProperties.$t = (key, params = {}) => {
  const id = key.split('.')[1];
  assert.ok(Object.hasOwn(messages.plugin_nodecontrol, id), 'missing translation ' + key);
  return messages.plugin_nodecontrol[id].replace(/\{(\w+)\}/g, (_, field) => params[field]);
};
for (const name of ['VCard','VCardTitle','VCardText','VChip','VSpacer','VBtn','VIcon','VAlert','VTable']) {
  app.component(name, { setup: (_, { slots }) => () => h('div', slots.default?.()) });
}
const root = element('root');
app.mount(root);
try {
  await new Promise(resolve => setImmediate(resolve));
  await nextTick();
  for (const label of ['local-node','remote-node','Offline','frontend','project','inventory-refresh','100%','Inventory unavailable for']) {
    assert.ok(text(root).includes(label), 'missing rendered field ' + label);
  }
  replies.status = { status: 'stopped' };
  await refresh();
  await nextTick();
  assert.ok(text(root).includes('Agent not running'));
  assert.ok(!text(root).includes('frontend'));
  console.log('PASS dashboard renders node, stale peer, inventory, task history and stopped state');
} finally { app.unmount(); }
