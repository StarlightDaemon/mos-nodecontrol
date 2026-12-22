// Administrator-only, on-demand VM comparison. A fresh choice invalidates
// every previous report. No real guest, credentials or network.
import assert from 'node:assert/strict';
import { openPage, pin } from './pagehost.mjs';
import { clicks, find, findAll, text } from './host.mjs';
import { textOf } from '../src/copytext.js';

const inventory = { status: 'ok', items: [] };
const facts = { socket: true, kvm: true, probed: true, architecture: 'x86_64', cpu: 'SampleCPU', libvirt: '10.4.0', qemu: '9.1.0' };
const replies = {
  status: { status: 'ok', hostname: 'nas-a', cluster_address: '10.0.0.5:9443', node_id: 'local-node', public_key_fingerprint: pin('a'), resources: {}, pool: { name: 'tank', state: 'mounted' } },
  peers: [{ peer: { node_id: 'other', fingerprint: pin('b'), endpoint: '10.0.0.6:9443' }, reachable: true, node: { hostname: 'nas-b', status: 'ok', resources: {}, workloads: inventory } }],
  workloads: inventory, control: args => args[2] === 'history' ? [] : { maintenance: false, unlocked: false, profiles: [] },
  alerts: { settings: {}, active: [] },
};
let list = { host: { kvm: true, socket: false }, known: false, names: null };
let mismatched = false, wrongModel = false;
let checks = [
  { subject: 'Disk activity', status: 'observed', detail: 'No pending copy.' },
  { subject: 'Destination pause', status: 'unverified', detail: 'Check resume protection.' },
  { subject: 'VM activity', status: 'blocked', detail: 'Another VM job is running.' },
  { subject: 'Disk errors', status: 'unknown', detail: 'Check the local disk report.' },
  { subject: 'Ownership', status: 'blocked', detail: 'VM start protection requires validation.' },
];
let storage = 'protection-required';
const host = await openPage({ replies, stored: { 'nodecontrol.view': 'manage', 'nodecontrol.manage': 'workloads' }, onAdmin: req => {
  if (req.action === 'vm-list') return list;
  if (req.action === 'vm-storage') return { status: storage };
  if (req.action === 'vm-compare') return {
    cpu_model: wrongModel ? 'OldCPU' : req.vm.cpu_model,
    source: facts, destination: facts, node: mismatched ? 'another' : req.vm.destination,
    guest: { name: req.vm.name, state: 'running', mode: 'live', architecture: facts.architecture, machine: 'pc-test', firmware: 'BIOS', vcpus: 2, cpu: facts.cpu, memory_mib: 2048,
      disks: [{ target: 'vda', bus: 'virtio', format: 'qcow2', capacity_bytes: 1073741824 }], nics: [{ model: 'virtio', bridge: 'br-private' }] },
    checks,
  };
  return {};
} });
try {
  const panel = find(host.root, n => n.class === 'nc-vm-check');
  assert.ok(panel);
  panel.open = true;
  const choose = async (i, value) => { findAll(panel, n => n.tagName === 'SELECT')[i].onChange({ target: { value } }); await host.settle(); };
  const click = async button => { await clicks(panel, button)[0](); await host.settle(); };
  assert.equal(host.sent.filter(q => q.action.startsWith('vm-')).length, 0);
  await click('Check local VMs');
  assert.match(text(panel), /VM inventory unavailable/);
  assert.doesNotMatch(text(panel), /empty VM list/);
  list = { host: facts, known: true, names: [] };
  await click('Refresh VM list');
  assert.match(text(panel), /empty VM list/);
  list = { host: facts, known: true, names: ['private-guest', 'another-guest'] };
  await click('Refresh VM list');
  await choose(0, 'private-guest');
  await choose(1, 'other');
  await click('Compare VM requirements');
  assert.deepEqual(host.sent.at(-1), { action: 'vm-compare', vm: { name: 'private-guest', destination: 'other' } });
  assert.match(text(panel), /Live migration required/);
  assert.match(text(panel), /bridge br-private/);
  assert.match(text(panel), /VM moves are unavailable/);
  assert.match(text(panel), /Ownership · blocked/);
  assert.match(text(panel), /Job and disk activity can change/);
  assert.match(text(panel), /Blockers \(2\).*Another VM job.*Still to verify \(2\).*Destination pause.*Observed \(1\).*No pending copy/s);
  const copied = textOf(panel);
  assert.ok(copied.includes('[hidden]'));
  assert.doesNotMatch(copied, /private-guest|br-private|SampleCPU|Another VM job|No pending copy/);
  checks.push({ subject: 'Destination memory', status: 'blocked', detail: 'The live guest needs at least 782 MiB more.' },
    { subject: 'Full local disk copy', status: 'observed', detail: 'The selected pool has 5432 MiB available.' });
  await click('Compare VM requirements');
  assert.match(text(panel), /Capacity is a snapshot/);
  assert.match(text(panel), /Destination memory.*782 MiB/s);
  assert.match(text(panel), /Full local disk copy.*5432 MiB/s);
  assert.doesNotMatch(textOf(panel), /782 MiB|5432 MiB|Destination memory|Full local disk copy/);
  assert.doesNotMatch(JSON.stringify(host.store), /5432|782|private-guest/);
  const enterModel = async value => { find(panel, n => n.tagName === 'INPUT').onInput({ target: { value } }); await host.settle(); };
  const before = host.sent.length;
  await enterModel('host-passthrough');
  assert.doesNotMatch(text(panel), /Live migration required|782 MiB|5432 MiB|Capacity is a snapshot/);
  assert.match(text(panel), /specific model name/);
  assert.equal(host.sent.length, before);
  await enterModel('Private-test-model');
  await click('Compare VM requirements');
  assert.deepEqual(host.sent.at(-1).vm, { name: 'private-guest', destination: 'other', cpu_model: 'Private-test-model' });
  assert.match(text(panel), /Tested CPU model.*Private-test-model/);
  assert.doesNotMatch(textOf(panel), /Private-test-model|private-guest/);
  wrongModel = true;
  await enterModel('Another-model');
  await click('Compare VM requirements');
  assert.match(text(panel), /Comparison unavailable/);
  assert.doesNotMatch(text(panel), /Tested CPU model|Live migration required/);
  wrongModel = false;
  await choose(0, 'another-guest');
  assert.doesNotMatch(text(panel), /Live migration required/);
  mismatched = true;
  await click('Compare VM requirements');
  assert.equal(host.sent.at(-1).vm.cpu_model, undefined);
  assert.match(text(panel), /Comparison unavailable/);
  assert.doesNotMatch(text(panel), /bridge br-private/);
  mismatched = false;
  for (const bad of [[], [null], [{ subject: 'Permission', status: 'observed' }],
    [{ subject: 'Destination memory', status: 'approved', detail: 'incorrect' }]]) {
    checks = bad;
    await click('Compare VM requirements');
    assert.match(text(panel), /Comparison unavailable/);
    assert.doesNotMatch(text(panel), /Another VM job|No pending copy/);
  }
  await click('Check pool ownership');
  assert.deepEqual(host.sent.at(-1), { action: 'vm-storage', vm_storage: { folder: '' } });
  assert.match(text(panel), /immutable folder/);
  const store = find(panel, n => n.class === 'vm-storage');
  const edit = async value => { find(store, n => n.tagName === 'INPUT').onInput({ target: { value } }); await host.settle(); };
  const oldCount = host.sent.length;
  for (const bad of ['../no', 'lxc', 'docker', 'a/b', 'a '.repeat(100)]) {
    await edit(bad);
    assert.match(text(store), /without a path/);
  }
  assert.equal(host.sent.length, oldCount);
  await edit('private-storage');
  storage = 'verified-folder';
  await click('Check folder protection');
  assert.deepEqual(host.sent.at(-1), { action: 'vm-storage', vm_storage: { folder: 'private-storage' } });
  assert.match(text(store), /QEMU traversal verified/);
  assert.doesNotMatch(textOf(panel), /private-storage|QEMU traversal verified/);
  await edit('different');
  assert.doesNotMatch(text(store), /QEMU traversal verified/);
  storage = 'runtime-unknown';
  await click('Check folder protection');
  assert.match(text(store), /Check KVM/);
  storage = 'unverified-folder';
  await click('Check folder protection');
  assert.match(text(store), /immutable flag/);
  storage = 'private-diagnostic';
  await click('Check folder protection');
  assert.match(text(store), /Storage check unavailable/);
  assert.doesNotMatch(text(panel), /private-diagnostic/);
  storage = 'verified-folder';
  await click('Check pool ownership');
  assert.match(text(store), /Storage check unavailable/);
  storage = 'root-owned';
  await click('Check pool ownership');
  assert.match(text(store), /Root owns this pool/);
  assert.doesNotMatch(text(store), /Existing protected folder/);
  await click('Clear results');
  assert.doesNotMatch(text(panel), /private-guest|br-private|SampleCPU|Root owns this pool/);
  console.log('PASS VM list, verified destination comparison, privacy, stale and missing data');
} finally { host.close(); }
