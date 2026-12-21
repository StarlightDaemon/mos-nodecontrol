<template>
  <details class="nc-network-labels">
    <summary>Network labels for LXC moves on {{ server }}</summary>
    <p>Use a label when the same network has different bridge names on two servers. Confirm the same label on each server. Both bridges must reach the same devices. A matching VLAN and MTU alone cannot prove that.</p>
    <p>This saves a local MOS NodeControl rule. It leaves the host network unchanged. Unlabelled interfaces still require the same name at both ends.</p>
    <div class="nc-label-buttons">
      <v-btn size="small" :disabled="busy" @click="refresh">{{ rows ? 'Refresh bridges' : 'Check local bridges' }}</v-btn>
      <v-btn v-if="rows" size="small" variant="text" :disabled="busy" @click="clear">Clear results</v-btn>
    </div>
    <div data-nc-private="true">
      <p v-if="notice" role="status">{{ notice }}</p>
      <p v-if="problem" role="alert">{{ problem }}</p>
      <p v-if="rows && !rows.length">No Linux bridges found. This page can only map existing bridges.</p>
      <template v-if="rows?.length">
        <label>Local bridge
          <select :disabled="busy" :value="selected" @change="choose($event.target.value)">
            <option disabled value="">Choose a bridge</option>
            <option v-for="item in rows" :key="item.name" :value="item.name">{{ item.name }}{{ item.approved ? ' · ' + item.approved.label : '' }}{{ item.blocked ? ' · unavailable' : item.approved && !item.verified ? ' · check wiring' : '' }}</option>
          </select>
        </label>
        <section v-if="row">
          <p v-if="row.blocked" role="alert">{{ row.blocked }}</p>
          <p v-else><strong>{{ row.name }}</strong> · uplink {{ row.uplink }} · {{ row.vlan ? 'VLAN ' + row.vlan : 'untagged' }} · MTU {{ row.mtu }}</p>
          <p v-if="row.approved">Saved label <strong>{{ row.approved.label }}</strong> · {{ row.verified ? 'local wiring unchanged' : 'mapping paused until verified' }}</p>
          <p v-if="row.profiles">LXC move profiles using this bridge · {{ row.profiles }}. Prepare existing moves again after the first approval.</p>
          <p v-if="row.pinned">Saved profiles require the original label, MTU and VLAN.</p>
          <div v-if="!row.blocked && !removing">
            <label>Network label
              <input type="text" :disabled="busy || row.pinned" :value="label" maxlength="32" autocomplete="off" spellcheck="false" @input="edit($event.target.value)" />
            </label>
            <p>Use a short shared name, such as office. Start with a lowercase letter and use lowercase letters, digits and hyphens. Linked move participants can see it. Keep it free of secrets.</p>
            <p v-if="duplicate" role="alert">Another bridge already uses that label.</p>
          </div>
          <p v-if="row.approved && !row.pinned">
            <v-btn size="small" variant="text" :disabled="busy" @click="toggleRemove">{{ removing ? 'Keep label' : 'Remove label' }}</v-btn>
          </p>
          <template v-if="removing || !row.blocked">
            <label class="nc-label-confirm">
              <input type="checkbox" :disabled="busy || !valid" :checked="confirmed" @change="confirmed = $event.target.checked" />
              <span v-if="removing">Remove this label from {{ row.name }} and require an identical interface name for unlabelled moves.</span>
              <span v-else>I verified the switch and wiring for {{ row.name }} on {{ server }} and the network labelled {{ label || '…' }}.</span>
            </label>
            <v-btn size="small" :disabled="busy || !valid || !confirmed" @click="save">{{ removing ? 'Confirm removal' : 'Confirm local mapping' }}</v-btn>
          </template>
        </section>
      </template>
    </div>
  </details>
</template>

<script setup>
import { computed, ref } from 'vue';

const props = defineProps({ server: String, admin: Function, run: Function, busy: Boolean });
const rows = ref(null);
const selected = ref('');
const label = ref('');
const confirmed = ref(false);
const removing = ref(false);
const problem = ref('');
const notice = ref('');
const row = computed(() => rows.value?.find(item => item.name === selected.value));
const duplicate = computed(() => rows.value?.some(item => item.name !== selected.value && item.approved?.label === label.value));
const valid = computed(() => {
  const r = row.value;
  if (!r?.revision) return false;
  if (removing.value) return Boolean(r.approved && !r.pinned);
  if (r.blocked || duplicate.value || !/^[a-z][a-z0-9-]{0,31}$/.test(label.value)) return false;
  return !r.pinned || (r.approved?.label === label.value && r.approved.mtu === r.mtu && r.approved.vlan === r.vlan);
});
function edit(value) {
  label.value = value;
  confirmed.value = false;
}
function choose(name) {
  selected.value = name;
  removing.value = false;
  edit(row.value?.approved?.label || '');
}
function toggleRemove() {
  removing.value = !removing.value;
  confirmed.value = false;
}
function clear() {
  rows.value = null;
  choose('');
  problem.value = '';
  notice.value = '';
}
async function read() {
  try {
    const next = await props.admin('bridge-list');
    if (!Array.isArray(next) || !next.every(item => item?.name && item.revision)) throw new Error();
    rows.value = next;
  } catch {
    problem.value = 'Could not check local bridges. Check the MOS administrator session and agent version.';
  }
}
const refresh = () => props.run(async () => { clear(); await read(); }, 'network');
const save = () => props.run(async () => {
  if (!confirmed.value || !valid.value) return;
  const bridge = { name: selected.value, revision: row.value.revision, label: removing.value ? '' : label.value, remove: removing.value, confirm: true };
  clear();
  try {
    if (await props.admin('bridge-set', { bridge }) !== true) throw new Error();
    notice.value = bridge.remove ? 'Local network label removed.' : 'Local mapping confirmed. Check the matching label on the other server before moving.';
  } catch {
    problem.value = 'The change was not confirmed. Check the current local mapping and wiring before trying again.';
  }
  await read();
  choose(bridge.name);
}, 'network');
</script>

<style scoped>
.nc-network-labels { margin: 1rem 0; padding: .85rem; border: 1px solid rgba(var(--v-theme-on-surface), .25); border-radius: .5rem; overflow-wrap: anywhere; }
summary { cursor: pointer; font-weight: 600; }
p, label, .nc-label-buttons { margin: .7rem 0; }
label, .nc-label-buttons { display: flex; flex-wrap: wrap; align-items: center; gap: .6rem; }
.nc-label-confirm { flex-wrap: nowrap; align-items: baseline; }
input[type=text], select { min-width: 0; max-width: 100%; border: 1px solid currentColor; border-radius: .3rem; padding: .35rem; }
input[type=checkbox] { flex-shrink: 0; }
</style>
