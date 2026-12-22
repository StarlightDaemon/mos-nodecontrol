<template>
  <details class="nc-host-prep">
    <summary>Prepare this host</summary>
    <p>Check a network or an ext4 pool on {{ server }} before planning a move. Use an existing bridge or pool first. A host review never moves a workload.</p>
    <v-btn size="small" :disabled="busy" @click="load">{{ options ? 'Refresh local devices' : 'Check local devices' }}</v-btn>
    <v-btn v-if="options || problem" variant="text" size="small" :disabled="busy" @click="clear">Clear host review</v-btn>
    <div data-nc-private="true">
      <p v-if="problem" role="alert">{{ problem }}</p>
      <template v-if="options">
        <p v-if="!options.can_change" role="status">Preview only. This build can check local hardware. Host changes are unavailable.</p>
        <div v-if="options.latest" class="nc-last-change">
          <strong>Last host operation on {{ server }}</strong>
          <p role="status">{{ labels[options.latest.operation] }} · {{ states[options.latest.state] }}</p>
          <p v-if="pending">Check the recorded operation before doing anything else. Do not submit another change.</p>
          <v-btn v-if="pending && options.can_change" size="small" :disabled="busy" @click="inspect">Inspect recorded operation</v-btn>
        </div>
        <template v-if="!pending">
          <label>Check on {{ server }}
            <select :value="mode" :disabled="busy" @change="choose($event.target.value)">
              <option disabled value="">Select an operation</option>
              <option v-for="(label,key) in labels" :key="key" :value="key">{{ label }}</option>
            </select>
          </label>
          <template v-if="mode">
            <p v-if="mode === 'new-pool'" role="alert">Initialization can erase a disk permanently. Use only a designated disposable blank disk.</p>
            <p v-else-if="mode === 'mount-pool'">Select the disk that contains the registered ext4 pool. It can use the whole disk or a single GPT partition.</p>
            <p v-else-if="mode === 'untagged-bridge'">Use a spare port connected to the intended untagged network. Keep management, storage and workload ports in place.</p>
            <p v-else-if="tagged">Verify the VLAN on the switch and the tagged uplink in MOS. An untagged connection needs its own review.</p>
            <div class="nc-host-fields">
              <label>{{ network ? 'Physical port' : mode === 'mount-pool' ? 'Disk containing the pool' : 'Whole disk' }}
                <select :value="fields.device" :disabled="busy" @change="edit('device',$event.target.value)">
                  <option disabled value="">Select a local device</option>
                  <option v-for="name in devices" :key="name" :value="name">{{ name }}</option>
                </select>
              </label>
              <label v-for="field in inputs" :key="field.key">{{ field.label }}
                <input :type="field.number ? 'number' : 'text'" :data-field="field.key" :value="fields[field.key]" autocomplete="off"
                       :min="field.min" :max="field.max" :maxlength="field.number ? undefined : 32" :disabled="busy"
                       @input="edit(field.key,$event.target.value)" />
              </label>
            </div>
            <p v-if="!devices.length">No matching devices were found on this server.</p>
            <p v-else-if="!change">Choose a device and enter the requirements from the move plan. Enter names without paths.</p>
            <v-btn size="small" :disabled="busy || !change" @click="preview">Preview host change</v-btn>
          </template>
          <div v-if="plan" class="nc-host-diff">
            <strong>{{ labels[mode] }} on {{ server }}</strong>
            <dl>
              <template v-if="plan.identity"><dt>Local hardware identity</dt><dd>{{ plan.identity }}</dd></template>
              <dt>Current state</dt><dd>{{ plan.before }}</dd>
              <dt>Proposed change</dt><dd>{{ plan.after }}</dd>
              <dt>Possible interruption</dt><dd>{{ plan.impact }}</dd>
              <dt>Recovery</dt><dd>{{ plan.recovery }}</dd>
            </dl>
            <p v-if="plan.no_change" role="status">No host change needed. Check the workload’s storage mapping before moving.</p>
            <p v-else-if="plan.blocked" role="alert">{{ plan.blocked }}</p>
            <template v-else-if="options.can_change && plan.review">
              <p>Review expires at {{ new Date(plan.review.review_until).toLocaleTimeString() }}.</p>
              <label v-if="plan.initialization">Type the exact disk identity shown above
                <input type="text" autocomplete="off" :disabled="busy" :value="typed" @input="typed=$event.target.value" />
              </label>
              <label class="nc-host-check"><input type="checkbox" :disabled="busy" :checked="checked" @change="checked=$event.target.checked" />
                {{ plan.initialization ? 'I authorize irreversible initialization of this exact disposable disk.' :
                  plan.irreversible ? 'I reviewed this proposal and want a separate initialization review.' :
                  'I approve this specific change and its recovery plan on this server.' }}
              </label>
              <v-btn size="small" :disabled="busy || !canApprove" @click="approve">{{ button }}</v-btn>
              <v-btn size="small" variant="text" :disabled="busy" @click="cancel">Cancel host review</v-btn>
            </template>
          </div>
        </template>
      </template>
    </div>
  </details>
</template>

<script setup>
import { computed, onBeforeUnmount, ref } from 'vue';

const props = defineProps({ server: String, node: String, admin: Function, run: Function, busy: Boolean });
const labels = {
  'untagged-bridge': 'Add an untagged workload bridge', 'tagged-bridge': 'Add a tagged workload bridge',
  'mount-pool': 'Mount a registered pool', 'new-pool': 'Create a new pool',
};
const states = {
  reserved: 'Reserved for final checks', applying: 'Submission recorded', confirming: 'Checking network confirmation',
  'needs-inspection': 'Result unknown', verified: 'Verified. Check the mapping and make a new move plan.',
  restored: 'Previous configuration restored or no effect verified.', cancelled: 'Cancelled before submission.',
};
const ports = /^[A-Za-z][A-Za-z0-9_-]{0,14}$/;
const disks = /^(?:(?:sd|vd|xvd)[a-z]{1,3}|nvme[0-9]{1,3}n[1-9][0-9]{0,2})$/;
const id = s => typeof s === 'string' && /^[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}$/.test(s);
const names = (a, re, max) => Array.isArray(a) && a.length <= max && new Set(a).size === a.length && a.every(v => typeof v === 'string' && re.test(v));
const statusOK = v => id(v?.id) && Object.hasOwn(labels,v.operation) && Object.hasOwn(states,v.state);
const fields = ref({});
const options = ref(null);
const plan = ref(null);
const mode = ref('');
const checked = ref(false);
const typed = ref('');
const problem = ref('');
let revision = 0;
const pending = computed(() => options.value?.latest && !['verified','cancelled','restored'].includes(options.value.latest.state));
const tagged = computed(() => mode.value === 'tagged-bridge');
const network = computed(() => tagged.value || mode.value === 'untagged-bridge');
const devices = computed(() => (network.value ? options.value?.ports : options.value?.disks) || []);
const inputs = computed(() => network.value ? [
  { key: 'segment', label: 'Network label' }, { key: 'bridge', label: 'New bridge (br…)' },
  ...(tagged.value ? [{ key: 'vlan', label: 'VLAN (1–4094)', number: true, min: 1, max: 4094 }] : []),
  { key: 'mtu', label: 'MTU (576–9000)', number: true, min: 576, max: 9000 },
] : [
  { key: 'name', label: 'Pool name' },
  { key: 'required_mib', label: 'Required free space (MiB)', number: true, min: 1, max: 2 ** 40 },
]);
const change = computed(() => {
  const f = fields.value;
  if (!mode.value || !devices.value.includes(f.device)) return null;
  for (const k of inputs.value) {
    if (!f[k.key]) return null;
    const n = Number(f[k.key]);
    if (k.number && (!Number.isSafeInteger(n) || n < k.min || n > k.max)) return null;
  }
  if (network.value) {
    if (!/^[a-z][a-z0-9-]{0,31}$/.test(f.segment) || !/^br[A-Za-z0-9_-]{1,13}$/.test(f.bridge) ||
        f.bridge === f.device || (tagged.value && (f.device + '.' + Number(f.vlan)).length > 15)) return null;
    return { operation: mode.value, network: { segment: f.segment, port: f.device, bridge: f.bridge, vlan: tagged.value ? Number(f.vlan) : 0, mtu: Number(f.mtu) } };
  }
  if (!/^[a-zA-Z0-9][a-zA-Z0-9_-]{0,31}$/.test(f.name)) return null;
  return { operation: mode.value, pool: { name: f.name, disk: f.device, required_mib: Number(f.required_mib) } };
});
const button = computed(() => plan.value?.initialization ? 'Initialize this disk' : plan.value?.irreversible ? 'Review disk initialization' : 'Approve host change');
const canApprove = computed(() => Boolean(options.value?.can_change && plan.value?.review && !plan.value.blocked && !plan.value.no_change &&
  change.value && checked.value && (!plan.value.initialization || typed.value === plan.value.identity)));
function invalidate() {
  revision++;
  problem.value = '';
  plan.value = null;
  checked.value = false;
  typed.value = '';
}
function edit(key,value) { invalidate(); fields.value = { ...fields.value, [key]: value }; }
function choose(value) { invalidate(); mode.value = Object.hasOwn(labels,value) ? value : ''; fields.value = {}; }
function clear() { choose(''); options.value = null; }
onBeforeUnmount(clear);
const send = (action, fields = {}) => props.admin(action, { host: { node: props.node, ...fields } });
const load = () => props.run(async () => {
  clear();
  const rev = revision;
  try {
    const o = await send('host-options');
    if (rev !== revision) return;
    if (!names(o?.ports,ports,128) || !names(o.disks,disks,256) || typeof o.can_change !== 'boolean' ||
        (o.latest != null && !statusOK(o.latest))) throw new Error();
    options.value = o;
  } catch { if (rev === revision) problem.value = 'Could not check local devices. Check the MOS session, plugin storage and server version.'; }
});
function accept(v, expected, second) {
  const part = network.value ? 'network' : 'pool';
  if (v?.request?.operation !== expected.operation || !v.request[part] ||
      Object.entries(expected[part]).some(([k,value]) => v.request[part][k] !== value) ||
      v.request[network.value ? 'pool' : 'network'] != null || v.irreversible !== (mode.value === 'new-pool') ||
      (v.initialization ?? false) !== second ||
      ![v.before,v.after,v.impact,v.recovery].every(s => typeof s === 'string' && s.length > 0 && s.length <= 512)) throw new Error();
  if (v.no_change !== undefined && typeof v.no_change !== 'boolean') throw new Error();
  if (v.no_change) {
    if (expected.operation !== 'mount-pool' || v.blocked != null || v.review != null || second ||
        !/^0x(?:[0-9a-f]{16}|[0-9a-f]{32})$/.test(v.identity)) throw new Error();
  } else if (v.blocked) {
    if (typeof v.blocked !== 'string' || v.review || second) throw new Error();
  } else {
    const pattern = network.value ? /^(?:[0-9a-f]{2}:){5}[0-9a-f]{2}$/ : /^0x(?:[0-9a-f]{16}|[0-9a-f]{32})$/;
    if (!options.value?.can_change || !pattern.test(v.identity) || !id(v.review?.review_id) ||
        !(Date.parse(v.review.review_until) > Date.now())) throw new Error();
  }
  plan.value = v;
}
const preview = () => props.run(async () => {
  if (!change.value || pending.value) return;
  invalidate();
  const rev = revision, expected = change.value;
  try {
    const v = await send('host-preview', { change: expected });
    if (revision === rev) accept(v, expected, false);
  } catch { if (revision === rev) problem.value = 'Could not verify this host proposal. Check local devices and settings again.'; }
});
const cancel = () => props.run(async () => {
  const review_id = plan.value?.review?.review_id;
  invalidate();
  if (!review_id) return;
  try { await send('host-cancel',{ review_id }); }
  catch { problem.value = 'The local review was cleared. Cancellation could not be confirmed on the server.'; }
});
const uncertain = () => {
  clear();
  problem.value = 'The result is unknown. Check local devices and inspect the recorded operation. Do not repeat the change.';
};
const inspect = () => props.run(async () => {
  const last = options.value?.latest;
  if (!pending.value || !options.value.can_change) return;
  try {
    const v = await send('host-inspect',{ record: last.id });
    if (!statusOK(v) || v.id !== last.id || v.operation !== last.operation) throw new Error();
    options.value.latest = v;
  } catch { uncertain(); }
});
const approve = () => props.run(async () => {
  if (!canApprove.value || pending.value) return;
  const current = plan.value;
  if (!(Date.parse(current.review.review_until) > Date.now())) {
    invalidate();
    problem.value = 'This review expired. Preview the change again.';
    return;
  }
  const title = button.value + ' on ' + props.server + ' for ' + current.identity + '?';
  if (!globalThis.confirm([title,current.after,current.impact,current.recovery].join('\n\n'))) return;
  const final = current.initialization === true;
  const request = { change: change.value, review_id: current.review.review_id, confirm: true,
    ...(final ? { initialize: true, identity: typed.value } : {}) };
  invalidate();
  const rev = revision;
  try {
    const v = await send(final ? 'host-initialize' : 'host-approve', request);
    if (rev !== revision) return;
    if (current.irreversible && !final) {
      if (current.identity !== v?.identity || v?.review?.review_id === request.review_id) throw new Error();
      accept(v,request.change,true);
    } else {
      if (!statusOK(v) || v.operation !== request.change.operation) throw new Error();
      choose('');
      options.value.latest = v;
    }
  } catch { if (rev === revision) uncertain(); }
});
</script>

<style scoped>
.nc-host-prep { margin-block: .75rem; container: nc-host / inline-size; }
summary { cursor: pointer; font-weight: 600; }
p, label, dl { margin-block: .6rem; overflow-wrap: anywhere; }
.nc-host-fields, dl { display: grid; gap: .3rem 1rem; grid-template-columns: repeat(auto-fit,minmax(min(14rem,100%),1fr)); }
label { display: grid; gap: .25rem; }
.nc-host-check { display: flex; align-items: baseline; gap: .4rem; }
input, select { min-width: 0; max-width: 100%; border: 1px solid currentColor; border-radius: .3rem; padding: .4rem; }
input[type=checkbox] { flex-shrink: 0; }
.nc-host-diff, .nc-last-change { border-left: .2rem solid currentColor; margin-block: .8rem; padding-inline: 1rem; }
dl { grid-template-columns: minmax(0, 1fr); }
dt { font-weight: 600; }
dd { margin: 0; }
@container nc-host (min-width: 34rem) { dl { grid-template-columns: minmax(7rem, 22%) minmax(0, 1fr); } }
</style>
