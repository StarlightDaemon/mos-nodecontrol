// The start-up grace choice under Notifications (D-061): saved only when on,
// so the settings keep the form older versions read; named in the record.
import assert from 'node:assert/strict';
import { fromSettings, toSettings } from '../src/alerts.js';
import { settingsWords } from '../src/activity.js';

const off = { peers: true, send: 'auto', pool_percent: 0, cpu_temp_c: 0, memory_percent: 0, pool_missing: false };
let filled = fromSettings(off);
assert.equal(filled.form.grace, false);
assert.equal('grace' in toSettings(filled.form, filled.on, filled.values), false, 'left out while off');
filled = fromSettings({ ...off, grace: true });
assert.equal(filled.form.grace, true);
assert.equal(toSettings(filled.form, filled.on, filled.values).grace, true);
assert.equal(settingsWords('servers on, sender auto, grace on'), 'linked servers on, sender auto, wait 10 minutes after a start on');
console.log('PASS start-up grace choice');

// The card: the box is the last field, off and disabled until the offline
// notice is on, and saved with the other settings.
import { click, findAll, load, mount, settle, text } from './host.mjs';
const { component: Card } = await load('AlertsCard.vue');
let answer = { settings: off, active: [], sender: false, watching: 0 };
const sent = [];
const query = async () => answer;
const admin = async (action, fields) => { sent.push([action, fields]); answer = { ...answer, settings: { version: 1, ...fields.alerts } }; return {}; };
const { app, root } = mount(Card, { props: { query, admin } });
try {
  await settle();
  assert.ok(text(root).includes('After this server starts, wait 10 minutes before calling a linked server offline'));
  const inputs = findAll(root, n => typeof n.onChange === 'function' || typeof n.onInput === 'function');
  const box = inputs[inputs.length - 1];
  assert.equal(box.checked, false);
  box.onChange({ target: { checked: true } }); await settle();
  click(root, 'Save notification settings'); await settle();
  assert.equal(sent.pop()[1].alerts.grace, true);
  console.log('PASS start-up grace on the card');
} finally { app.unmount(); }
