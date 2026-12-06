<template>
  <div class="nc-versions">
    <v-card class="mt-4">
      <v-card-title>Versions</v-card-title>
      <v-card-text>
        <p v-if="warn.plugins" class="nc-note" role="status">{{ warn.plugins }}</p>
        <p v-for="line in warn.unsupported" :key="line" class="nc-note" role="status">{{ line }}</p>
        <p v-if="warn.mos" class="nc-hint nc-first">{{ warn.mos }}</p>

        <!-- One markup: a real table from 34rem, stacked label: value blocks below -->
        <table class="nc-table" role="table" aria-label="Versions on every server">
          <thead role="rowgroup">
            <tr role="row">
              <th role="columnheader" scope="col">Server</th>
              <th role="columnheader" scope="col">MOS version</th>
              <th role="columnheader" scope="col">MOS NodeControl version</th>
              <th role="columnheader" scope="col">Supports its MOS version</th>
            </tr>
          </thead>
          <tbody role="rowgroup">
            <tr v-for="row in table" :key="row.id" role="row" :class="{ stale: !row.reachable }">
              <td role="cell" data-label="Server">
                <strong>{{ row.name }}</strong>
                <small v-if="row.local"> this server</small>
                <small v-if="!row.reachable"> not answering</small>
              </td>
              <td role="cell" data-label="MOS version">{{ row.mos || dash }}</td>
              <td role="cell" data-label="MOS NodeControl version">{{ row.plugin || dash }}</td>
              <td role="cell" data-label="Supports its MOS version" :class="'is-' + row.support">{{ SUPPORT_TEXT[row.support] }}</td>
            </tr>
          </tbody>
        </table>

        <p class="nc-hint">Before updating MOS on these servers, check that MOS NodeControl supports the new version.</p>
        <p v-for="line in lines" :key="line" class="nc-hint nc-tight">{{ line }}</p>
      </v-card-text>
    </v-card>
  </div>
</template>

<script setup>
import { computed } from 'vue';
import { SUPPORT_TEXT, rows, supportedLines, warnings } from './versions.js';

const props = defineProps({ nodes: { type: Array, default: () => [] } });
const dash = '—';
const table = computed(() => rows(props.nodes));
const warn = computed(() => warnings(props.nodes));
const lines = computed(() => supportedLines(props.nodes));
</script>

<style scoped>
/* Phone first: each server is a stacked block of "label: value" lines, so
   nothing scrolls sideways at 320 px. From 34rem of the section's own width
   it becomes a real table. */
.nc-versions { container-type: inline-size; }
.nc-table, .nc-table tbody, .nc-table tr, .nc-table td { display: block; }
.nc-table { width: 100%; border-collapse: collapse; margin-top: .5rem; }
.nc-table thead { position: absolute; width: 1px; height: 1px; overflow: hidden; clip-path: inset(50%); white-space: nowrap; }
.nc-table th { display: block; width: 1px; height: 1px; padding: 0; overflow: hidden; clip-path: inset(50%); white-space: nowrap; }
.nc-table tr { padding: .5rem 0; border-top: 1px solid rgba(var(--v-theme-on-surface), .12); }
.nc-table td { padding: .15rem 0; overflow-wrap: anywhere; }
.nc-table td::before { content: attr(data-label) ': '; opacity: .7; font-size: .8rem; }
.nc-table td:first-child::before { content: none; }
.nc-table small { opacity: .75; }
.stale td { opacity: .6; }
.is-no { color: rgb(var(--v-theme-warning)); font-weight: 600; }
.nc-note { display: block; margin: .2rem 0 .5rem; font-size: .85rem; color: rgb(var(--v-theme-warning)); }
.nc-hint { font-size: .82rem; opacity: .75; margin: .5rem 0 0; }
.nc-first { margin-top: 0; }
.nc-tight { margin-top: .15rem; }
@container (min-width: 34rem) {
  .nc-table { display: table; }
  .nc-table thead { display: table-header-group; position: static; width: auto; height: auto; overflow: visible; clip-path: none; }
  .nc-table tbody { display: table-row-group; }
  .nc-table tr { display: table-row; padding: 0; }
  .nc-table th, .nc-table td { display: table-cell; padding: .45rem .6rem .45rem 0; text-align: start; vertical-align: top; border-top: 1px solid rgba(var(--v-theme-on-surface), .12); }
  .nc-table th { width: auto; height: auto; overflow: visible; clip-path: none; white-space: normal; font-size: .8rem; font-weight: 600; opacity: .8; border-top: 0; }
  .nc-table td::before { content: none; }
}
</style>
