<template>
  <!-- A small dependency-free line chart. `spark` draws the line alone. -->
  <div class="nc-chart" :class="{ spark }">
    <div class="nc-plot" :style="{ height: height + 'px' }" role="img" :aria-label="label"
         @mousemove="hover" @mouseleave="at = null" @touchstart.passive="hover" @touchmove.passive="hover">
      <svg :viewBox="`0 0 ${W} ${H}`" preserveAspectRatio="none" aria-hidden="true">
        <template v-if="!spark">
          <line v-for="g in grid" :key="g.y" class="grid" x1="0" :x2="W" :y1="g.y" :y2="g.y" />
        </template>
        <path v-for="line in lines" :key="line.name" :d="line.d" fill="none" :stroke="line.color"
              :stroke-dasharray="line.dashed ? '6 4' : null" stroke-width="2" vector-effect="non-scaling-stroke"
              stroke-linejoin="round" stroke-linecap="round" />
        <line v-if="cursor" class="cursor" :x1="cursor.x" :x2="cursor.x" y1="0" :y2="H" vector-effect="non-scaling-stroke" />
      </svg>
      <template v-if="!spark">
        <span v-for="g in grid" :key="'l' + g.y" class="y-label" :style="{ top: (100 * g.y / H) + '%' }">{{ g.text }}</span>
        <div v-if="cursor" class="tip" :class="{ left: cursor.x > W / 2 }" :style="{ left: (100 * cursor.x / W) + '%' }">
          <strong>{{ cursor.time }}</strong>
          <div v-for="row in cursor.rows" :key="row.name"><span class="dot" :style="{ background: row.color }"></span>{{ row.name }} · {{ row.text }}</div>
        </div>
        <p v-if="!lines.length" class="empty">{{ empty }}</p>
      </template>
    </div>
    <template v-if="!spark">
      <div class="x-axis"><span v-for="(tick, i) in ticks" :key="i">{{ tick }}</span></div>
      <ul v-if="legend" class="legend">
        <li v-for="line in series" :key="line.name"><span class="dot" :style="{ background: line.color }"></span>{{ line.name }}<small v-if="!line.points.length"> · no data</small></li>
      </ul>
    </template>
  </div>
</template>

<script setup>
import { computed, ref } from 'vue';

const props = defineProps({
  // [{ name, color, dashed, points: [{ t: unix seconds, v }] }]
  series: { type: Array, default: () => [] },
  // The time window: `seconds` wide, ending at `end` (unix seconds).
  seconds: { type: Number, default: 3600 },
  end: { type: Number, default: 0 },
  // A fixed top of the scale (100 for percent); otherwise it follows the data.
  max: { type: Number, default: 0 },
  // Points further apart than this many seconds are not joined.
  gap: { type: Number, default: 35 },
  format: { type: Function, default: v => String(Math.round(v)) },
  height: { type: Number, default: 180 },
  spark: { type: Boolean, default: false },
  legend: { type: Boolean, default: true },
  label: { type: String, default: 'History chart' },
  empty: { type: String, default: 'No history yet.' },
});

const W = 600;
const H = 200;
const at = ref(null); // hovered position, 0..1

const end = computed(() => props.end || Math.max(0, ...props.series.flatMap(s => s.points.length ? [s.points.at(-1).t] : [])));
const start = computed(() => end.value - props.seconds);
const top = computed(() => {
  if (props.max) return props.max;
  let peak = 0;
  for (const s of props.series) for (const p of s.points) if (p.t >= start.value && p.v > peak) peak = p.v;
  if (peak <= 0) return 1;
  // Round up to 1, 2 or 5 times a power of ten, so the labels are plain.
  const power = 10 ** Math.floor(Math.log10(peak));
  return [1, 2, 5, 10].map(m => m * power).find(m => m >= peak);
});
const x = t => W * (t - start.value) / props.seconds;
const y = v => H - (H - 4) * Math.min(v, top.value) / top.value - 2;

const lines = computed(() => props.series.map(s => {
  let d = '';
  let last = null;
  for (const p of s.points) {
    if (p.t < start.value) continue;
    d += (last === null || p.t - last > props.gap ? 'M' : 'L') + x(p.t).toFixed(1) + ' ' + y(p.v).toFixed(1);
    last = p.t;
  }
  return { name: s.name, color: s.color, dashed: s.dashed, d };
}).filter(line => line.d));

const grid = computed(() => [1, 0.5, 0].map(part => ({ y: y(top.value * part), text: props.format(top.value * part) })));
// Over a few days clock times repeat, so long windows are labelled by date.
const long = computed(() => props.seconds > 2 * 86400);
const ticks = computed(() => {
  if (long.value) {
    const day = props.seconds > 14 * 86400
      ? { month: 'short', day: 'numeric' } : { month: 'short', day: 'numeric', hour: 'numeric' };
    return [0, 0.25, 0.5, 0.75, 1].map(part => new Date((start.value + part * props.seconds) * 1000).toLocaleString([], day));
  }
  const time = seconds => new Date(seconds * 1000).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
  return [0, 0.25, 0.5, 0.75, 1].map(part => time(start.value + part * props.seconds));
});

const hover = event => {
  const box = event.currentTarget?.getBoundingClientRect?.();
  const point = event.touches?.[0] || event;
  if (!box?.width) return;
  at.value = Math.min(1, Math.max(0, (point.clientX - box.left) / box.width));
};
// The values nearest the hovered time, one row per server, named.
const cursor = computed(() => {
  if (at.value === null || props.spark) return null;
  const t = start.value + at.value * props.seconds;
  const rows = [];
  let shown = null;
  for (const s of props.series) {
    let best = null;
    for (const p of s.points) if (best === null || Math.abs(p.t - t) < Math.abs(best.t - t)) best = p;
    if (best && Math.abs(best.t - t) <= Math.max(props.gap, props.seconds / 60)) {
      rows.push({ name: s.name, color: s.color, text: props.format(best.v) });
      shown ??= best.t;
    }
  }
  if (!rows.length) return null;
  return { x: x(shown), time: long.value ? new Date(shown * 1000).toLocaleString() : new Date(shown * 1000).toLocaleTimeString(), rows };
});
defineExpose({ hover, cursor });
</script>

<style scoped>
.nc-plot { position: relative; margin-inline-start: 3.4rem; }
.spark .nc-plot { margin: 0; }
svg { display: block; width: 100%; height: 100%; overflow: visible; }
.grid { stroke: rgba(var(--v-theme-on-surface), .16); stroke-width: 1; vector-effect: non-scaling-stroke; }
.cursor { stroke: rgba(var(--v-theme-on-surface), .55); stroke-width: 1; }
.y-label { position: absolute; right: 100%; transform: translateY(-50%); padding-inline-end: .4rem; font-size: .72rem; white-space: nowrap; opacity: .75; }
.x-axis { display: flex; justify-content: space-between; gap: .25rem; text-align: center; margin-inline-start: 3.4rem; font-size: .72rem; opacity: .75; }
.legend { display: flex; flex-wrap: wrap; gap: .25rem 1rem; list-style: none; padding: 0; margin: .5rem 0 0; font-size: .85rem; }
.dot { display: inline-block; width: .7rem; height: .7rem; border-radius: 50%; margin-inline-end: .35rem; }
.tip { position: absolute; top: 0; z-index: 2; margin-inline-start: .5rem; padding: .35rem .55rem; border-radius: 4px; font-size: .8rem; white-space: nowrap; pointer-events: none;
  background: rgb(var(--v-theme-surface)); color: rgb(var(--v-theme-on-surface)); border: 1px solid rgba(var(--v-theme-on-surface), .25); }
.tip.left { transform: translateX(-100%); margin-inline-start: -.5rem; }
.empty { position: absolute; inset: 0; display: flex; align-items: center; justify-content: center; margin: 0; opacity: .7; }
</style>
