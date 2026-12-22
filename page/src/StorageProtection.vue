<template>
  <section class="nc-storage-protection" data-nc-nocopy aria-label="Storage encryption">
    <h4 v-if="!candidate">Storage encryption on this server</h4>
    <p>{{ candidate ? 'Check the selected pool before storing the server identity.' : 'Check the mounted folders used by MOS NodeControl.' }}</p>
    <v-btn size="small" :disabled="busy" @click="check">{{ rows.length ? 'Check encryption again' : 'Check encryption' }}</v-btn>
    <v-btn v-if="rows.length || failed" variant="text" size="small" :disabled="busy" @click="clear">Hide results</v-btn>
    <p v-if="failed" role="alert">Could not verify storage. Refresh this server and check your administrator session.</p>
    <div v-if="rows.length" data-nc-private="true" role="status">
      <p>Checked at {{ checked }}. Check again after any storage change.</p>
      <dl>
        <template v-for="row in rows" :key="row.label">
          <dt>{{ row.label }}</dt>
          <dd>{{ row.text }}</dd>
        </template>
      </dl>
      <p v-if="rows.some(row => row.caution)">Treat unknown locations as unprotected. Check that the intended encrypted pool is unlocked and mounted in MOS before storing sensitive data.</p>
      <p>This checks active LUKS2 encryption on supported mounts. Missing folders and other layouts may be unknown. Check backups, key recovery, and any underlying host separately.</p>
    </div>
  </section>
</template>

<script setup>
import { onBeforeUnmount, ref, watch } from 'vue';

const props = defineProps({ candidate: String, busy: Boolean, run: Function, admin: Function });
const rows = ref([]);
const checked = ref('');
const failed = ref(false);
let generation = 0;
function clear() {
  generation++;
  rows.value = [];
  checked.value = '';
  failed.value = false;
}
watch(() => props.candidate, clear);
onBeforeUnmount(clear);

const labels = [
  ['identity', 'Identity and settings'],
  ['tasks', 'Task history'],
  ['transfers', 'Plugin transfer folder'],
  ['logs', 'Current log folder'],
  ['lxc', 'LXC storage folder'],
];
function describe(key, value) {
  if (value === 'luks2') return 'LUKS2 active in MOS';
  if (value === 'direct') return 'Direct disk or partition · no MOS disk encryption detected';
  if (key === 'logs' && value === 'fallback') return 'Fallback log · encryption unknown';
  return 'Unknown';
}
function check() {
  return props.run(async () => {
    clear();
    const id = generation;
    const pool = props.candidate;
    try {
      const result = pool ? await props.admin('pool-protection', { address: pool }) : await props.admin('storage-protection');
      if (id !== generation || pool !== props.candidate) return;
      const fields = pool ? [['pool', 'Selected pool']] : labels;
      if (!result || !fields.every(([key]) => typeof result[key] === 'string')) throw new Error();
      rows.value = fields.map(([key, label]) => ({
        label, text: describe(key, result[key]), caution: result[key] !== 'luks2',
      }));
      checked.value = new Date().toLocaleTimeString();
    } catch {
      if (id === generation) failed.value = true;
    }
  }, props.candidate ? 'setup' : 'server');
}
</script>

<style scoped>
.nc-storage-protection { margin-block: 1rem; container-type: inline-size; }
.nc-storage-protection p { margin-block: .4rem; max-width: 68ch; }
.nc-storage-protection dl { display: grid; grid-template-columns: minmax(0, 1fr); gap: .15rem; }
.nc-storage-protection dt { font-weight: 600; }
.nc-storage-protection dd { margin: 0 0 .4rem; overflow-wrap: anywhere; }
@container (min-width: 34rem) {
  .nc-storage-protection dl { grid-template-columns: minmax(9rem, 14rem) 1fr; gap: .4rem 1rem; }
  .nc-storage-protection dd { margin-bottom: 0; }
}
</style>
