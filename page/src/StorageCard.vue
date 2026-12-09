<template>
  <div class="nc-storage">
    <v-card class="mt-4">
      <v-card-title>Storage health</v-card-title>
      <v-card-text>
        <p v-if="error" class="nc-note" role="status">Storage health could not be read: {{ error }}</p>
        <p v-else-if="!loaded" class="nc-hint">Loading…</p>
        <template v-else>
          <p v-if="summary" class="nc-note" role="status">{{ summary }}</p>
          <p class="nc-hint nc-first">Read from what MOS already records (its disk monitor and SnapRAID) every 30 minutes. Nothing here wakes a sleeping disk.</p>
          <section v-for="block in blocks" :key="block.id" class="nc-server">
            <h3>{{ block.name }}<small v-if="block.local"> this server</small></h3>
            <p v-if="block.note" class="nc-hint">{{ block.note }}</p>
            <table v-if="block.disks.length" class="nc-table" :aria-label="'Disks of ' + block.name">
              <thead><tr><th scope="col">Disk</th><th scope="col">Model</th><th scope="col">Temperature</th><th scope="col">Health</th></tr></thead>
              <tbody>
                <tr v-for="(d, i) in block.disks" :key="i" :class="{ 'is-attention': d.attention }">
                  <td data-label="Disk">{{ d.name }}</td>
                  <td data-label="Model">{{ d.model }}</td>
                  <td data-label="Temperature">{{ d.temp }}</td>
                  <td data-label="Health">{{ d.health }}<small v-if="d.updated"> · {{ d.updated }}</small></td>
                </tr>
              </tbody>
            </table>
            <table v-if="block.pools.length" class="nc-table" :aria-label="'Pools of ' + block.name">
              <thead><tr><th scope="col">Pool</th><th scope="col">Parity</th><th scope="col">Forecast</th></tr></thead>
              <tbody>
                <tr v-for="p in block.pools" :key="p.name" :class="{ 'is-attention': p.soon }">
                  <td data-label="Pool">{{ p.name }}</td>
                  <td data-label="Parity">{{ p.parity }}</td>
                  <td data-label="Forecast">{{ p.forecast }}</td>
                </tr>
              </tbody>
            </table>
          </section>
        </template>
      </v-card-text>
    </v-card>
  </div>
</template>

<script setup>
import { computed, onMounted, onUnmounted, ref } from 'vue';
import { attention, servers } from './storage.js';

const props = defineProps({ query: { type: Function, required: true } });
const answer = ref({});
const loaded = ref(false);
const error = ref('');
const blocks = computed(() => servers(answer.value));
const summary = computed(() => attention(blocks.value));
// Each server reads its files every 30 minutes, so asking every 5 minutes
// while the view is open is plenty.
let timer = 0;
const load = async () => {
  try { answer.value = await props.query('storage', 'cluster'); loaded.value = true; error.value = ''; } catch (e) { error.value = e.message; }
};
onMounted(() => { load(); timer = setInterval(load, 300000); });
onUnmounted(() => clearInterval(timer));
</script>

<style scoped>
.nc-server { margin-top: .8rem; }
.nc-server h3 { font-size: 1rem; font-weight: 600; margin: 0 0 .3rem; }
.nc-server h3 small { font-weight: 400; opacity: .75; }
.nc-table { width: 100%; border-collapse: collapse; margin-bottom: .6rem; font-size: .9rem; }
.nc-table th { text-align: left; font-weight: 600; padding: .3rem .5rem .3rem 0; border-bottom: 1px solid rgba(var(--v-theme-on-surface), .2); }
.nc-table td { padding: .3rem .5rem .3rem 0; border-bottom: 1px solid rgba(var(--v-theme-on-surface), .08); overflow-wrap: anywhere; }
.nc-table td small { opacity: .75; }
.is-attention td { color: rgb(var(--v-theme-warning)); }
.nc-note { display: block; margin: .2rem 0 .5rem; font-size: .85rem; color: rgb(var(--v-theme-warning)); }
.nc-hint { font-size: .82rem; opacity: .75; margin: 0 0 .5rem; }
</style>
