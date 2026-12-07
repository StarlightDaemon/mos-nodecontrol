<template>
  <!-- The card MOS shows on its own Dashboard. MOS draws the title; this is
       the body. It must never throw into the host page. -->
  <div class="nc-widget">
    <p v-if="problem" class="nc-quiet">{{ problem }}</p>
    <p v-else-if="!loaded" class="nc-quiet">Loading…</p>
    <p v-else-if="!ready" class="nc-quiet">Finish setup in MOS NodeControl.</p>
    <template v-else>
      <p class="nc-count"><strong>{{ online }} of {{ nodes.length }}</strong> server{{ nodes.length === 1 ? '' : 's' }} online</p>
      <div v-for="node in shown" :key="node.id" class="nc-line" :class="{ stale: !node.reachable }">
        <span class="nc-dot" :class="state(node)" :title="label(node)"></span>
        <span class="nc-name">{{ name(node) }}<small v-if="state(node) !== 'online'" class="nc-state"> {{ state(node) === 'offline' ? 'offline' : 'Online · update needed' }}</small></span>
        <span class="nc-meter nc-cpu" :title="'CPU ' + pct(facts(node).cpu)"><small>CPU</small><span class="nc-bar"><i :style="{ width: width(facts(node).cpu) }"></i></span><b>{{ pct(facts(node).cpu) }}</b></span>
        <span class="nc-meter" :title="'Memory ' + pct(facts(node).memPct)"><small>Mem</small><span class="nc-bar"><i :style="{ width: width(facts(node).memPct) }"></i></span><b>{{ pct(facts(node).memPct) }}</b></span>
      </div>
      <p v-if="nodes.length > shown.length" class="nc-quiet">+{{ nodes.length - shown.length }} more</p>
    </template>
    <a class="nc-openlink" href="/plugins/nodecontrol">Open MOS NodeControl</a>
  </div>
</template>

<script setup>
import { computed, onErrorCaptured, onMounted, onUnmounted, ref } from 'vue';
import { createPoller, createStore, facts, name, pct, query, state } from './metrics.js';

const MAX_ROWS = 8;
const nodes = ref([]);
const ready = ref(true);
const loaded = ref(false);
const problem = ref('');
const store = createStore();

const online = computed(() => nodes.value.filter(node => node.reachable).length);
const shown = computed(() => nodes.value.slice(0, MAX_ROWS));
const width = value => Math.min(100, Math.max(0, value || 0)) + '%';
const label = node => ({ online: 'Online', offline: 'Offline', update: 'Online · update MOS NodeControl on this server for full metrics' })[state(node)];

// One small request every 15 seconds while the Dashboard is visible.
const poller = createPoller(async () => {
  try {
    const answer = await query('metrics', 'cluster', '--current');
    nodes.value = store.apply(answer);
    ready.value = store.ready;
    problem.value = '';
  } catch (e) {
    problem.value = 'MOS NodeControl is not answering.';
    throw e; // the poller slows down after repeated failures
  } finally {
    loaded.value = true;
  }
}, { interval: 15000 });

onMounted(() => { try { poller.start(); } catch { problem.value = 'MOS NodeControl is not answering.'; } });
onUnmounted(() => poller.stop());
// A rendering fault stays inside this card.
onErrorCaptured(() => { problem.value = 'MOS NodeControl could not show this card.'; return false; });
</script>

<style scoped>
/* Phone first: on a narrow card each server takes two lines (name, then its
   two meters); from 26rem of the card's own width it is one line. Every
   figure is written out, so nothing depends on hovering. */
.nc-widget { container-type: inline-size; padding: .25rem 1rem 1rem; }
.nc-count { margin: 0 0 .5rem; }
.nc-quiet { margin: .25rem 0; opacity: .75; font-size: .9rem; }
.nc-line { display: grid; grid-template-columns: .8rem repeat(2, minmax(0, 1fr)); align-items: center; gap: .2rem .6rem; margin: .45rem 0; font-size: .9rem; }
.nc-line.stale { opacity: .55; }
.nc-name { grid-column: 2 / -1; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.nc-state { margin-inline-start: .35rem; opacity: .8; font-size: .75rem; }
.nc-dot { width: .65rem; height: .65rem; border-radius: 50%; background: rgb(var(--v-theme-success)); }
.nc-dot.offline { background: rgb(var(--v-theme-error)); }
.nc-dot.update { background: rgb(var(--v-theme-warning)); }
.nc-meter { display: flex; align-items: center; gap: .35rem; min-width: 0; }
.nc-cpu { grid-column: 2; }
.nc-meter small { opacity: .7; font-size: .7rem; }
.nc-meter b { flex: none; min-width: 2.6rem; text-align: end; font-size: .78rem; font-weight: 600; font-variant-numeric: tabular-nums; }
.nc-bar { flex: 1; min-width: 1.5rem; height: .5rem; border-radius: 999px; background: rgba(var(--v-theme-on-surface), .14); overflow: hidden; }
.nc-bar i { display: block; height: 100%; border-radius: 999px; background: rgb(var(--v-theme-primary)); }
.nc-openlink { display: inline-flex; align-items: center; min-height: 44px; margin-top: .3rem; color: rgb(var(--v-theme-primary)); }
@container (min-width: 26rem) {
  .nc-line { grid-template-columns: .8rem minmax(5rem, 1.2fr) 1fr 1fr; margin: .3rem 0; }
  .nc-name { grid-column: auto; }
  .nc-cpu { grid-column: auto; }
}
</style>
