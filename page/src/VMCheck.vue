<template>
  <details class="nc-vm-check">
    <summary>Virtual machine checks on {{ server }}</summary>
    <p>Compare a local VM with another linked server. This read-only check cannot move or start a VM. A running guest requires live migration.</p>
    <div class="vm-controls">
      <v-btn size="small" :disabled="busy" @click="refresh">{{ list ? 'Refresh VM list' : 'Check local VMs' }}</v-btn>
      <v-btn v-if="list" variant="text" size="small" :disabled="busy" @click="clear">Clear results</v-btn>
    </div>
    <div data-nc-private="true" class="vm-results">
      <p v-if="problem" role="alert">{{ problem }}</p>
      <template v-if="list">
        <p role="status">{{ hostSummary(list.host) }}</p>
        <p v-if="!list.known" class="vm-blocked">VM inventory unavailable. Check the system libvirt service in MOS before taking this host offline.</p>
        <p v-else-if="!list.names.length">Libvirt returned an empty VM list.</p>
        <template v-else>
          <div class="vm-controls">
            <label>Local VM
              <select :value="guest" :disabled="busy" @change="selectGuest($event.target.value)">
                <option value="">Choose a VM</option>
                <option v-for="name in list.names" :key="name" :value="name">{{ name }}</option>
              </select>
            </label>
            <label>Compare with
              <select :value="target" :disabled="busy" @change="selectTarget($event.target.value)">
                <option value="">Choose a linked server</option>
                <option v-for="id in destinations" :key="id" :value="id">{{ label(id) }}</option>
              </select>
            </label>
            <label>CPU model to check (optional)
              <input type="text" :value="model" :disabled="busy" maxlength="96" spellcheck="false" autocomplete="off"
                :aria-invalid="!validModel" aria-describedby="vm-cpu-help" @input="selectModel($event.target.value)" />
            </label>
            <v-btn size="small" :disabled="busy || !canCompare" @click="compare">Compare VM requirements</v-btn>
          </div>
          <p id="vm-cpu-help">Enter a named CPU model to check it on both hosts. The linked server receives the model name. This does not change the guest or prove KVM compatibility.</p>
          <p v-if="!validModel" role="alert">Use a specific model name with letters, numbers, periods, underscores, plus signs or hyphens. Leave it empty to skip this check.</p>
          <p v-if="!destinations.length">A linked destination must be online and permit inventory for this server.</p>
        </template>
        <section v-if="report" aria-live="polite">
          <h4>{{ report.guest.name }} · {{ report.guest.state }}</h4>
          <p><strong>{{ mode(report.guest.mode) }}</strong> · {{ report.guest.architecture }} · {{ report.guest.machine }} · {{ report.guest.firmware }}</p>
          <p>{{ report.guest.vcpus }} vCPUs · {{ report.guest.cpu }} · {{ report.guest.memory_mib || 'unknown' }} MiB memory</p>
          <ul>
            <li v-for="(disk,i) in report.guest.disks" :key="'disk'+i">Disk {{ disk.target }} · {{ disk.bus }} · {{ disk.format }} · {{ disk.capacity_bytes ? capacity(disk.capacity_bytes) : 'capacity unknown' }}</li>
            <li v-for="(nic,i) in report.guest.nics" :key="'nic'+i">Network {{ i+1 }} · {{ nic.model }} · bridge {{ nic.bridge }}</li>
          </ul>
          <p><strong>{{ server }}</strong> · {{ hostSummary(report.source) }}</p>
          <p><strong>{{ label(report.node) }}</strong> · {{ hostSummary(report.destination) }}</p>
          <p v-if="report.cpu_model">Tested CPU model · <strong>{{ report.cpu_model }}</strong></p>
          <p class="vm-blocked">VM moves are unavailable. Observed capabilities alone cannot establish safe transfer.</p>
          <p v-if="report.guest.mode === 'live'">Job and disk activity can change. Compare again after any VM or storage work. This check leaves the guest running.</p>
          <section v-for="group in groups" :key="group.title">
            <h5>{{ group.title }} ({{ group.rows.length }})</h5>
            <ul class="vm-checks">
              <li v-for="(check,i) in group.rows" :key="i">
                <strong>{{ check.subject }} · {{ check.status }}</strong> — {{ check.detail }}
              </li>
            </ul>
          </section>
        </section>
        <section class="vm-storage">
          <h4>Local VM storage</h4>
          <p>Check the pool selected for MOS NodeControl on this server. This does not inspect disks, create folders or approve a move.</p>
          <div class="vm-controls">
            <v-btn size="small" variant="text" :disabled="busy" @click="checkStorage(false)">Check pool ownership</v-btn>
            <template v-if="needsFolder">
              <label>Existing protected folder
                <input type="text" :value="folder" :disabled="busy" maxlength="128" spellcheck="false" autocomplete="off"
                  aria-describedby="vm-folder-help" :aria-invalid="!!folder && !validFolder" @input="editFolder($event.target.value)" />
              </label>
              <v-btn size="small" :disabled="busy || !validFolder" @click="checkStorage(true)">Check folder protection</v-btn>
            </template>
          </div>
          <p v-if="needsFolder" id="vm-folder-help">Use one folder name directly under the pool. Its name stays on this server. Keep the pool owner and existing folders unchanged.</p>
          <p v-if="needsFolder && folder && !validFolder" role="alert">Enter one dedicated VM folder name without a path or spaces.</p>
          <p v-if="storage" role="status">{{ storageText[storage] }}</p>
        </section>
      </template>
    </div>
  </details>
</template>

<script setup>
import { computed, ref, watch } from 'vue';
import { bytes as capacity } from './metrics.js';

const props = defineProps({
  server: String, peers: Array, label: Function, admin: Function, run: Function, busy: Boolean,
});
const list = ref(null);
const report = ref(null);
const groups = computed(() => {
  const rows = report.value?.checks || [];
  return [
    { title: 'Blockers', rows: rows.filter(row => row.status === 'blocked') },
    { title: 'Still to verify', rows: rows.filter(row => row.status !== 'blocked' && row.status !== 'observed') },
    { title: 'Observed', rows: rows.filter(row => row.status === 'observed') },
  ].filter(group => group.rows.length);
});
const problem = ref('');
const guest = ref('');
const target = ref('');
const model = ref('');
const storage = ref('');
const folder = ref('');
const needsFolder = ref(false);
const validFolder = computed(() => /^[a-z0-9][a-z0-9_.-]{0,127}$/i.test(folder.value) && !['lxc', 'docker', 'nodecontrol-apps'].includes(folder.value));
const storageText = {
  'root-owned': 'Root owns this pool. Each guest still needs a separate disk and access check.',
  'protection-required': 'MOS owns this pool. Stopped VM storage needs a separately verified immutable folder to prevent replacement.',
  'wrong-policy': 'The selected pool no longer requires this folder check. Check pool ownership again.',
  'runtime-unknown': 'Could not verify the local QEMU account against libvirt. Check KVM and the VM service in MOS.',
  'unverified-folder': 'Folder protection could not be verified. Check the immutable flag, root ownership and traversal permission for QEMU.',
  'verified-folder': 'Folder protection and QEMU traversal verified. Guest disks and ownership still need separate checks.',
  unknown: 'Pool ownership could not be verified. Check the selected writable ext4 pool, permissions and local MOS account.',
  unavailable: 'Storage check unavailable. Check the plugin version and MOS administrator session.',
};
let storageRevision = 0;
const editFolder = value => { storageRevision++; folder.value = value; storage.value = ''; };
const clearStorage = () => { editFolder(''); needsFolder.value = false; };
const checkStorage = withFolder => props.run(async () => {
  if (!list.value || (withFolder && (!needsFolder.value || !validFolder.value))) return;
  if (!withFolder) clearStorage();
  const current = ++storageRevision;
  storage.value = '';
  try {
    const reply = await props.admin('vm-storage', { vm_storage: { folder: withFolder ? folder.value : '' } });
    if (current !== storageRevision) return;
    const allowed = withFolder ? ['wrong-policy', 'runtime-unknown', 'unverified-folder', 'verified-folder', 'unknown']
      : ['root-owned', 'protection-required', 'unknown'];
    if (!allowed.includes(reply?.status)) throw new Error();
    needsFolder.value = ['protection-required', 'runtime-unknown', 'unverified-folder', 'verified-folder'].includes(reply.status);
    if (!needsFolder.value) folder.value = '';
    storage.value = reply.status;
  } catch {
    if (current === storageRevision) storage.value = 'unavailable';
  }
}, 'vm');
const validModel = computed(() => !model.value || (/^[a-z0-9][a-z0-9_.+-]{0,95}$/i.test(model.value) &&
  !/^(host|host-model|host-passthrough|max|unknown|default|native)$/i.test(model.value)));
const destinations = computed(() => props.peers.filter(p => p.reachable && p.peer?.node_id).map(p => p.peer.node_id));
const canCompare = computed(() => validModel.value && list.value?.known && list.value.names.includes(guest.value) && destinations.value.includes(target.value));
const mode = value => ({ live: 'Live migration required', offline: 'Keep stopped', blocked: 'State needs review' })[value] || 'State unknown';
const hostSummary = host => {
  const kvm = host.kvm ? 'KVM device present' : 'KVM device missing';
  if (!host.socket) return kvm + ' · no system libvirt socket detected';
  if (!host.probed) return kvm + ' · capabilities unavailable';
  const count = host.cpu_feature_count;
  const features = Number.isInteger(count) && count > 0 ? ['CPU features listed ' + count] : [];
  return [kvm, host.architecture, host.cpu || 'CPU unknown', ...features, 'libvirt ' + (host.libvirt || 'unknown'), 'QEMU ' + (host.qemu || 'unknown')].join(' · ');
};
let revision = 0;
const reset = () => { revision++; report.value = null; problem.value = ''; };
const selectModel = value => { reset(); model.value = value; };
const selectGuest = value => { selectModel(''); guest.value = value; };
const selectTarget = value => { selectModel(''); target.value = value; };
const clear = () => { clearStorage(); selectModel(''); list.value = null; guest.value = ''; target.value = ''; };
watch(destinations, ids => { if (target.value && !ids.includes(target.value)) selectTarget(''); });
const refresh = () => props.run(async () => {
  clear();
  try {
    const result = await props.admin('vm-list');
    if (!result?.host || (result.known && !Array.isArray(result.names))) throw new Error();
    list.value = result;
  } catch {
    problem.value = 'Could not read local VMs. Check the agent version and your MOS administrator session.';
  }
}, 'vm');
const compare = () => props.run(async () => {
  if (!canCompare.value) return;
  reset();
  const current = revision;
  const vm = { name: guest.value, destination: target.value };
  if (model.value) vm.cpu_model = model.value;
  try {
    const result = await props.admin('vm-compare', { vm });
    if (current !== revision) return;
    if (result?.guest?.name !== vm.name || result.node !== vm.destination || result.cpu_model !== vm.cpu_model ||
        !result.source || !result.destination || !Array.isArray(result.checks) || !result.checks.length ||
        !result.checks.every(row => row && ['subject', 'status', 'detail'].every(key =>
          typeof row[key] === 'string' && row[key].trim()))) throw new Error();
    report.value = result;
  } catch {
    if (current === revision) problem.value = 'Comparison unavailable. Refresh the VM list and check libvirt, agent versions and inventory permission on the destination.';
  }
}, 'vm');
</script>

<style scoped>
.nc-vm-check { margin: 1rem 0; padding: .8rem; border: 1px solid rgba(var(--v-theme-on-surface), .25); border-radius: .5rem; overflow-wrap: anywhere; }
summary { cursor: pointer; font-weight: 600; }
.vm-controls { display: flex; gap: .75rem; align-items: end; flex-wrap: wrap; margin: .6rem 0; }
.vm-controls label { display: block; max-width: 100%; min-width: 0; }
.vm-controls select, .vm-controls input { display: block; max-width: 100%; margin-top: .25rem; padding: .45rem .65rem; border: 1px solid currentColor; border-radius: .35rem; }
.vm-checks, .vm-results ul { padding-inline-start: 1.2rem; }
.vm-results h5 { margin-top: 1rem; font-size: inherit; font-weight: 600; }
.vm-storage { border-top: 1px solid rgba(var(--v-theme-on-surface), .2); margin-top: 1rem; padding-top: .75rem; }
.vm-checks li, .vm-results p, .nc-vm-check p { margin: .45rem 0; }
.vm-blocked { font-weight: 600; }
</style>
