<template>
  <div class="nc-activity">
    <p v-if="error" class="nc-note" role="status">Activity is not updating: {{ error }}</p>
    <p v-for="note in gaps" :key="note" class="nc-note" role="status">{{ note }}</p>
    <div class="nc-filters">
      <label>Server
        <select :value="server" @change="$emit('server', $event.target.value)">
          <option value="">All servers</option>
          <option v-for="s in servers" :key="s.id" :value="s.id">{{ s.hostname }}</option>
        </select>
      </label>
      <div class="nc-switch" role="group" aria-label="Kind of entry">
        <button v-for="(label, key) in GROUPS" :key="key" type="button" :aria-pressed="group === key" @click="$emit('group', key)">{{ label }}</button>
      </div>
    </div>
    <p v-if="!rows.length" class="nc-hint">{{ ready ? 'Nothing recorded yet. Pairing, lock changes, workload controls and tasks appear here.' : 'Loading…' }}</p>
    <ol v-else class="nc-timeline">
      <li v-for="row in shown" :key="row.node + ':' + row.seq">
        <time :datetime="row.time">{{ when(row.time) }}</time>
        <span class="nc-where">{{ row.server }}</span>
        <strong :title="names[row.subject] ? row.subject : undefined">{{ describe(row, names).title }}</strong>
        <small>{{ byline(row) }}</small>
      </li>
    </ol>
    <button v-if="rows.length > shown.length" type="button" class="nc-more" @click="count += 100">Show older entries ({{ rows.length - shown.length }} more)</button>
    <p class="nc-hint">Each server keeps its own record for 90 days or 10,000 entries and reports only about itself. Entries never name a MOS user.</p>
  </div>
</template>

<script setup>
import { computed, ref } from 'vue';
import { GROUPS, actor, describe, notes } from './activity.js';

const props = defineProps({
  servers: { type: Array, default: () => [] },
  rows: { type: Array, default: () => [] },
  names: { type: Object, default: () => ({}) },
  server: { type: String, default: '' },
  group: { type: String, default: 'all' },
  ready: { type: Boolean, default: false },
  error: { type: String, default: '' },
});
defineEmits(['server', 'group']);
const count = ref(100);
const shown = computed(() => props.rows.slice(0, count.value));
const gaps = computed(() => notes(props.servers));
const when = time => { const d = new Date(time); return Number.isNaN(d.getTime()) ? time : d.toLocaleString(); };
const byline = row => { const note = describe(row, props.names).note; return actor(row, row.server) + (note ? ` · ${note}` : ''); };
</script>

<style scoped>
/* Laid out for a phone first: one column of entries, each a small stack.
   From 40rem of available width the time and the server sit beside the text. */
.nc-activity { container-type: inline-size; }
.nc-filters { display: flex; flex-wrap: wrap; align-items: center; gap: .6rem; margin-bottom: .8rem; }
.nc-filters label { display: flex; flex-direction: column; font-size: .8rem; gap: .15rem; flex: 1 1 12rem; }
.nc-filters select { min-height: 44px; padding: 0 .6rem; border: 1px solid rgba(var(--v-theme-on-surface), .3); border-radius: 6px; font-size: 1rem; background: transparent; color: inherit; }
.nc-switch { display: inline-flex; flex-wrap: wrap; border: 1px solid rgba(var(--v-theme-on-surface), .3); border-radius: 6px; overflow: hidden; }
.nc-switch button { flex: 1 1 auto; min-height: 44px; padding: 0 .9rem; font-size: .9rem; }
.nc-switch button[aria-pressed=true] { background: rgba(var(--v-theme-primary), .2); font-weight: 600; }
.nc-switch button:focus-visible, .nc-more:focus-visible, .nc-filters select:focus-visible { outline: 2px solid currentColor; outline-offset: -2px; }
.nc-timeline { list-style: none; margin: 0; padding: 0; }
.nc-timeline li { display: grid; grid-template-columns: 1fr auto; gap: .1rem .6rem; padding: .6rem 0; border-top: 1px solid rgba(var(--v-theme-on-surface), .12); }
.nc-timeline time { font-size: .8rem; opacity: .75; font-variant-numeric: tabular-nums; }
.nc-where { justify-self: end; padding: .05rem .5rem; border-radius: 999px; font-size: .75rem; border: 1px solid rgba(var(--v-theme-on-surface), .35); max-width: 12rem; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.nc-timeline strong { grid-column: 1 / -1; font-weight: 600; overflow-wrap: anywhere; }
.nc-timeline small { grid-column: 1 / -1; opacity: .75; overflow-wrap: anywhere; }
.nc-more { min-height: 44px; margin-top: .6rem; padding: 0 1rem; border: 1px solid rgba(var(--v-theme-on-surface), .3); border-radius: 6px; }
.nc-note { display: block; margin: .2rem 0 .5rem; font-size: .85rem; color: rgb(var(--v-theme-warning)); }
.nc-hint { font-size: .82rem; opacity: .75; margin: .6rem 0 0; }
@container (min-width: 40rem) {
  .nc-timeline li { grid-template-columns: 11rem 9rem 1fr; align-items: baseline; }
  .nc-where { justify-self: start; }
  .nc-timeline strong { grid-column: 3; grid-row: 1; }
  .nc-timeline small { grid-column: 3; grid-row: 2; }
}
</style>
