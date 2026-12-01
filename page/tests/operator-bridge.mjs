// Run from make test-operator. The Go fixture supplies two independent MOS
// identities and local Unix sockets. No guest or TCP listener is involved.
import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { webcrypto } from 'node:crypto';
import { readFileSync } from 'node:fs';
import { promisify } from 'node:util';
import { administer, pairing, taskSubmitter } from '../src/operator.js';

const exec = promisify(execFile);
if (!globalThis.crypto) globalThis.crypto = webcrypto;
const [a,b] = JSON.parse(readFileSync(0,'utf8'));
const receipts = new Map();
globalThis.localStorage = {getItem: () => a.token};
globalThis.sessionStorage = {
  getItem:key => receipts.get(key) ?? null,
  setItem:(key,value) => receipts.set(key,value),
  removeItem:key => receipts.delete(key),
};
for (const node of [a,b]) {
  node.query = async (...args) => {
    assert.ok(args.every(arg => !arg.includes(node.token)));
    const {stdout} = await exec(process.argv[2],args,{env:{
      ...process.env,NODECONTROL_RUN_DIR:node.dir,NODECONTROL_SETTINGS:node.dir+'/test-settings.json',
    }});
    return JSON.parse(stdout);
  };
  node.admin = (action,fields) => administer(node.query,action,fields,node.token);
  await node.admin('discover');
  assert.equal((await node.query('control','local','status')).unlocked,false);
}

// Deliver only to the window selected by the operator at the named origin.
const messages = [];
function browser(origin, node) {
  const host = {crypto:webcrypto,location:new URL(origin+'/plugins/nodecontrol'),
    addEventListener(_,fn){this.receive=fn;},removeEventListener(){delete this.receive;}};
  const view = {host,complete:false,prompt:''};
  view.actions = pairing({host,admin:node.admin,identity:()=>node.pin,
    status:()=>{},review:origin=>{view.prompt=origin;},changed:()=>{view.complete=true;}});
  return view;
}
const left=browser('https://left.example',a),right=browser('https://right.example',b);
function deliver(from,to,source,message,origin) {
  assert.equal(origin,to.host.location.origin);
  messages.push(() => to.host.receive({data:message,origin:from.host.location.origin,source}));
}
const wRight={postMessage:(msg,origin)=>deliver(left,right,wLeft,msg,origin)};
const wLeft={postMessage:(msg,origin)=>deliver(right,left,wRight,msg,origin)};
left.host.open=()=>wRight;
right.host.opener=wLeft;
async function deliverAll() { while(messages.length) await messages.shift()(); }
try {
  left.actions.start(right.host.location.origin);
  await deliverAll();
  assert.equal(right.prompt,left.host.location.origin);
  await right.actions.approve();
  await deliverAll();
  assert.ok(left.complete && right.complete);
  assert.equal((await a.query('control',b.id,'status')).unlocked,false);

  for (const node of [a,b]) await node.admin('enable');
  let drop = true;
  const bridge = async (...args) => {
    if (drop && args[0]==='control' && args[2]==='history') throw new Error('history temporarily unavailable');
    const result = await a.query(...args);
    if (drop && args[0]==='desktop') throw new Error('lost acknowledgement');
    return result;
  };
  const command = {node:b.id,operation:'restart',kind:'lxc',name:'guest'};
  await assert.rejects(taskSubmitter(bridge)(a.id,command), /unconfirmed/);
  assert.equal(receipts.size,1);
  drop = false;
  const job = await taskSubmitter(bridge)(a.id,command);
  assert.equal(receipts.size,0);
  const deadline = Date.now()+5000;
  let detail;
  do {
    detail=await a.query('control',b.id,'detail',job.id);
    if (detail.state==='succeeded') break;
    assert.notEqual(detail.state,'failed',JSON.stringify(detail.events));
    await new Promise(resolve=>setTimeout(resolve,30));
  } while(Date.now()<deadline);
  assert.equal(detail.state,'succeeded');
  assert.equal(detail.actor,a.id);
  assert.ok(detail.events.some(e=>e.detail.includes('mos-admin/fixture-admin-0')));
  const history=await a.query('control',b.id,'history');
  assert.equal(history.length,1);
  assert.equal(history[0].request_id,job.request_id);
  console.log('PASS graphical approval, real CLI, two pinned peers and one audited restart after a lost reply');
} finally { left.actions.close(); right.actions.close(); }
