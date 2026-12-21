// Mount the actual compiled Vue page with a small MOS host double. The host
// supplies translations, Vuetify slots and the plugin query response envelope.
import assert from 'node:assert/strict';
import { webcrypto } from 'node:crypto';
import { taskSubmitter } from '../src/operator.js';
import { readFile } from 'node:fs/promises';
import { createRenderer, h, nextTick } from 'vue';
import { load } from './host.mjs';

const messages = JSON.parse(await readFile(new URL('../src/locales/en.json', import.meta.url)));
// The page opens on its Cluster view; these tests cover the Manage view, so
// the saved choice says Manage (tests/views.mjs covers the switch itself).
const { component: Page } = await load('Plugin.vue');
const saved = key => key === 'nodecontrol.view' ? 'manage' : key.startsWith('nodecontrol.') ? null : token;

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
  status: { status: 'ok', cluster_address:'mesh.example:9443', node_id: 'local-node', resources: { logical_cpus: 4 }, pool: { name: 'pool', state: 'mounted' } },
  peers: [{ peer: { node_id: 'remote-node', fingerprint: 'pin' }, reachable: false,
    node: { resources: {}, workloads: { status: 'partial', items: [], unavailable: ['lxc'] } } }],
  discovered: { cluster_address:'mesh.example:9443', choices:[], discovery:{state:'on',peers_seen:0}, scan:{running:false,found:0}, servers:[], requests:[], outgoing:[], events:[], accept_introductions:true },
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
const token = 'fixture.' + Buffer.from(JSON.stringify({id:7,username:'fixture-admin'})).toString('base64url') + '.fixture';
globalThis.localStorage = { getItem: saved };
const receipts = new Map();
globalThis.sessionStorage = {
  getItem: key => receipts.get(key) ?? null,
  setItem: (key,value) => receipts.set(key,value),
  removeItem: key => receipts.delete(key),
};
const journal = new Map();
const sentRequests = [];
let loseReply = false;
let historyOffline = false;
let holdDetail;
globalThis.fetch = async (path, opts) => {
  assert.equal(path, '/api/v1/mos/plugins/query');
  assert.equal(opts.method, 'POST');
  const { command, args } = JSON.parse(opts.body);
  assert.equal(command, 'nodecontrol-ctl');
  let result = replies[args[0]];
  if (args[0] === 'control') {
    if (args[2] === 'history') {
      if (historyOffline) throw new Error('history unavailable');
      result = [...journal.values(),...replies.tasks];
    } else if (args[2] === 'detail') {
      if (args[3] === 'slow-task' && holdDetail) await holdDetail;
      result = {...replies.tasks[0],id:args[3],events:[{detail:'event for '+args[3]}],actor:'console'};
    } else result = {maintenance:false,unlocked,profiles};
  }
  if (args[0] === 'challenge') result = serverPublic;
  if (args[0] === 'desktop') {
    assert.ok(!args.join(' ').includes(token));
    const client = await webcrypto.subtle.importKey('raw',Buffer.from(args[2],'base64url'),{name:'ECDH',namedCurve:'P-256'},false,[]);
    const shared = await webcrypto.subtle.deriveBits({name:'ECDH',public:client},server.privateKey,256);
    const key = await webcrypto.subtle.importKey('raw',await webcrypto.subtle.digest('SHA-256',shared),'AES-GCM',false,['decrypt']);
    const clear = await webcrypto.subtle.decrypt({name:'AES-GCM',iv:Buffer.from(args[3],'base64url')},key,Buffer.from(args[4],'base64url'));
    accepted = JSON.parse(new TextDecoder().decode(clear));
    assert.equal(accepted.token,token);
    if (accepted.action === 'command') {
      const {request_id,operation} = accepted.command;
      sentRequests.push(request_id);
      if (!journal.has(request_id)) journal.set(request_id,{...replies.tasks[0], id:'job-'+journal.size, request_id, operation});
      result = journal.get(request_id);
      if (loseReply) throw new Error('MOS reply lost');
    } else result = true;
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
  for (const label of ['local-node','remote-node','Offline','frontend','project','Refresh inventory','100%','Workload controls locked on local-node','Inventory unavailable for','1 offline.']) {
    assert.ok(text(root).includes(label), 'missing rendered field ' + label);
  }
  assert.ok(text(root).includes('This server’s cluster address · mesh.example:9443'));
  assert.equal(accepted,undefined,'opening the page must not delegate a session');
  unlocked = true;
  replies.workloads.status='partial';
  await refresh(); await nextTick();
  assert.ok(findClick(root,'Lock workload controls'));
  replies.workloads.status='ok';
  await refresh(); await nextTick();
  await findClick(root,'Connect MOS session')();
  assert.equal(accepted.action,'discover');
  await findClick(root,'Restart')();
  assert.equal(accepted.command.operation,'restart');
  assert.equal(accepted.command.name,'frontend');
  // MOS committed the restart, but the page lost its acknowledgement.
  loseReply = true;
  await findClick(root,'Restart')();
  await nextTick();
  assert.equal(journal.size,2);
  assert.equal(receipts.size,0);
  assert.ok(text(root).includes('Task recorded on local-node · job-1. Its steps are in Tasks on local-node.'));

  // Lose both the acknowledgement and the subsequent history query. A fresh
  // plugin instance in the same tab must submit the original request ID.
  historyOffline = true;
  await findClick(root,'Restart')();
  await nextTick();
  assert.ok(text(root).includes('The task is unconfirmed'));
  assert.equal(receipts.size,1);
  assert.ok(!JSON.stringify([...receipts]).includes(token));
  const original = sentRequests.at(-1);
  loseReply = false;
  historyOffline = false;
  const queryFromReload = async (...args) => {
    const reply = await fetch('/api/v1/mos/plugins/query', {method:'POST',body:JSON.stringify({command:'nodecontrol-ctl',args})});
    return JSON.parse((await reply.json()).output);
  };
  const recovered = await taskSubmitter(queryFromReload)('local-node',{name:'frontend',kind:'docker',node:'local-node',operation:'restart'});
  assert.equal(recovered.request_id,original);
  assert.equal(sentRequests.at(-1),original);
  assert.equal(journal.size,3);
  assert.equal(receipts.size,0);
  await findClick(root,'Restart')();
  assert.notEqual(sentRequests.at(-1),original);
  assert.equal(journal.size,4);
  // Cancellation is immediate. Its existing task ID is the recovery handle.
  const cancelJob = {...replies.tasks[0],id:'cancelled-job',state:'cancelled'};
  const cancelQuery = (...args) => {
    if (args[0] === 'desktop') throw new Error('MOS reply lost');
    if (args[0] === 'control') {
      assert.deepEqual(args,['control','remote-node','detail',cancelJob.id]);
      return cancelJob;
    }
    return queryFromReload(...args);
  };
  assert.equal((await taskSubmitter(cancelQuery)('local-node',{operation:'cancel',node:'remote-node',name:cancelJob.id})).state,'cancelled');

  replies.tasks.push({...replies.tasks[0],id:'slow-task',operation:'Earlier task'});
  await refresh(); await nextTick();
  let releaseDetail;
  holdDetail = new Promise(resolve => { releaseDetail = resolve; });
  const earlier = findClick(root,'Earlier task')();
  await findClick(root,'Refresh inventory')();
  releaseDetail(); await earlier; await nextTick();
  assert.ok(text(root).includes('event for job'));
  assert.ok(!text(root).includes('event for slow-task'));
  replies.peers[0].reachable = true;
  replies.peers[0].node.status = 'ok';
  replies.peers[0].node.workloads.status = 'ok';
  await refresh(); await nextTick();
  assert.ok(text(root).includes('Inventory synchronized with 1 of 1 linked servers.'));
  profiles = [{id:'workload',kind:'lxc',name:'old-copy',phase:'relinquished',destination:'remote-node',
                transaction:'move-one',archive_mib:10,expanded_mib:20,owner:false}];
  await refresh(); await nextTick();
  assert.ok(findClick(root,'Resume interrupted move'));
  assert.equal(findClick(root,'Permanently delete retained source data'),undefined);
  assert.match(text(root),/destination may already be running/);
  profiles[0].phase='fencing';
  await refresh(); await nextTick();
  assert.match(text(root),/running copy may still be active/);
  profiles[0].transaction='';
  await refresh(); await nextTick();
  assert.equal(findClick(root,'Resume interrupted move'),undefined,'no unbound resume');
  assert.match(text(root),/original transfer ID is unavailable/);
  profiles[0].transaction='move-one';
  profiles[0].phase='transferred';
  profiles[0].kept_stopped=true;
  await refresh(); await nextTick();
  assert.match(text(root),/Installed without starting/);
  assert.equal(findClick(root,'Resume interrupted move'),undefined);
  profiles[0].kept_stopped=false;
  await refresh(); await nextTick();
  assert.equal(findClick(root,'Resume interrupted move'),undefined);
  let question;
  globalThis.confirm = message => { question=message; return false; };
  await findClick(root,'Permanently delete retained source data')();
  // Permanent deletion is worded as permanent, names the source and the destination to verify, and is kept apart from resuming.
  assert.equal(question,'Permanently delete the retained source data of old-copy on local-node?\n\nVerify old-copy and its data on remote-node first. This permanently deletes the retained data and archive on local-node. It does not resume or undo the move.');
  assert.equal(accepted.command.operation,'restart');
  globalThis.confirm = () => true;
  await findClick(root,'Permanently delete retained source data')();
  assert.equal(accepted.command.operation,'remove-retained');
  assert.equal(accepted.command.transaction,'move-one');
  profiles[0].phase='cleaned'; unlocked=false;
  await refresh(); await nextTick();
  assert.ok(text(root).includes('Retained source data removed after verification'));
  assert.equal(findClick(root,'Permanently delete retained source data'),undefined);
  let saved;
  let filename;
  globalThis.URL.createObjectURL = blob => { saved=blob; return 'blob:fixture'; };
  globalThis.document = {createElement:() => ({click(){filename=this.download;}})};
  await findClick(root,'Download private report (JSON)')();
  const report=JSON.parse(await saved.text());
  assert.equal(report.migrations[0].phase,'cleaned');
  assert.equal(report.local.status,'ok');
  assert.equal(report.local.inventory_status,'ok');
  assert.match(filename,/^mos-nodecontrol-private-.*\.json$/);
  replies.status = { status: 'stopped' };
  await refresh();
  await nextTick();
  assert.ok(text(root).includes('Agent not running'));
  assert.ok(!text(root).includes('frontend'));
  console.log('PASS dashboard, task acknowledgements, tab reload, cancellation recovery and ordered task selection');
} finally { app.unmount(); }
