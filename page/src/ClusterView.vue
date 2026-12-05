<template>
  <div class="nc-cluster">
    <p v-if="error" class="nc-note" role="status">Metrics are not updating: {{ error }}</p>

    <!-- Summary of the servers that are online -->
    <div class="nc-summary" aria-label="Cluster summary">
      <div class="nc-stat"><small>Servers online</small><strong>{{ sum.online }} of {{ sum.total }}</strong></div>
      <div class="nc-stat"><small>CPU threads</small><strong>{{ sum.threads || dash }}</strong></div>
      <div class="nc-stat"><small>Cluster CPU</small><strong>{{ pct(sum.cpu) }}</strong></div>
      <div class="nc-stat"><small>Memory</small><strong>{{ usage(sum.memUsed, sum.memTotal) }}</strong></div>
      <div class="nc-stat"><small>Pool space</small><strong>{{ usage(sum.poolUsed, sum.poolTotal) }}</strong></div>
      <div class="nc-stat"><small>Network in / out</small><strong>{{ sum.net ? rate(sum.rx) + ' / ' + rate(sum.tx) : dash }}</strong></div>
    </div>

    <v-card class="mb-4">
      <v-card-title class="d-flex align-center flex-wrap">
        <span>{{ METRICS[metric].label }} history · all servers</span>
        <v-spacer />
        <span class="nc-switch" role="group" aria-label="Metric">
          <button v-for="(m, key) in METRICS" :key="key" type="button" :aria-pressed="metric === key" @click="metric = key">{{ m.label }}</button>
        </span>
        <span class="nc-switch" role="group" aria-label="Time range">
          <button v-for="(r, key) in RANGES" :key="key" type="button" :aria-pressed="range === key" @click="$emit('range', key)">{{ r.label }}</button>
        </span>
      </v-card-title>
      <v-card-text>
        <LineChart :series="chart" :seconds="RANGES[range].seconds" :end="end" :max="METRICS[metric].max || 0" :gap="range === '24h' ? 150 : 35"
                   :format="METRICS[metric].format" :label="METRICS[metric].label + ' history for every server'"
                   :empty="range === '24h' ? 'The 24-hour history fills in one point a minute.' : 'History appears within a few seconds.'" />
        <p class="nc-hint">{{ sinceText }}</p>
      </v-card-text>
    </v-card>

    <div class="nc-grid">
      <v-card v-for="node in nodes" :key="node.id" class="nc-node" :class="{ stale: !node.reachable }">
        <button type="button" class="nc-open" :aria-label="'Open ' + name(node)" @click="$emit('open', node.id)">
          <span class="nc-head">
            <span class="dot" :style="{ background: node.color }"></span>
            <strong>{{ name(node) }}</strong>
            <small v-if="node.local">this server</small>
            <span class="nc-chip" :class="state(node)">{{ chip(node) }}</span>
          </span>
          <template v-if="node.legacy">
            <span class="nc-note">Update MOS NodeControl on this server for full metrics.</span>
          </template>
          <span class="nc-row"><span>CPU</span><span class="nc-spark"><LineChart spark :series="spark(node)" :seconds="3600" :end="end" :max="100" :height="26" /></span><b>{{ pct(f(node).cpu) }}</b></span>
          <span class="nc-row"><span>Memory</span><span class="nc-bar"><i :style="bar(f(node).memPct)"></i></span><b>{{ pct(f(node).memPct) }}</b></span>
          <span class="nc-row"><span>Pools</span><span class="nc-bar"><i :style="bar(f(node).poolPct)"></i></span><b>{{ pct(f(node).poolPct) }}</b></span>
          <span class="nc-facts">
            <span><small>Load 1 · 5 · 15 min</small>{{ load(f(node).load) }}</span>
            <span><small>CPU temperature</small>{{ temp(f(node).temp) }}</span>
            <span><small>Network in / out</small>{{ f(node).rx == null ? dash : rate(f(node).rx) + ' / ' + rate(f(node).tx) }}</span>
            <span><small>Uptime</small>{{ duration(f(node).uptime) }}</span>
            <span><small>MOS · plugin</small>{{ node.mosVersion || dash }} · {{ node.pluginVersion || dash }}</span>
            <span><small>Workloads</small>{{ workloads[node.id] ?? dash }}</span>
          </span>
        </button>
      </v-card>
    </div>
    <p v-if="nodes.length === 1 && ready" class="nc-hint mt-4">
      Only this server so far. To add your other MOS servers, open
      <button type="button" class="nc-link" @click="$emit('manage')">Manage</button> and choose Pair all.
    </p>
  </div>
</template>

<script setup>
import { computed, ref } from 'vue';
import LineChart from './LineChart.vue';
import { METRICS, RANGES, clock, column, dash, duration, facts, load, name, pct, rate, state, summary, temp, usage, ago } from './metrics.js';

const props = defineProps({
  nodes: { type: Array, default: () => [] },
  range: { type: String, default: '1h' },
  // node ID -> number of workloads, from the existing inventory
  workloads: { type: Object, default: () => ({}) },
  end: { type: Number, default: 0 },
  ready: { type: Boolean, default: true },
  error: { type: String, default: '' },
});
defineEmits(['open', 'range', 'manage']);

const metric = ref('cpu');
const sum = computed(() => summary(props.nodes));
const f = node => facts(node);
const chart = computed(() => props.nodes.filter(node => !node.legacy).map(node => ({
  name: name(node), color: node.color, dashed: node.dashed, points: column(node, RANGES[props.range].res, METRICS[metric.value].pick),
})));
const spark = node => [{ name: name(node), color: node.color, points: column(node, 'fine', 'cpu') }];
const bar = value => ({ width: Math.min(100, Math.max(0, value || 0)) + '%', background: value >= 90 ? 'rgb(var(--v-theme-error))' : value >= 75 ? 'rgb(var(--v-theme-warning))' : 'rgb(var(--v-theme-primary))' });
const chip = node => ({ online: 'Online', update: 'Update needed', offline: 'Offline · last seen ' + ago(node.lastSeen, props.end || undefined) })[state(node)];
// History lives in the agent's memory, so it starts when the agent last started.
const sinceText = computed(() => {
  const started = props.nodes.filter(node => node.historySince && node.reachable).map(node => `${name(node)} since ${clock(node.historySince)}`);
  return started.length ? 'History is kept in memory and starts when MOS NodeControl starts: ' + started.join(', ') + '.' : '';
});
</script>

<style scoped>
.nc-summary { display: flex; flex-wrap: wrap; gap: .75rem; margin-bottom: 1rem; }
.nc-stat { flex: 1 1 9rem; padding: .6rem .8rem; border-radius: 6px; border: 1px solid rgba(var(--v-theme-on-surface), .16); }
.nc-stat small, .nc-facts small { display: block; opacity: .7; font-size: .75rem; }
.nc-stat strong { font-size: 1.05rem; }
.nc-switch { display: inline-flex; margin: .2rem 0 .2rem .6rem; border: 1px solid rgba(var(--v-theme-on-surface), .3); border-radius: 6px; overflow: hidden; font-size: .85rem; }
.nc-switch button { padding: .25rem .7rem; }
.nc-switch button[aria-pressed=true] { background: rgba(var(--v-theme-primary), .2); font-weight: 600; }
.nc-switch button:focus-visible, .nc-open:focus-visible, .nc-link:focus-visible { outline: 2px solid currentColor; outline-offset: -2px; }
.nc-grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(19rem, 1fr)); gap: 1rem; }
.nc-open { display: block; width: 100%; padding: .9rem 1rem; text-align: start; }
.nc-head { display: flex; align-items: center; flex-wrap: wrap; gap: .4rem; margin-bottom: .6rem; }
.nc-head small { opacity: .7; }
.dot { display: inline-block; width: .75rem; height: .75rem; border-radius: 50%; }
.nc-chip { margin-inline-start: auto; padding: .05rem .5rem; border-radius: 999px; font-size: .75rem; border: 1px solid currentColor; }
.nc-chip.online { color: rgb(var(--v-theme-success)); }
.nc-chip.update { color: rgb(var(--v-theme-warning)); }
.nc-chip.offline { color: rgb(var(--v-theme-error)); }
.nc-row { display: grid; grid-template-columns: 4.5rem 1fr 3.6rem; align-items: center; gap: .5rem; margin: .3rem 0; font-size: .9rem; }
.nc-row b { text-align: end; font-weight: 600; }
.nc-bar { display: block; height: .55rem; border-radius: 999px; background: rgba(var(--v-theme-on-surface), .14); overflow: hidden; }
.nc-bar i { display: block; height: 100%; border-radius: 999px; }
.nc-spark { display: block; }
.nc-facts { display: grid; grid-template-columns: 1fr 1fr; gap: .45rem .8rem; margin-top: .7rem; font-size: .88rem; }
.nc-facts span { display: block; overflow-wrap: anywhere; }
.nc-note { display: block; margin: .2rem 0 .5rem; font-size: .85rem; color: rgb(var(--v-theme-warning)); }
.nc-hint { font-size: .82rem; opacity: .75; margin: .5rem 0 0; }
.nc-link { text-decoration: underline; }
.stale .nc-row, .stale .nc-facts { opacity: .5; }
@media (max-width: 640px) { .nc-grid { grid-template-columns: 1fr; } .nc-switch { margin-inline-start: 0; } }
</style>
