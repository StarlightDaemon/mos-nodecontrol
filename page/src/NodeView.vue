<template>
  <div class="nc-nodeview">
    <div class="nc-picker" role="group" aria-label="Server">
      <button v-for="n in nodes" :key="n.id" type="button" :aria-pressed="n.id === node?.id" @click="$emit('select', n.id)">
        <span class="dot" :style="{ background: n.color }"></span>{{ name(n) }}<small v-if="n.local"> · this server</small><small v-if="!n.reachable"> · offline</small>
      </button>
      <span class="nc-switch nc-range" role="group" aria-label="Time range">
        <button v-for="key in offered" :key="key" type="button" :aria-pressed="shown === key" @click="$emit('range', key)">{{ RANGES[key].label }}</button>
      </span>
    </div>
    <p v-if="error" class="nc-note" role="status">Metrics are not updating: {{ error }}</p>
    <p v-if="!node" class="nc-hint">No server selected.</p>
    <template v-else>
      <p v-if="!node.reachable" class="nc-note" role="status">{{ name(node) }} is not answering. Showing what it last reported · last seen {{ dateTime(node.lastSeen) }}.</p>
      <p v-if="node.restricted" class="nc-note" role="status">Health summary only. To share details, review inventory access under Manage → Linked servers on {{ name(node) }}.</p>
      <p v-else-if="node.legacy" class="nc-note" role="status">Update MOS NodeControl on this server for full metrics. It runs {{ node.pluginVersion || 'an older version' }}, which reports only the figures below.</p>

      <div class="nc-cards" :class="{ stale: !node.reachable }">
        <v-card>
          <v-card-title>System</v-card-title>
          <v-card-text>
            <dl>
              <dt>Host name</dt><dd>{{ name(node) }}</dd>
              <dt>MOS version</dt><dd>{{ node.mosVersion || dash }}</dd>
              <dt>Kernel</dt><dd>{{ node.static?.kernel || dash }}</dd>
              <dt>Architecture</dt><dd>{{ node.static?.arch || dash }}</dd>
              <dt>Uptime</dt><dd>{{ duration(f.uptime) }}</dd>
              <dt>Started</dt><dd>{{ dateTime(node.static?.boot_time) }}</dd>
              <dt>Plugin version</dt><dd>{{ node.pluginVersion || dash }}</dd>
              <dt>Server ID</dt><dd :title="node.id">{{ node.id === 'local' ? dash : node.id.slice(0, 8) }}</dd>
              <dt>Last seen</dt><dd>{{ node.reachable ? 'now' : dateTime(node.lastSeen) }}</dd>
            </dl>
          </v-card-text>
        </v-card>

        <v-card>
          <v-card-title>Processor</v-card-title>
          <v-card-text>
            <dl>
              <dt>Model</dt><dd>{{ node.static?.cpu_model || dash }}</dd>
              <dt>Cores / threads</dt><dd>{{ node.static?.cores || dash }} / {{ f.threads || dash }}<template v-if="node.static?.sockets > 1"> · {{ node.static.sockets }} sockets</template></dd>
              <dt>Busy</dt><dd>{{ pct(f.cpu) }}</dd>
              <template v-if="f.steal != null"><dt title="Time this virtual machine waited for its host. It is part of Busy.">Taken by the host (steal)</dt><dd>{{ pct(f.steal) }}</dd></template>
              <dt>Temperature</dt><dd>{{ temp(f.temp) }}</dd>
            </dl>
            <p v-if="f.steal != null" class="nc-hint nc-first">Steal is time this virtual machine waited for its host. It is part of Busy.</p>
            <div v-if="node.current?.per_core?.length" class="nc-cores" aria-label="Busy per thread">
              <span v-for="(busy, i) in node.current.per_core" :key="i" class="nc-core" :title="'Thread ' + i + ': ' + pct(busy)">
                <i :style="{ height: Math.min(100, busy) + '%' }"></i>
              </span>
            </div>
            <p v-if="node.current?.per_core?.length" class="nc-hint">One bar per thread. Busiest {{ pct(Math.max(...node.current.per_core)) }}, least busy {{ pct(Math.min(...node.current.per_core)) }}.</p>
          </v-card-text>
        </v-card>

        <v-card class="wide">
          <v-card-title>Load history</v-card-title>
          <v-card-text>
            <LineChart :series="[line('CPU busy', node.color, 'cpu'), ...(RANGES[shown].peak ? [line(RANGES[shown].peak, '#7F7F7F', 'cpu_max', true)] : [])]"
                       v-bind="win" :max="100" :format="pct" label="CPU busy history" :empty="longEmpty" />
            <LineChart class="mt-4" :series="[line('Load 1 min', PALETTE[0], 'load1'), line('Load 5 min', PALETTE[1], 'load5'), line('Load 15 min', PALETTE[2], 'load15')]"
                       v-bind="win" :format="v => v.toFixed(2)" :height="120" label="Load average history" />
            <p v-if="missingText" class="nc-hint">{{ missingText }}</p>
            <p class="nc-hint">Load now: {{ load(f.load) }}. {{ sinceText }}</p>
          </v-card-text>
        </v-card>

        <v-card>
          <v-card-title>Memory</v-card-title>
          <v-card-text>
            <dl>
              <dt>Used</dt><dd>{{ usage(f.memUsed, f.memTotal) }} · {{ pct(f.memPct) }}</dd>
              <dt>Cache and buffers</dt><dd>{{ bytes(f.memCached) }}</dd>
              <dt>Available</dt><dd>{{ f.memTotal == null ? dash : bytes(f.memTotal - f.memUsed) }}</dd>
              <dt>Swap</dt><dd>{{ f.swapTotal ? usage(f.swapUsed, f.swapTotal) : f.swapTotal === 0 ? 'none' : dash }}</dd>
            </dl>
            <LineChart :series="[line('Used', node.color, 'mem_used'), line('Cache and buffers', '#7F7F7F', 'mem_cached', true), line('Swap used', PALETTE[5], 'swap_used')]"
                       v-bind="win" :max="memTop" :format="mib" :height="130" label="Memory history" />
          </v-card-text>
        </v-card>

        <v-card>
          <v-card-title>Network</v-card-title>
          <v-card-text>
            <dl>
              <dt>Primary interface in / out</dt><dd>{{ f.rx == null ? dash : rate(f.rx) + ' / ' + rate(f.tx) }}</dd>
              <dt>All physical ports in / out</dt><dd>{{ f.rxAll == null ? dash : rate(f.rxAll) + ' / ' + rate(f.txAll) }}</dd>
            </dl>
            <LineChart :series="[line('In', PALETTE[0], 'rx'), line('Out', PALETTE[1], 'tx')]" v-bind="win" :format="rate" :height="130" label="Network history of the primary interface" />
            <p class="nc-hint">The primary interface is the one other MOS servers use to reach this server.</p>
          </v-card-text>
        </v-card>

        <v-card>
          <v-card-title>Disks</v-card-title>
          <v-card-text>
            <p v-if="!node.static?.disks?.length" class="nc-hint">{{ node.legacy ? 'Not reported by this version.' : 'No disks reported.' }}</p>
            <v-table v-else density="compact" class="nc-stack">
              <thead><tr><th>Disk</th><th>Type</th><th>Size</th><th>Model</th></tr></thead>
              <tbody><tr v-for="disk in node.static.disks" :key="disk.name">
                <td data-label="Disk">{{ disk.name }}</td><td data-label="Type">{{ kinds[disk.kind] || dash }}</td><td data-label="Size">{{ size(disk.size_bytes) }}</td><td data-label="Model">{{ disk.model || dash }}</td>
              </tr></tbody>
            </v-table>
          </v-card-text>
        </v-card>

        <v-card>
          <v-card-title>Pools</v-card-title>
          <v-card-text>
            <p v-if="f.poolsPending" class="nc-hint nc-pending">{{ f.pools.length ? 'Not every pool is read yet' : 'Pools not read yet' }}: MOS NodeControl on this server started a moment ago. It looks again every 10 seconds.</p>
            <p v-else-if="!f.pools.length" class="nc-hint">No pools reported.</p>
            <div v-for="pool in f.pools" :key="pool.name" class="nc-pool">
              <span><strong>{{ pool.name }}</strong> · {{ usage(poolFacts(pool).used, pool.total_bytes) }} · {{ pct(poolFacts(pool).pct) }} used<template v-if="poolFacts(pool).reserved"> · {{ bytes(poolFacts(pool).reserved) }} reserved</template></span>
              <span class="nc-bar"><i :style="{ width: poolPct(pool) + '%' }" :class="{ high: poolPct(pool) >= 90 }"></i></span>
            </div>
            <p v-if="f.pools.length" class="nc-hint">{{ poolHint }}</p>
          </v-card-text>
        </v-card>

        <v-card class="wide">
          <v-card-title>Workloads</v-card-title>
          <v-card-text>
            <p v-if="!inventory" class="nc-hint">No workload list for this server yet.</p>
            <p v-else-if="inventory.status !== 'ok' && !inventory.items?.length" class="nc-hint">The workload list is not available. Open Manage → This server on that server and choose Connect MOS session.</p>
            <p v-else-if="!inventory.items.length" class="nc-hint">No workloads reported.</p>
            <v-table v-else density="compact" class="nc-stack">
              <thead><tr><th>Type</th><th>Name</th><th>State</th><th>CPU</th><th>Memory</th></tr></thead>
              <tbody><tr v-for="item in inventory.items" :key="item.kind + '/' + item.name"><td data-label="Type">{{ kindWord(item.kind) }}</td><td data-label="Name">{{ item.name }}</td><td data-label="State">{{ item.state }}</td>
                <td data-label="CPU">{{ coresText(usageFor(node.workloadUsage, item)?.cpu_cores) }}</td><td data-label="Memory">{{ usageFor(node.workloadUsage, item)?.memory_bytes != null ? bytes(usageFor(node.workloadUsage, item).memory_bytes) : dash }}</td></tr></tbody>
            </v-table>
            <p class="nc-hint">To start, stop or move a workload, open <button type="button" class="nc-link" @click="$emit('manage', node.id)">Workloads in Manage</button>.</p>
          </v-card-text>
        </v-card>
      </div>
    </template>
  </div>
</template>

<script setup>
import { computed } from 'vue';
import LineChart from './LineChart.vue';
import { kindWord } from './moveplan.js';
import { coresText, usageFor } from './workloadusage.js';
import { PALETTE, RANGES, bytes, offeredRanges, shownRange, clock, column, dash, dateTime, duration, facts, load, name, pct, poolFacts, rate, temp, usage, POOL_HINT } from './metrics.js';

const poolHint = POOL_HINT;

const props = defineProps({
  nodes: { type: Array, default: () => [] },
  selected: { type: String, default: '' },
  range: { type: String, default: '1h' },
  // node ID -> { status, items } from the existing inventory
  inventories: { type: Object, default: () => ({}) },
  end: { type: Number, default: 0 },
  error: { type: String, default: '' },
});
defineEmits(['select', 'range', 'manage']);

const node = computed(() => props.nodes.find(n => n.id === props.selected) || props.nodes[0] || null);
const f = computed(() => node.value ? facts(node.value) : { pools: [] });
const inventory = computed(() => props.inventories[node.value?.id]);
const offered = computed(() => offeredRanges(props.nodes));
const shown = computed(() => shownRange(props.range, props.nodes));
const res = computed(() => RANGES[shown.value].res);
const isLong = computed(() => res.value !== 'fine' && res.value !== 'coarse');
const longEmpty = computed(() => isLong.value ? RANGES[shown.value].empty : undefined);
const missingText = computed(() => isLong.value && node.value && !node.value.history.includes(res.value)
  ? `No ${RANGES[shown.value].span} history from this server (update MOS NodeControl on it).` : '');
const win = computed(() => ({ seconds: RANGES[shown.value].seconds, end: props.end, gap: RANGES[shown.value].gap, legend: true }));
const line = (label, color, col, dashed = false) => ({ name: label, color, dashed, points: column(node.value, res.value, col) });
const memTop = computed(() => (f.value.memTotal || 0) / 2 ** 20);
const mib = v => bytes(v * 2 ** 20);
const kinds = { hdd: 'Hard disk', ssd: 'SSD', nvme: 'NVMe' };
// Disks are sold in decimal units; show them that way, as on the label.
const size = v => !v ? dash : v >= 1e12 ? (v / 1e12).toLocaleString(undefined, { maximumFractionDigits: 1 }) + ' TB' : Math.round(v / 1e9) + ' GB';
const poolPct = pool => poolFacts(pool).pct ?? 0;
// A server on the older version keeps history in memory only; a newer one keeps it on the pool.
const sinceText = computed(() => {
  const since = node.value?.historySince;
  if (!since) return '';
  return node.value.history.length ? `History on this server starts ${dateTime(since)}.`
    : `History is kept in memory: since ${clock(since)}, when MOS NodeControl last started on this server.`;
});
</script>

<style scoped>
/* Phone first: one column of cards, "name above value" facts in a narrow
   card, and the @container rules widen it by the width this view gets
   inside MOS (see docs/CLUSTER-DASHBOARD.md, "Layout"). */
.nc-nodeview { container-type: inline-size; }
.nc-picker { display: flex; flex-wrap: wrap; align-items: center; gap: .5rem; margin-bottom: 1rem; }
.nc-picker > button { min-height: 44px; padding: .3rem .9rem; border-radius: 999px; border: 1px solid rgba(var(--v-theme-on-surface), .3); }
.nc-picker > button[aria-pressed=true] { background: rgba(var(--v-theme-primary), .2); font-weight: 600; }
.nc-picker small { opacity: .7; }
.nc-switch { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); flex: 1 1 100%; border: 1px solid rgba(var(--v-theme-on-surface), .3); border-radius: 6px; overflow: hidden; font-size: .85rem; }
.nc-switch button { padding: .25rem .5rem; min-height: 44px; min-width: 44px; line-height: 1.2; }
.nc-switch button[aria-pressed=true] { background: rgba(var(--v-theme-primary), .2); font-weight: 600; }
button:focus-visible { outline: 2px solid currentColor; outline-offset: -2px; }
.dot { display: inline-block; width: .7rem; height: .7rem; border-radius: 50%; margin-inline-end: .4rem; }
.nc-cards { display: grid; grid-template-columns: minmax(0, 1fr); gap: 1rem; }
.nc-cards > * { container-type: inline-size; }
.nc-cards .wide { grid-column: 1 / -1; }
.nc-cards.stale { opacity: .6; }
dl { display: grid; grid-template-columns: minmax(0, 1fr); gap: 0 1rem; margin: 0 0 .8rem; }
dt { opacity: .7; font-size: .8rem; margin-top: .35rem; }
dd { margin: 0; overflow-wrap: anywhere; }
.nc-cores { display: flex; flex-wrap: wrap; gap: 3px; align-items: flex-end; }
.nc-core { position: relative; width: 10px; height: 44px; border-radius: 2px; background: rgba(var(--v-theme-on-surface), .14); overflow: hidden; }
.nc-core i { position: absolute; left: 0; right: 0; bottom: 0; background: rgb(var(--v-theme-primary)); }
.nc-pool { margin-bottom: .7rem; }
.nc-bar { display: block; height: .55rem; margin-top: .25rem; border-radius: 999px; background: rgba(var(--v-theme-on-surface), .14); overflow: hidden; }
.nc-bar i { display: block; height: 100%; border-radius: 999px; background: rgb(var(--v-theme-primary)); }
.nc-bar i.high { background: rgb(var(--v-theme-error)); }
.nc-note { margin: 0 0 .8rem; color: rgb(var(--v-theme-warning)); }
.nc-hint { font-size: .82rem; opacity: .75; margin: .5rem 0 0; }
.nc-pending { font-style: italic; }
.nc-first { margin: 0 0 .6rem; }
.nc-link { text-decoration: underline; min-height: 44px; }
@container (min-width: 20rem) {
  dl { grid-template-columns: minmax(7rem, auto) minmax(0, 1fr); gap: .25rem 1rem; }
  dt { font-size: inherit; margin-top: 0; }
}
@container (min-width: 30rem) {
  .nc-switch { display: inline-flex; flex: 0 0 auto; margin-inline-start: auto; }
  .nc-switch button { padding: .25rem .7rem; }
}
@container (min-width: 44rem) { .nc-cards { grid-template-columns: repeat(2, minmax(0, 1fr)); } }
@media (prefers-reduced-motion: reduce) { .nc-nodeview :deep(*) { transition: none !important; animation: none !important; } }
</style>
<style scoped src="./stack.css"></style>
