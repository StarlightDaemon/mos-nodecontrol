<template>
  <div class="nc-alerts">
    <p v-if="error" class="nc-note" role="status">Notification settings could not be read: {{ error }}</p>
    <template v-else-if="form">
      <p v-if="view.problem" class="nc-note" role="status">{{ view.problem }}</p>
      <p class="nc-hint nc-first">Everything here is off until you turn it on. Notifications go to the MOS notification list of the server that sends them.</p>

      <label class="nc-check">
        <input type="checkbox" :checked="form.peers" @change="form.peers = $event.target.checked">
        <span>Tell me when a linked server stops answering or answers again</span>
      </label>
      <p class="nc-hint">While this is on, this server asks each linked server once a minute whether it is there. Three missed answers in a row count as offline, two answers in a row as back.</p>
      <label class="nc-field">Which server sends that notice
        <select :value="form.send" @change="form.send = $event.target.value">
          <option value="auto">Automatic (one server is chosen)</option>
          <option value="always">Always this server</option>
          <option value="never">Never this server</option>
        </select>
      </label>

      <fieldset class="nc-limits">
        <legend>This server</legend>
        <div v-for="limit in LIMITS" :key="limit.key" class="nc-limit">
          <label class="nc-check">
            <input type="checkbox" :checked="on[limit.key]" @change="on[limit.key] = $event.target.checked">
            <span>{{ limit.label }}</span>
          </label>
          <label class="nc-number" :aria-label="limit.label + ' limit'">
            <input type="number" inputmode="numeric" :min="limit.min" :max="limit.max" :disabled="!on[limit.key]" :value="values[limit.key]" @input="values[limit.key] = $event.target.value">
            <span>{{ limit.unit }}</span>
          </label>
        </div>
        <label class="nc-check">
          <input type="checkbox" :checked="form.pool_missing" @change="form.pool_missing = $event.target.checked">
          <span>The selected pool is not mounted</span>
        </label>
        <label class="nc-check">
          <input type="checkbox" :checked="form.tasks" @change="form.tasks = $event.target.checked">
          <span>Tell me when a task on this server finishes or fails</span>
        </label>
        <p class="nc-hint">Tasks include preparing, starting, stopping, restarting and moving a workload. The notice comes from the server that ran the task.</p>
      </fieldset>

      <fieldset class="nc-limits">
        <legend>Storage on this server</legend>
        <div class="nc-limit">
          <label class="nc-check">
            <input type="checkbox" :checked="form.parity" @change="form.parity = $event.target.checked">
            <span>{{ PARITY.label }}</span>
          </label>
          <label class="nc-number" :aria-label="PARITY.label + ' limit'">
            <input type="number" inputmode="numeric" :min="PARITY.min" :max="PARITY.max" :disabled="!form.parity" :value="form.parity_days" @input="form.parity_days = $event.target.value">
            <span>{{ PARITY.unit }}</span>
          </label>
        </div>
        <label class="nc-check">
          <input type="checkbox" :checked="form.forecast" @change="form.forecast = $event.target.checked">
          <span>A pool is expected to be full within 14 days</span>
        </label>
        <p class="nc-hint">MOS already sends its own notices about disk health and about a SnapRAID run that fails. These two add what MOS does not watch. The forecast draws a line through the pool’s use over the last two weeks, once it has a week of readings.</p>
      </fieldset>

      <fieldset class="nc-limits">
        <legend>Linked servers after a start</legend>
        <label class="nc-check">
          <input type="checkbox" :checked="form.grace" :disabled="!form.peers" @change="form.grace = $event.target.checked">
          <span>After this server starts, wait 10 minutes before calling a linked server offline</span>
        </label>
        <p class="nc-hint">For servers that start together, for example after a power cut: a linked server that has not answered since this server started is called offline only after 10 minutes without an answer. A server that was answering and then stops is still called offline after three missed answers.</p>
      </fieldset>

      <div class="nc-actions">
        <button type="button" class="nc-primary" :disabled="busy" @click="save">Save notification settings</button>
        <button type="button" :disabled="busy" @click="test">Send test notification</button>
      </div>
      <p v-if="message" role="status">{{ message }}</p>

      <p class="nc-state">{{ state }}</p>
      <ul v-if="view.active?.length" class="nc-active">
        <li v-for="item in view.active" :key="item.key + (item.subject || '')"><strong>{{ item.text }}</strong><small>since {{ when(item.since) }}</small></li>
      </ul>
    </template>
    <p v-else class="nc-hint">Loading…</p>
  </div>
</template>

<script setup>
import { computed, onMounted, reactive, ref } from 'vue';
import { LIMITS, PARITY, fromSettings, toSettings, watchState } from './alerts.js';

const props = defineProps({
  query: { type: Function, required: true },
  admin: { type: Function, required: true },
});
const view = ref({});
const form = ref(null);
const on = reactive({});
const values = reactive({});
const error = ref('');
const message = ref('');
const busy = ref(false);
const state = computed(() => watchState(view.value));
const when = time => { const d = new Date(time); return Number.isNaN(d.getTime()) ? time : d.toLocaleString(); };

const show = answer => {
  view.value = answer || {};
  const filled = fromSettings(view.value.settings);
  form.value = filled.form;
  Object.assign(on, filled.on);
  Object.assign(values, filled.values);
};
const load = async () => {
  try { show(await props.query('alerts')); error.value = ''; } catch (e) { error.value = e.message; }
};
const act = async (fn, done) => {
  if (busy.value) return;
  busy.value = true; message.value = '';
  try { await fn(); message.value = done; await load(); } catch (e) { message.value = e.message; } finally { busy.value = false; }
};
const save = () => act(async () => {
  await props.admin('alerts-save', { alerts: toSettings(form.value, on, values) });
}, 'Notification settings saved.');
const test = () => act(() => props.admin('alerts-test', {}), 'Test notification sent. Look in the MOS notification list of this server.');
onMounted(load);
</script>

<style scoped>
/* Laid out for a phone first: one column, every control at least 44 px
   high. From 34rem of available width a limit and its number share a row. */
.nc-alerts { container-type: inline-size; }
.nc-check { display: flex; align-items: center; gap: .6rem; min-height: 44px; cursor: pointer; }
.nc-check input { width: 1.3rem; height: 1.3rem; flex: none; }
.nc-field { display: flex; flex-direction: column; gap: .15rem; font-size: .8rem; margin: .4rem 0 .8rem; max-width: 26rem; }
.nc-field select, .nc-number input { min-height: 44px; padding: 0 .6rem; border: 1px solid rgba(var(--v-theme-on-surface), .3); border-radius: 6px; font-size: 1rem; background: transparent; color: inherit; }
.nc-limits { border: 0; border-top: 1px solid rgba(var(--v-theme-on-surface), .12); margin: .4rem 0 0; padding: .6rem 0 0; min-width: 0; }
.nc-limits legend { font-weight: 600; padding: 0 .4rem 0 0; }
.nc-limit { display: flex; flex-direction: column; margin-bottom: .3rem; }
.nc-number { display: flex; align-items: center; gap: .4rem; margin-left: 1.9rem; }
.nc-number input { width: 6rem; }
.nc-number input:disabled { opacity: .5; }
.nc-actions { display: flex; flex-wrap: wrap; gap: .6rem; margin: .8rem 0 .4rem; }
.nc-actions button { min-height: 44px; padding: 0 1rem; border: 1px solid rgba(var(--v-theme-on-surface), .3); border-radius: 6px; flex: 1 1 14rem; }
.nc-actions button:disabled { opacity: .5; }
.nc-primary { background: rgba(var(--v-theme-primary), .2); font-weight: 600; }
.nc-alerts :focus-visible { outline: 2px solid currentColor; outline-offset: 2px; }
.nc-state { margin: .6rem 0 0; }
.nc-active { list-style: none; margin: .4rem 0 0; padding: 0; }
.nc-active li { display: flex; flex-direction: column; padding: .5rem 0; border-top: 1px solid rgba(var(--v-theme-on-surface), .12); overflow-wrap: anywhere; }
.nc-active small { opacity: .75; }
.nc-note { display: block; margin: .2rem 0 .5rem; font-size: .85rem; color: rgb(var(--v-theme-warning)); }
.nc-hint { font-size: .82rem; opacity: .75; margin: 0 0 .5rem; }
@container (min-width: 34rem) {
  .nc-limit { flex-direction: row; align-items: center; justify-content: space-between; max-width: 34rem; }
  .nc-number { margin-left: 0; }
  .nc-actions button { flex: 0 1 auto; }
}
</style>
