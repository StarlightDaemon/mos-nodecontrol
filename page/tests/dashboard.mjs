// Mount the actual compiled Vue page with a small MOS host double. The host
// supplies translations, Vuetify slots and the plugin query response envelope.
import assert from 'node:assert/strict';
import { webcrypto } from 'node:crypto';
import { readFile } from 'node:fs/promises';
import { createRenderer, h, nextTick } from 'vue';
import { compileScript, parse } from 'vue/compiler-sfc';

const source = await readFile(new URL('../src/Plugin.vue', import.meta.url), 'utf8');
const messages = JSON.parse(await readFile(new URL('../src/locales/en.json', import.meta.url)));
const { descriptor, errors } = parse(source);
assert.deepEqual(errors, []);
const compiled = compileScript(descriptor, { id: 'test', inlineTemplate: true });
const code = compiled.content.replace("'./operator.js'", JSON.stringify(new URL('../src/operator.js',import.meta.url).href)).replace(/from ['"]vue['"]/g, 'from ' + JSON.stringify(import.meta.resolve('vue')));
const { default: Page } = await import('data:text/javascript;base64,' + Buffer.from(code).toString('base64'));

function element(type, text = '') { return { type, text, children: [], parent: null, addEventListener() {}, options: [] }; }
function remove(child) {
  if (child.parent) child.parent.children.splice(child.parent.children.indexOf(child), 1);
  child.parent = null;
}
const renderer = createRenderer({
  createElement: element, createText: text => element('#text', text),
  createComment: () => element('#comment'), patchProp(node, key, _previous, value) { node[key] = value; },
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
let unlocked = false;
let profiles = [];
let accepted;
const server = await webcrypto.subtle.generateKey({name:'ECDH',namedCurve:'P-256'},false,['deriveBits']);
const serverPublic = Buffer.from(await webcrypto.subtle.exportKey('raw',server.publicKey)).toString('base64url');
globalThis.confirm = () => true;
if (!globalThis.crypto) globalThis.crypto = webcrypto;
const settle = () => new Promise(resolve => setImmediate(resolve));
function findClick(node, label) {
  if (node.onClick && text(node).trim() === label) return node.onClick;
  return node.children.map(child => findClick(child,label)).find(Boolean);
}
globalThis.setInterval = callback => { refresh = callback; return 1; };
globalThis.clearInterval = () => {};
globalThis.localStorage = { getItem: () => 'fixture-session' };
globalThis.fetch = async (path, opts) => {
  assert.equal(path, '/api/v1/mos/plugins/query');
  assert.equal(opts.method, 'POST');
  const { command, args } = JSON.parse(opts.body);
  assert.equal(command, 'nodecontrol-ctl');
  let result = replies[args[0]];
  if (args[0] === 'control') result = args[2] === 'history' ? replies.tasks : args[2] === 'detail' ? {...replies.tasks[0],events:[],actor:'console'} : {maintenance:false,unlocked,profiles};
  if (args[0] === 'challenge') result = serverPublic;
  if (args[0] === 'desktop') {
    assert.ok(!args.join(' ').includes('fixture-session'));
    const client = await webcrypto.subtle.importKey('raw',Buffer.from(args[2],'base64url'),{name:'ECDH',namedCurve:'P-256'},false,[]);
    const shared = await webcrypto.subtle.deriveBits({name:'ECDH',public:client},server.privateKey,256);
    const key = await webcrypto.subtle.importKey('raw',await webcrypto.subtle.digest('SHA-256',shared),'AES-GCM',false,['decrypt']);
    const clear = await webcrypto.subtle.decrypt({name:'AES-GCM',iv:Buffer.from(args[3],'base64url')},key,Buffer.from(args[4],'base64url'));
    accepted = JSON.parse(new TextDecoder().decode(clear));
    assert.equal(accepted.token,'fixture-session');
    result = accepted.action==='command' ? {id:'job'} : accepted.action==='addresses' ? {selected:'test',choices:[]} : true;
  }
  return { ok: true, json: async () => ({ success: true, output: JSON.stringify(result) }) };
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
  for (const label of ['local-node','remote-node','Offline','frontend','project','inventory-refresh','100%','Read-only discovery','Inventory unavailable for','1 offline.']) {
    assert.ok(text(root).includes(label), 'missing rendered field ' + label);
  }
  unlocked = true;
  await refresh(); await nextTick();
  await findClick(root,'Connect MOS session')();
  assert.equal(accepted.action,'addresses');
  await findClick(root,'restart')();
  assert.equal(accepted.command.operation,'restart');
  assert.equal(accepted.command.name,'frontend');
  replies.peers[0].reachable = true;
  replies.peers[0].node.status = 'ok';
  replies.peers[0].node.workloads.status = 'ok';
  await refresh(); await nextTick();
  assert.ok(text(root).includes('Inventory synchronized with 1 of 1 paired nodes.'));
  profiles = [{id:'workload',kind:'lxc',name:'old-copy',phase:'relinquished',destination:'remote-node',
                transaction:'move-one',archive_mib:10,expanded_mib:20,owner:false}];
  await refresh(); await nextTick();
  assert.ok(findClick(root,'Reconcile move'));
  assert.equal(findClick(root,'Remove retained source data'),undefined);
  profiles[0].phase='transferred';
  await refresh(); await nextTick();
  assert.equal(findClick(root,'Reconcile move'),undefined);
  let question;
  globalThis.confirm = message => { question=message; return false; };
  await findClick(root,'Remove retained source data')();
  assert.match(question,/Permanently remove.*old-copy/);
  assert.equal(accepted.command.operation,'restart');
  globalThis.confirm = () => true;
  await findClick(root,'Remove retained source data')();
  assert.equal(accepted.command.operation,'remove-retained');
  assert.equal(accepted.command.transaction,'move-one');
  profiles[0].phase='cleaned'; unlocked=false;
  await refresh(); await nextTick();
  assert.ok(text(root).includes('Retained source data removed after verification'));
  assert.equal(findClick(root,'Remove retained source data'),undefined);
  let saved;
  let filename;
  globalThis.URL.createObjectURL = blob => { saved=blob; return 'blob:fixture'; };
  globalThis.document = {createElement:() => ({click(){filename=this.download;}})};
  await findClick(root,'Download cluster report')();
  const report=JSON.parse(await saved.text());
  assert.equal(report.migrations[0].phase,'cleaned');
  assert.equal(report.local.status,'ok');
  assert.equal(report.local.inventory_status,'ok');
  assert.match(filename,/^mos-nodecontrol-local-node-.*\.json$/);
  replies.status = { status: 'stopped' };
  await refresh();
  await nextTick();
  assert.ok(text(root).includes('Agent not running'));
  assert.ok(!text(root).includes('frontend'));
  console.log('PASS dashboard renders node, stale peer, inventory, task history and stopped state');
} finally { app.unmount(); }
