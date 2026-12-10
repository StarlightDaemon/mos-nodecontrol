<template>
  <div class="nc-rolling">
    <v-card class="mt-4">
      <v-card-title>Rolling update</v-card-title>
      <v-card-text>
        <p>Bring every server to MOS NodeControl {{ target }}, the version this server runs, one server at a time. This checklist is kept in this browser only.</p>
        <template v-if="!shown">
          <p v-if="!behind.length">Every answering server runs {{ target }}.</p>
          <v-btn v-else size="small" :disabled="!target" @click="start">Start a rolling update of {{ behind.length }} server{{ behind.length === 1 ? '' : 's' }} to {{ target }}</v-btn>
          <p v-if="silent.length">Not answering, so not in the checklist: {{ silent.join(', ') }}. Update {{ silent.length === 1 ? 'it' : 'them' }} when {{ silent.length === 1 ? 'it answers' : 'they answer' }}, or start again then.</p>
        </template>
        <template v-else>
          <ol class="nc-rolling-list">
            <li v-for="row in shown.rows" :key="row.id">{{ row.name }} ({{ row.version || 'version not known' }}): {{ ROW_WORDS[row.state] }}</li>
          </ol>
          <div v-if="shown.current" class="nc-rolling-step">
            <h4>Now: {{ shown.current.name }}</h4>
            <ol>
              <li>Optional: move its workloads away first, under Manage → Moves → Maintenance and evacuation, with {{ shown.current.name }} as the source server.</li>
              <li>Update it: <v-btn v-if="remote" size="small" variant="text" :disabled="busy || shown.current.back || !shown.current.reachable || asked === shown.current.id" @click="update">Ask {{ shown.current.name }} to update to {{ target }}</v-btn>
                (only if {{ shown.current.name }} allows it under Manage → This server), or update MOS NodeControl in MOS on {{ shown.current.name }} itself.</li>
              <li role="status">{{ waitText(shown.current, target) }}</li>
              <li>Optional: move its workloads back.</li>
            </ol>
            <p v-if="note" class="nc-outcome" role="status">{{ note }}</p>
            <v-btn size="small" :disabled="!shown.current.back" @click="go">{{ last ? 'Finish' : 'Next server' }}</v-btn>
          </div>
          <p v-else role="status">Every server in the checklist runs {{ target }}.</p>
          <v-btn size="small" variant="text" @click="stop">{{ shown.finished ? 'Close the checklist' : 'Stop the rolling update' }}</v-btn>
        </template>
      </v-card-text>
    </v-card>
  </div>
</template>

<script setup>
import { computed, ref } from 'vue';
import { load, next, notAnswering, plan, save, view, waitText } from './rolling.js';

const props = defineProps({
  nodes: { type: Array, default: () => [] },
  // remote(id, version) asks a linked server to update (item 9's action);
  // it confirms and returns a sentence.
  remote: { type: Function, default: null },
});
const ROW_WORDS = { done: 'done', current: 'now', waiting: 'waiting its turn' };
const storage = globalThis.localStorage;
const state = ref(storage ? load(storage) : null);
const busy = ref(false);
// The server that accepted the update: it is not asked again from here.
const asked = ref('');
const note = ref('');
const target = computed(() => props.nodes.find(n => n.local)?.pluginVersion || '');
const behind = computed(() => props.nodes.filter(n => !n.local && n.reachable && n.pluginVersion && n.pluginVersion !== target.value));
const silent = computed(() => notAnswering(props.nodes));
const shown = computed(() => state.value && state.value.target === target.value ? view(state.value, props.nodes) : null);
const last = computed(() => shown.value && shown.value.rows.filter(r => r.state !== 'done').length === 1);
const keep = s => { state.value = s; if (storage) save(storage, s); };
const start = () => { note.value = ''; keep(plan(props.nodes, target.value)); };
const go = () => { note.value = ''; keep(next(state.value)); };
const stop = () => { note.value = ''; keep(null); };
const update = async () => {
  busy.value = true;
  const id = shown.value.current.id;
  try {
    const got = await props.remote(id, target.value);
    note.value = (typeof got === 'string' ? got : got?.text) || '';
    if (got && got.accepted) asked.value = id;
  } catch (e) { note.value = e.message; } finally { busy.value = false; }
};
</script>
