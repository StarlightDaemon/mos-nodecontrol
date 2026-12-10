// Placement tags and rules (F-09, D-067): set by an administrator, shown,
// and a destination a rule excludes stays in the move list, greyed, with
// the reason.
import assert from 'node:assert/strict';
import { parseTags, ruleWords, unmet, withRule } from '../src/tags.js';
import { describe } from '../src/activity.js';
import { find, findAll, text } from './host.mjs';
import { openPage, pin } from './pagehost.mjs';

assert.deepEqual(parseTags(' ssd, gpu  ssd,'), ['gpu', 'ssd']);
assert.equal(ruleWords({ needs: ['gpu'], avoid: ['ups'] }), 'needs gpu; avoids ups');
assert.equal(unmet({ needs: ['gpu'] }, ['gpu']), '');
assert.equal(unmet({ needs: ['gpu', 'ssd'], avoid: ['ups'] }, ['ups']), 'placement rule: lacks gpu, ssd; has ups');
assert.equal(unmet({ needs: ['gpu'] }, null), 'placement rule: tags not reported, counts as not met');
assert.equal(unmet(undefined, null), '');
assert.deepEqual(withRule([{ id: 'x', label: 'nas-x', disabled: true, reason: 'not answering' }, { id: 'y', label: 'nas-y', disabled: false }], { needs: ['gpu'] }, { y: [] }),
  [{ id: 'x', label: 'nas-x', disabled: true, reason: 'not answering' }, { id: 'y', label: 'nas-y (placement rule: lacks gpu)', reason: 'placement rule: lacks gpu', disabled: true }]);
assert.deepEqual(describe({ kind: 'tags-changed', actor: 'administrator', detail: 'gpu,ssd' }, {}), { title: 'Placement tags of this server changed', note: 'gpu, ssd' });
assert.deepEqual(describe({ kind: 'rule-changed', actor: 'administrator', subject: 'lxc/web', detail: 'needs gpu' }, {}), { title: 'Placement rule for LXC container web changed', note: 'needs gpu' });
assert.equal(describe({ kind: 'peer-removed', actor: 'administrator', subject: pin('b'), detail: 'console' }, {}).note, 'removed from the console');
console.log('PASS placement tags: wording and check');

const peer = (hostname, last) => ({ peer: { node_id: 'id-' + hostname, fingerprint: pin(hostname.at(-1)), endpoint: `10.0.0.${last}:9443` }, reachable: true,
  node: { hostname, status: 'ok', mos_version: '0.6.4-stable', resources: {}, workloads: { status: 'ok', items: [] } } });
let placementFails = false;
let view = { tags: ['ups'], rules: { 'lxc/guest': { needs: ['gpu'], avoid: [] } }, servers: { 'id-nas-b': ['gpu', 'ssd'], 'id-nas-c': [], 'id-nas-d': null } };
const replies = {
  status: { status: 'ok', hostname: 'nas-a', cluster_address: '10.0.0.5:9443', node_id: 'local-node', public_key_fingerprint: pin('a'), resources: { logical_cpus: 4 }, pool: { name: 'tank', state: 'mounted' } },
  peers: [peer('nas-b', 6), peer('nas-c', 7), peer('nas-d', 8)],
  workloads: { status: 'ok', items: [{ kind: 'lxc', name: 'guest', state: 'running' }, { kind: 'compose', name: 'web', state: 'running' }] },
  discovered: { cluster_address: '10.0.0.5:9443', choices: [], discovery: { state: 'on', peers_seen: 3 }, scan: { running: false, found: 0 }, servers: [], requests: [], outgoing: [], events: [], accept_introductions: true, pairing_locked: false },
  control: args => args[2] === 'history' ? [] : { maintenance: false, unlocked: true, profiles: [] },
  alerts: { settings: {}, active: [] },
  placement: () => placementFails ? undefined : view,
};
const host = await openPage({ replies, stored: { 'nodecontrol.view': 'manage', 'nodecontrol.manage': 'controls' }, onAdmin: request => {
  if (request.action === 'tags-set') { view = { ...view, tags: request.tags }; return { tags: request.tags }; }
  if (request.action === 'rule-set') { view = { ...view, rules: { ...view.rules, [request.ref]: { needs: request.needs, avoid: request.avoid } } }; return { needs: request.needs, avoid: request.avoid }; }
  return true;
} });
const select = (root, label) => find(root, n => n.tagName === 'SELECT' && n.parent && text(n.parent).trim().startsWith(label));
const button = (root, label) => findAll(root, n => n.tagName === 'BUTTON' && text(n).trim() === label)[0];
try {
  const { root } = host;
  const card = find(root, n => typeof n.class === 'string' && n.class.includes('nc-placement'));
  assert.ok(card, 'the placement card is shown');
  const shown = text(card);
  assert.match(shown, /Tags of nas-a: ups/);
  assert.match(shown, /nas-b: gpu, ssd/);
  assert.ok(!shown.includes('The latest read failed'), 'a current answer has no note');
  // A failed read keeps the last answer and says it is from an earlier read
  // (candidate review M-09, CANDFIX round 2, R-11); the next good read
  // drops the note.
  placementFails = true;
  await host.refresh();
  placementFails = false;
  const kept = find(root, n => typeof n.class === 'string' && n.class.includes('nc-placement'));
  assert.ok(kept, 'the card stays after a failed read');
  assert.match(text(kept), /The latest read failed: these tags and rules are from .+\. A move still checks the destination's tags itself\./);
  assert.match(text(kept), /nas-b: gpu, ssd/);
  await host.refresh();
  assert.ok(!text(find(root, n => typeof n.class === 'string' && n.class.includes('nc-placement'))).includes('The latest read failed'), 'a good read drops the note');
  assert.match(shown, /nas-c: none/);
  assert.match(shown, /nas-d: not reported/);
  assert.match(shown, /LXC container guest: needs gpu/);
  // The move list: nas-b meets the rule; nas-c and nas-d stay listed, greyed, with the reason.
  select(root, 'Workload').onChange({ target: { value: 'lxc/guest' } });
  await host.settle();
  const dests = findAll(select(root, 'Destination'), n => n.tagName === 'OPTION').slice(1).map(o => [text(o).trim(), !!o.disabled]);
  assert.deepEqual(dests, [['nas-b', false], ['nas-c (placement rule: lacks gpu)', true], ['nas-d (placement rule: tags not reported, counts as not met)', true]]);
  // Tags and a rule are saved through the sealed administrator actions.
  const inputs = findAll(card, n => n.tagName === 'INPUT');
  inputs[0].onInput({ target: { value: "ssd, ups" } });
  await host.settle();
  await button(card, 'Save tags').onClick(); await host.settle();
  assert.deepEqual(host.sent.at(-1), { action: 'tags-set', tags: ['ssd', 'ups'] });
  assert.match(text(card), /Tags of nas-a saved: ssd, ups\./);
  select(card, 'Workload').onChange({ target: { value: 'compose/web' } });
  await host.settle();
  const rinputs = findAll(card, n => n.tagName === 'INPUT');
  rinputs[1].onInput({ target: { value: "ssd" } });
  rinputs[2].onInput({ target: { value: "ups" } });
  await host.settle();
  await button(card, 'Save rule').onClick(); await host.settle();
  assert.deepEqual(host.sent.at(-1), { action: 'rule-set', ref: 'compose/web', needs: ['ssd'], avoid: ['ups'] });
  assert.match(text(card), /Compose project web: needs ssd; avoids ups/);
  assert.match(text(card), /Rule for Compose project web saved: needs ssd; avoids ups\./);
  console.log('PASS placement tags on the page');
} finally { host.close(); }
