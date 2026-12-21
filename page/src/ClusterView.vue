<template>
  <div class="nc-cluster">
    <p v-if="error" class="nc-note" role="status">Metrics are not updating: {{ error }}</p>

    <!-- Summary of the servers that are online -->
    <div class="nc-summary" aria-label="Cluster summary">
      <div class="nc-stat"><small>Servers online</small><strong>{{ sum.online }} of {{ sum.total }}</strong></div>
      <div class="nc-stat"><small>CPU threads</small><strong>{{ sum.threads || dash }}</strong></div>
      <div class="nc-stat"><small>Cluster CPU</small><strong>{{ pct(sum.cpu) }}</strong></div>
      <div class="nc-stat"><small>Memory</small><strong>{{ usage(sum.memUsed, sum.memTotal) }}</strong></div>
      <div class="nc-stat"><small>Pool space</small><strong>{{ usage(sum.poolUsed, sum.poolTotal) }}</strong><small v-if="sum.poolsPending" class="nc-pending">without {{ sum.poolsPending }} server{{ sum.poolsPending === 1 ? '' : 's' }} not read yet</small></div>
      <div class="nc-stat"><small>Network in / out</small><strong>{{ sum.net ? rate(sum.rx) + ' / ' + rate(sum.tx) : dash }}</strong></div>
    </div>

    <v-card class="mb-4">
      <v-card-title class="d-flex align-center flex-wrap nc-chart-title">
        <span>{{ METRICS[metric].label }} history · all servers</span>
        <v-spacer />
        <span class="nc-switch nc-metric" role="group" aria-label="Metric">
          <button v-for="(m, key) in METRICS" :key="key" type="button" :aria-pressed="metric === key" @click="metric = key">{{ m.label }}</button>
        </span>
        <span class="nc-switch nc-range" role="group" aria-label="Time range">
          <button v-for="key in offered" :key="key" type="button" :aria-pressed="shown === key" @click="$emit('range', key)">{{ RANGES[key].label }}</button>
        </span>
      </v-card-title>
      <v-card-text>
        <LineChart :series="chart" :seconds="RANGES[shown].seconds" :end="end" :max="METRICS[metric].max || 0" :gap="RANGES[shown].gap"
                   :format="METRICS[metric].format" :label="METRICS[metric].label + ' history for every server'"
                   :empty="RANGES[shown].empty" />
        <p v-if="missingText" class="nc-hint">{{ missingText }}</p>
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
          <span v-if="node.restricted" class="nc-note">Inventory is private. Review this link on {{ name(node) }} to share details.</span>
          <template v-else-if="node.legacy">
            <span class="nc-note">Update MOS NodeControl on this server for full metrics.</span>
          </template>
          <span class="nc-row"><span>CPU</span><span class="nc-spark"><LineChart spark :series="spark(node)" :seconds="3600" :end="end" :max="100" :height="26" /></span><b>{{ pct(f(node).cpu) }}</b></span>
          <span class="nc-row"><span>Memory</span><span class="nc-bar"><i :style="bar(f(node).memPct)"></i></span><b>{{ pct(f(node).memPct) }}</b></span>
          <span class="nc-row" :title="poolHint"><span>Pools</span><span class="nc-bar"><i :style="bar(f(node).poolPct)"></i></span><b v-if="f(node).poolsPending && f(node).poolPct == null" class="nc-pending">not read yet</b><b v-else>{{ pct(f(node).poolPct) }}</b></span>
          <span class="nc-facts">
            <span><small>Load 1 · 5 · 15 min</small>{{ load(f(node).load) }}</span>
            <span><small>CPU temperature</small>{{ temp(f(node).temp) }}</span>
            <span><small>Network in / out</small>{{ f(node).rx == null ? dash : rate(f(node).rx) + ' / ' + rate(f(node).tx) }}</span>
            <span><small>Uptime</small>{{ duration(f(node).uptime) }}</span>
            <span><small>MOS · plugin</small>{{ node.mosVersion || dash }} · {{ node.pluginVersion || dash }}</span>
            <span><small>Workloads</small>{{ node.restricted ? dash : (workloads[node.id] ?? dash) }}</span>
          </span>
        </button>
      </v-card>
    </div>
    <VersionsCard :nodes="nodes" />
    <StorageCard v-if="query" :query="query" />
    <RollingCard v-if="remote && nodes.length > 1" :nodes="nodes" :remote="remote" />
    <p v-if="nodes.length === 1 && ready" class="nc-hint mt-4">
      Only this server so far. To add your other MOS servers, choose
      <button type="button" class="nc-link" @click="$emit('manage')">Pair servers</button>.
    </p>
  </div>
</template>

<script setup>
import { computed, ref } from 'vue';
import LineChart from './LineChart.vue';
import VersionsCard from './VersionsCard.vue';
import StorageCard from './StorageCard.vue';
import RollingCard from './RollingCard.vue';
import { METRICS, RANGES, clock, column, dateTime, offeredRanges, shownRange, dash, duration, facts, load, name, pct, rate, state, summary, temp, usage, ago, POOL_HINT } from './metrics.js';

const poolHint = POOL_HINT;

const props = defineProps({
  nodes: { type: Array, default: () => [] },
  range: { type: String, default: '1h' },
  // node ID -> number of workloads, from the existing inventory
  workloads: { type: Object, default: () => ({}) },
  end: { type: Number, default: 0 },
  ready: { type: Boolean, default: true },
  error: { type: String, default: '' },
  // Asks the agent; with it the storage health card is shown (D-063).
  query: { type: Function, default: null },
  // remote(id, version): item 9's update action, for the rolling update (D-070).
  remote: { type: Function, default: null },
});
defineEmits(['open', 'range', 'manage']);

const metric = ref('cpu');
const offered = computed(() => offeredRanges(props.nodes));
const shown = computed(() => shownRange(props.range, props.nodes));
const sum = computed(() => summary(props.nodes));
const f = node => facts(node);
const chart = computed(() => props.nodes.filter(node => !node.legacy && !node.restricted).map(node => ({
  name: name(node), color: node.color, dashed: node.dashed, points: column(node, RANGES[shown.value].res, METRICS[metric.value].pick),
})));
const spark = node => [{ name: name(node), color: node.color, points: column(node, 'fine', 'cpu') }];
const bar = value => ({ width: Math.min(100, Math.max(0, value || 0)) + '%', background: value >= 90 ? 'rgb(var(--v-theme-error))' : value >= 75 ? 'rgb(var(--v-theme-warning))' : 'rgb(var(--v-theme-primary))' });
const chip = node => ({ online: 'Online', restricted: 'Health only', update: 'Update needed', offline: 'Offline · last seen ' + ago(node.lastSeen, props.end || undefined) })[state(node)];
// A server on the older version keeps its history in memory only, so it
// starts when that server's agent starts. Newer servers keep it on the pool.
const sinceText = computed(() => {
  const known = props.nodes.filter(node => node.historySince && node.reachable);
  const old = known.filter(node => !node.history.length).map(node => `${name(node)} since ${clock(node.historySince)}`);
  const kept = known.filter(node => node.history.length).map(node => `${name(node)} since ${dateTime(node.historySince)}`);
  return [old.length ? 'History is kept in memory and starts when MOS NodeControl starts: ' + old.join(', ') + '.' : '',
    kept.length ? 'History starts: ' + kept.join(', ') + '.' : ''].filter(Boolean).join(' ');
});
// A long range is drawn only from servers that keep it.
const missingText = computed(() => {
  const res = RANGES[shown.value].res;
  if (res === 'fine' || res === 'coarse') return '';
  const missing = props.nodes.filter(node => !node.history.includes(res)).map(name);
  return missing.length ? `No ${RANGES[shown.value].span} history from: ${missing.join(', ')} (update MOS NodeControl on that server).` : '';
});
</script>

<style scoped>
/* Phone first; the @container rules at the end widen it by the width this
   view gets inside MOS (see docs/CLUSTER-DASHBOARD.md, "Layout"). */
.nc-cluster { container-type: inline-size; }
.nc-summary { display: grid; grid-template-columns: repeat(auto-fill, minmax(min(8.5rem, 100%), 1fr)); gap: .6rem; margin-bottom: 1rem; }
.nc-stat { padding: .55rem .75rem; border-radius: 6px; border: 1px solid rgba(var(--v-theme-on-surface), .16); }
.nc-stat small, .nc-facts small { display: block; opacity: .7; font-size: .75rem; }
.nc-stat strong { font-size: 1.05rem; }
.nc-chart-title { gap: .4rem; }
.nc-switch { display: grid; grid-auto-flow: column; grid-auto-columns: minmax(0, 1fr); flex: 1 1 100%; margin: .2rem 0; border: 1px solid rgba(var(--v-theme-on-surface), .3); border-radius: 6px; overflow: hidden; font-size: .85rem; }
.nc-range { grid-auto-flow: row; grid-template-columns: repeat(2, minmax(0, 1fr)); }
.nc-switch button { padding: .25rem .5rem; min-height: 44px; min-width: 44px; line-height: 1.2; }
.nc-switch button[aria-pressed=true] { background: rgba(var(--v-theme-primary), .2); font-weight: 600; }
.nc-switch button:focus-visible, .nc-open:focus-visible, .nc-link:focus-visible { outline: 2px solid currentColor; outline-offset: -2px; }
.nc-grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(min(19rem, 100%), 1fr)); gap: 1rem; }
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
.nc-pending { font-style: italic; font-weight: 500; }
.nc-stat small.nc-pending { display: block; }
.nc-link { text-decoration: underline; }
.stale .nc-row, .stale .nc-facts { opacity: .5; }
@container (min-width: 30rem) {
  .nc-switch, .nc-range { display: inline-flex; flex: 0 0 auto; }
  .nc-switch button { padding: .25rem .7rem; }
}
@container (min-width: 48rem) { .nc-switch { margin-inline-start: .6rem; } }
</style>
