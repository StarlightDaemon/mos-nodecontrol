<template>
  <details v-if="choices.length" class="nc-docker-check">
    <summary>Standalone Docker checks on {{ server }}</summary>
    <p>Compare a container with its saved MOS settings. This check leaves the container and its data unchanged.</p>
    <div data-nc-private="true">
      <div class="controls">
        <label>Local container
          <select :disabled="busy" :value="name" @change="choose($event.target.value)">
            <option value="">Choose a container</option>
            <option v-for="item in choices" :key="item.name" :value="item.name">{{ item.name }}</option>
          </select>
        </label>
        <v-btn size="small" :disabled="busy || !current" @click="compare">Check Docker requirements</v-btn>
        <v-btn v-if="name" size="small" variant="text" :disabled="busy" @click="choose('')">Clear results</v-btn>
      </div>
      <p v-if="problem" role="alert">{{ problem }}</p>
      <section v-if="report" aria-live="polite">
        <h4>{{ name }} · {{ report.state }}</h4>
        <p>Storage mounts {{ report.mounts }} · Published port entries {{ report.ports }}</p>
        <p><strong>Standalone Docker moves are unavailable.</strong> Check again after changes to the container or its dependencies.</p>
        <MigrationChecks :checks="report.checks" />
      </section>
    </div>
  </details>
</template>

<script setup>
import { computed, ref, watch } from 'vue';
import MigrationChecks from './MigrationChecks.vue';
const props = defineProps({ items: Array, server: String, admin: Function, run: Function, busy: Boolean });
const choices = computed(() => (props.items || []).filter(item => item.kind === 'docker' && !item.compose && item.name));
const name = ref('');
const report = ref(null);
const problem = ref('');
const current = computed(() => choices.value.find(item => item.name === name.value));
let revision = 0;
const reset = () => { revision++; report.value = null; problem.value = ''; };
const choose = value => { reset(); name.value = value; };
// Inventory refreshes replace row objects even when nothing changed.
watch([() => !!current.value, () => current.value?.state], () => {
  reset();
  if (!current.value) name.value = '';
});
const count = (value, limit) => Number.isInteger(value) && value >= 0 && value <= limit;
const findings = rows => Array.isArray(rows) && rows.length > 0 && rows.length <= 32 &&
  rows.every(row => row && ['blocked', 'observed', 'unknown', 'unverified'].includes(row.status) &&
    [row.subject, row.detail].every(value => typeof value === 'string' && value.trim() && value.length <= 512)) &&
  new Set(rows.map(row => row.subject)).size === rows.length && rows.some(row => row.status === 'blocked');
const compare = () => props.run(async () => {
  if (!current.value) return;
  reset();
  const turn = revision;
  try {
    const result = await props.admin('docker-check', { ref: 'docker/' + name.value });
    if (turn !== revision) return;
    if (!['running', 'stopped', 'unknown'].includes(result?.state) ||
        !count(result.mounts, 32) || !count(result.ports, 64) || !findings(result.checks)) throw new Error();
    report.value = result;
  } catch {
    if (turn === revision) problem.value = 'Docker check unavailable. Refresh the workload list and check the local Docker service and MOS administrator session.';
  }
}, 'docker');
</script>

<style scoped>
.nc-docker-check { margin: 1rem 0; padding: .8rem; border: 1px solid rgba(var(--v-theme-on-surface), .25); border-radius: .5rem; overflow-wrap: anywhere; }
summary { cursor: pointer; font-weight: 600; }
.controls { display: flex; gap: .75rem; align-items: end; flex-wrap: wrap; margin: .6rem 0; }
.controls label { display: block; max-width: 100%; min-width: 0; }
.controls select { display: block; max-width: 100%; margin-top: .25rem; padding: .45rem .65rem; border: 1px solid currentColor; border-radius: .35rem; }
.nc-docker-check p { margin: .45rem 0; }
</style>
