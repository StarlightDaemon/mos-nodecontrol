// The "this tab shows an older page" notice: shown when the agent on this
// server reports a different plugin version from the one the page in the tab
// was built as, with a button that reloads the tab; never shown when the
// versions agree, when the agent has not said, or in a page built without a
// version.
import assert from 'node:assert/strict';
import { find, text } from './host.mjs';
import { openPage, pin } from './pagehost.mjs';

const world = version => ({
  status: { status: 'ok', hostname: 'nas-a', cluster_address: '10.0.0.5:9443', node_id: 'local-node', public_key_fingerprint: pin('a'),
    resources: { logical_cpus: 4 }, pool: { name: 'tank', state: 'mounted' }, ...(version ? { plugin_version: version } : {}) },
  peers: [], workloads: { status: 'ok', items: [] },
  discovered: { cluster_address: '10.0.0.5:9443', choices: [], discovery: { state: 'on', peers_seen: 0 }, scan: { running: false, found: 0 },
    servers: [], requests: [], outgoing: [], events: [], accept_introductions: true, pairing_locked: false },
  alerts: { settings: {}, active: [] },
  control: args => args[2] === 'history' ? [] : { maintenance: false, unlocked: false, profiles: [] },
});
const notice = root => find(root, n => typeof n.class === 'string' && n.class.includes('nc-outdated'));

async function page(built, reported) {
  if (built === undefined) delete globalThis.__PLUGIN_VERSION__; else globalThis.__PLUGIN_VERSION__ = built;
  const host = await openPage({ replies: world(reported) });
  return host;
}

// Same version: nothing is said.
{
  const host = await page('0.9.21', '0.9.21');
  assert.equal(notice(host.root), undefined);
  host.close();
}
// The server was updated after the tab loaded the page: say so, offer a reload.
{
  const host = await page('0.9.20', '0.9.21');
  const box = notice(host.root);
  assert.ok(box, 'the notice is shown');
  assert.match(text(box), /MOS NodeControl on this server is now 0\.9\.21; this tab still shows 0\.9\.20\./);
  let reloaded = 0;
  globalThis.location = { reload: () => { reloaded += 1; }, hostname: 'nas-a', protocol: 'https:' };
  const button = find(box, n => n.type === 'button');
  assert.equal(text(button).trim(), 'Reload the page');
  button.onClick();
  assert.equal(reloaded, 1, 'the button reloads the tab');
  host.close();
}
// The agent has not reported a version (an older agent, or not running yet): nothing is guessed.
{
  const host = await page('0.9.20', '');
  assert.equal(notice(host.root), undefined);
  host.close();
}
// A page compiled without a version (development): never claims to be outdated.
{
  const host = await page(undefined, '0.9.21');
  assert.equal(notice(host.root), undefined);
  host.close();
}
delete globalThis.__PLUGIN_VERSION__;
console.log('pagereload: ok');
