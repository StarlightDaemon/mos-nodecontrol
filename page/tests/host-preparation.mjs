// Local-only host preflight. No real change driver is involved.
import assert from 'node:assert/strict';
import { openPage, pin } from './pagehost.mjs';
import { clicks, find, findAll, text } from './host.mjs';
import { textOf } from '../src/copytext.js';

const node = 'local-node';
const replies = {
  status: { status: 'ok', hostname: 'nas-a', node_id: node, public_key_fingerprint: pin('a'), resources: {}, pool: { name: 'tank', state: 'mounted' } },
  peers: [], workloads: { status: 'ok', items: [] },
  control: args => args[2] === 'history' ? [] : { maintenance: false, unlocked: false, profiles: [] },
  alerts: { settings: {}, active: [] },
};
const stored = { 'nodecontrol.view': 'manage', 'nodecontrol.manage': 'node' };
const panelOf = host => find(host.root, n => n.class === 'nc-host-prep');
const key = n => 'dddddddd-0000-4000-8000-00000000000' + n;
const wwn = '0x500000000000002a';
const mac = '02:00:00:00:ab:cd';
const options = { disks: ['vdb'], ports: ['enp9s0'], can_change: false };
let bad = false, lost = false;
const proposal = (request, second = false) => {
  const v = { request, before: 'Current device', after: 'Proposed local settings', impact: 'Possible interruption',
    recovery: 'Check the registered result.', irreversible: request.operation === 'new-pool', identity: request.network ? mac : wwn };
  if (request.operation === 'mount-pool') {
    if (request.pool.required_mib > 2048) return { ...v, blocked: 'The mounted pool has less free space than requested.' };
    return { ...v, no_change: true, ...(bad ? { review: { review_id: key(5), review_until: '2099-01-02T00:00:00Z' } } : {}) };
  }
  if (bad) v.request = { ...request, operation: 'unknown' };
  if (!options.can_change) return { ...v, blocked: 'Unverified local assignments.' };
  return { ...v, initialization: second, review: { review_id: key(second ? 2 : 1), review_until: '2099-01-02T00:00:00Z' } };
};
const host = await openPage({ replies, stored, onAdmin: req => {
  if (!req.action.startsWith('host-')) return {};
  const h = req.host;
  assert.equal(h.node,node);
  switch (req.action) {
  case 'host-options': return options;
  case 'host-preview': return proposal(h.change);
  case 'host-cancel': return true;
  case 'host-approve':
    if (h.change.operation === 'new-pool') return proposal(h.change,true);
    return { id: key(3), operation: h.change.operation, state: 'verified' };
  case 'host-initialize':
    if (lost) {
      options.latest = { id: key(4), operation: h.change.operation, state: 'needs-inspection' };
      throw new Error('private native output');
    }
    throw new Error('unexpected initialization');
  case 'host-inspect': return { ...options.latest, state: 'verified' };
  default: throw new Error('unexpected host action');
  }
} });
try {
  const panel = panelOf(host);
  assert.ok(panel);
  panel.open = true;
  const calls = () => host.sent.filter(r => r.action.startsWith('host-'));
  const button = async label => { await clicks(panel,label)[0](); await host.settle(); };
  const select = async (index,value) => {
    findAll(panel,n => n.tagName === 'SELECT')[index].onChange({target:{value}});
    await host.settle();
  };
  const input = async (field,value) => {
    find(panel,n => n.tagName === 'INPUT' && n.type !== 'checkbox' && n['data-field'] === field).onInput({target:{value}});
    await host.settle();
  };
  const check = async () => {
    find(panel,n => n.type === 'checkbox').onChange({target:{checked:true}});
    await host.settle();
  };
  const pool = async () => {
    await select(0,'new-pool'); await select(1,'vdb');
    await input('name','pool-private'); await input('required_mib','528');
    await button('Preview host change');
  };
  assert.deepEqual(calls(),[]);
  await button('Check local devices');
  assert.match(text(panel),/Preview only/);
  await pool();
  assert.match(text(panel),/Unverified local assignments/);
  assert.equal(clicks(panel,'Review disk initialization').length,0);
  assert.doesNotMatch(textOf(panel),/500000|pool-private|vdb|private native/);
  options.can_change = true;
  await button('Refresh local devices');
  await select(0,'tagged-bridge'); await select(1,'enp9s0');
  await input('segment','office'); await input('bridge','br42'); await input('vlan','0'); await input('mtu','1500');
  await button('Preview host change');
  assert.equal(calls().filter(r => r.action === 'host-preview').length,1);
  await input('vlan','42');
  bad = true;
  await button('Preview host change');
  assert.match(text(panel),/Could not verify/);
  assert.doesNotMatch(text(panel),/Approve host change/);
  bad = false;
  await button('Preview host change');
  assert.ok(text(panel).includes(mac));
  await check();
  await input('mtu','1400');
  assert.ok(!text(panel).includes(mac));
  await button('Preview host change');
  await button('Approve host change');
  assert.equal(host.confirms.length,0);
  await check();
  host.confirm = false;
  await button('Approve host change');
  assert.ok(host.confirms.at(-1).includes(mac));
  await button('Cancel host review');
  assert.equal(calls().at(-1).action,'host-cancel');
  host.confirm = true;
  await button('Preview host change');
  await check();
  await button('Approve host change');
  assert.match(text(panel),/Verified\. Check the mapping/);
  assert.deepEqual(calls().at(-1).host,{node,change:{operation:'tagged-bridge',network:{segment:'office',port:'enp9s0',bridge:'br42',vlan:42,mtu:1400}},review_id:key(1),confirm:true});
  // A different attachment must never retain a VLAN, checkbox or review.
  await select(0,'tagged-bridge'); await select(1,'enp9s0');
  await input('segment','office'); await input('bridge','br42'); await input('vlan','42'); await input('mtu','1500');
  await button('Preview host change'); await check();
  const countBefore = calls().length;
  await select(0,'untagged-bridge');
  assert.match(text(panel),/spare port/);
  assert.equal(clicks(panel,'Approve host change').length,0);
  assert.equal(findAll(panel,n => n['data-field'] === 'vlan').length,0);
  assert.ok(!text(panel).includes(mac));
  await select(1,'enp9s0');
  await input('segment','office'); await input('bridge','br42'); await input('mtu','9001');
  await button('Preview host change');
  assert.equal(calls().length,countBefore);
  await input('mtu','1500'); await button('Preview host change');
  assert.deepEqual(calls().at(-1).host,{node,change:{operation:'untagged-bridge',network:{segment:'office',port:'enp9s0',bridge:'br42',vlan:0,mtu:1500}}});
  await button('Approve host change');
  assert.equal(calls().at(-1).action,'host-preview');
  assert.doesNotMatch(textOf(panel),/enp9s0|br42|office|02:00/);
  await check(); await button('Approve host change');
  assert.equal(calls().at(-1).action,'host-approve');
  assert.equal(calls().at(-1).host.change.operation,'untagged-bridge');
  assert.equal(calls().at(-1).host.change.network.vlan,0);
  await pool(); await check();
  await button('Review disk initialization');
  assert.equal(calls().at(-1).action,'host-approve');
  assert.equal(calls().at(-1).host.initialize,undefined);
  assert.match(text(panel),/Type the exact disk identity/);
  await input(undefined,wwn);
  await button('Initialize this disk');
  assert.equal(calls().at(-1).action,'host-approve','second independent consent required');
  await check();
  await input(undefined,'vdb');
  await button('Initialize this disk');
  assert.equal(calls().at(-1).action,'host-approve');
  await input(undefined,wwn);
  lost = true;
  await button('Initialize this disk');
  assert.equal(calls().at(-1).host.review_id,key(2));
  assert.equal(calls().at(-1).host.identity,wwn);
  assert.match(text(panel),/result is unknown/);
  assert.doesNotMatch(text(panel),/private native output/);
  await button('Check local devices');
  assert.match(text(panel),/Do not submit another change/);
  assert.equal(findAll(panel,n => n.tagName === 'SELECT').length,0);
  await button('Inspect recorded operation');
  assert.deepEqual(calls().at(-1).host,{node,record:key(4)});
  const priorChanges = calls().filter(r => r.action === 'host-approve').length;
  await select(0,'mount-pool'); await select(1,'vdb');
  assert.match(text(panel),/single GPT partition/);
  await input('name','pool-private'); await input('required_mib','528');
  bad = true;
  await button('Preview host change');
  assert.match(text(panel),/Could not verify/);
  assert.doesNotMatch(text(panel),/No host change needed|Approve host change/);
  bad = false;
  await button('Preview host change');
  assert.match(text(panel),/No host change needed/);
  assert.doesNotMatch(text(panel),/Approve host change|Review disk initialization/);
  await input('required_mib','3050');
  assert.doesNotMatch(text(panel),/No host change needed/);
  await button('Preview host change');
  assert.match(text(panel),/less free space than requested/);
  assert.doesNotMatch(text(panel),/No host change needed|Approve host change/);
  assert.equal(calls().filter(r => r.action === 'host-approve').length,priorChanges);
  assert.equal(calls().filter(r => r.action === 'host-initialize').length,1);
  assert.equal(host.sent.filter(r => r.action === 'command').length,0);
  assert.doesNotMatch(JSON.stringify(host.store),/500000|enp9s0|vdb|pool-private/);
} finally { host.close(); }

const http = await openPage({ replies,stored,http:true });
try { assert.ok(!panelOf(http)); } finally {http.close();}
console.log('PASS local host preview, fresh separate reviews, lost reply, privacy and HTTPS');
