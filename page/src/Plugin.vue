<template>
  <div class="pa-4">
    <div class="mb-6">
      <h2 class="text-h5 font-weight-bold mb-2">{{ $t('plugin_nodecontrol.title') }}</h2>
      <p class="text-body-2 text-medium-emphasis">{{ $t('plugin_nodecontrol.description') }}</p>
    </div>

    <v-card elevation="2">
      <v-card-title class="d-flex align-center flex-wrap">
        <span>{{ $t('plugin_nodecontrol.this_node') }}</span>
        <v-chip class="ml-3" :color="statusColor" size="small" label>{{ statusText }}</v-chip>
        <v-spacer />
        <v-btn size="small" variant="text" :loading="loading" @click="refresh">
          <v-icon start>mdi-refresh</v-icon>
          {{ $t('plugin_nodecontrol.refresh') }}
        </v-btn>
      </v-card-title>

      <v-card-text>
        <v-alert v-if="report.error" type="warning" variant="tonal" class="mb-4">
          {{ report.error }}
        </v-alert>

        <v-table density="compact">
          <tbody>
            <tr>
              <td>{{ $t('plugin_nodecontrol.node_id') }}</td>
              <td><code>{{ report.node_id || dash }}</code></td>
            </tr>
            <tr>
              <td>{{ $t('plugin_nodecontrol.fingerprint') }}</td>
              <td><code class="text-caption">{{ report.public_key_fingerprint || dash }}</code></td>
            </tr>
            <tr>
              <td>{{ $t('plugin_nodecontrol.plugin_version') }}</td>
              <td>{{ report.plugin_version || dash }}</td>
            </tr>
            <tr>
              <td>{{ $t('plugin_nodecontrol.uptime') }}</td>
              <td>{{ uptimeText }}</td>
            </tr>
            <tr>
              <td>{{ $t('plugin_nodecontrol.mos_version') }}</td>
              <td>{{ mosText }}</td>
            </tr>
            <tr v-if="report.resources">
              <td>{{ $t('plugin_nodecontrol.cpu') }}</td>
              <td>{{ report.resources.logical_cpus }} · {{ $t('plugin_nodecontrol.load') }} {{ report.resources.load_1m ?? dash }}</td>
            </tr>
            <tr v-if="report.resources">
              <td>{{ $t('plugin_nodecontrol.memory_available') }}</td>
              <td>{{ capacity(report.resources.memory_available_bytes, report.resources.memory_total_bytes) }}</td>
            </tr>
            <tr v-if="report.pool?.space">
              <td>{{ $t('plugin_nodecontrol.pool_available') }}</td>
              <td>{{ capacity(report.pool.space.available_bytes, report.pool.space.total_bytes) }}</td>
            </tr>
            <tr>
              <td>{{ $t('plugin_nodecontrol.pool') }}</td>
              <td>{{ poolText }}</td>
            </tr>
          </tbody>
        </v-table>

        <div v-if="warnings.length" class="mt-4">
          <div class="text-subtitle-2 mb-1">{{ $t('plugin_nodecontrol.warnings') }}</div>
          <ul class="text-body-2">
            <li v-for="w in warnings" :key="w">{{ w }}</li>
          </ul>
        </div>

        <div class="text-caption text-medium-emphasis mt-4">
          {{ $t('plugin_nodecontrol.last_updated') }}: {{ lastUpdated }}
        </div>
      </v-card-text>
    </v-card>

    <v-card v-if="peers.length || peersError" class="mt-4">
      <v-card-title>{{ $t('plugin_nodecontrol.paired_nodes') }}</v-card-title>
      <v-card-text>
        <v-alert v-if="peersError" type="warning">{{ peersError }}</v-alert>
        <v-table v-if="peers.length" density="compact">
          <thead><tr>
            <th>{{ $t('plugin_nodecontrol.node_id') }}</th>
            <th>{{ $t('plugin_nodecontrol.status') }}</th>
            <th>{{ $t('plugin_nodecontrol.mos_version') }}</th>
            <th>{{ $t('plugin_nodecontrol.cpu') }}</th>
            <th>{{ $t('plugin_nodecontrol.memory_available') }}</th>
            <th>{{ $t('plugin_nodecontrol.pool_available') }}</th>
            <th>{{ $t('plugin_nodecontrol.last_seen') }}</th>
          </tr></thead>
          <tbody><tr v-for="row in peers" :key="row.peer.fingerprint">
            <td><code>{{ row.peer.node_id }}</code></td>
            <td>{{ row.reachable ? $t('plugin_nodecontrol.status_' + row.node.status) : $t('plugin_nodecontrol.offline') }}</td>
            <td>{{ row.node?.mos_version || dash }}</td>
            <td>{{ row.node?.resources?.logical_cpus ?? dash }}</td>
            <td>{{ capacity(row.node?.resources?.memory_available_bytes, row.node?.resources?.memory_total_bytes) }}</td>
            <td>{{ capacity(row.node?.pool_space?.available_bytes, row.node?.pool_space?.total_bytes) }}</td>
            <td>{{ row.last_seen ? new Date(row.last_seen).toLocaleString() : dash }}</td>
          </tr></tbody>
        </v-table>
      </v-card-text>
    </v-card>
    <v-card v-if="inventories.length" class="mt-4">
      <v-card-title>{{ $t('plugin_nodecontrol.workloads') }}</v-card-title>
      <v-card-text>
        <div v-for="source in inventories" :key="source.id" class="mb-3">
          <strong>{{ source.id }}</strong>
          <span v-if="!source.live"> · {{ $t('plugin_nodecontrol.offline') }}</span>
          <p v-if="source.data.status !== 'ok'">{{ $t('plugin_nodecontrol.inventory_' + source.data.status) }} {{ source.data.unavailable?.join(', ') }}</p>
          <p v-else-if="!source.data.items.length">{{ $t('plugin_nodecontrol.empty_workloads') }}</p>
          <v-table v-if="source.data.items.length" density="compact">
            <thead><tr><th>{{ $t('plugin_nodecontrol.kind') }}</th><th>{{ $t('plugin_nodecontrol.name') }}</th><th>{{ $t('plugin_nodecontrol.status') }}</th><th>Compose</th></tr></thead>
            <tbody><tr v-for="item in source.data.items" :key="item.kind + '/' + item.name">
              <td>{{ item.kind }}</td><td>{{ item.name }}</td><td>{{ item.state }}</td><td>{{ item.compose || dash }}</td>
            </tr></tbody>
          </v-table>
        </div>
      </v-card-text>
    </v-card>
    <v-card v-if="showTasks" class="mt-4">
      <v-card-title>{{ $t('plugin_nodecontrol.tasks') }}</v-card-title>
      <v-card-text>
        <p v-if="taskError">{{ taskError }}</p>
        <p v-else-if="!tasks.length">{{ $t('plugin_nodecontrol.empty_tasks') }}</p>
        <v-table v-else density="compact">
          <thead><tr><th>{{ $t('plugin_nodecontrol.operation') }}</th><th>{{ $t('plugin_nodecontrol.status') }}</th><th>{{ $t('plugin_nodecontrol.progress') }}</th><th>{{ $t('plugin_nodecontrol.last_updated') }}</th></tr></thead>
          <tbody><tr v-for="job in tasks" :key="job.id"><td>{{ job.operation }}</td><td>{{ job.state }}</td><td>{{ job.progress }}%</td><td>{{ new Date(job.updated_at).toLocaleString() }}</td></tr></tbody>
        </v-table>
      </v-card-text>
    </v-card>
  </div>
</template>

<script setup>
import { computed, getCurrentInstance, onBeforeUnmount, onMounted, ref } from 'vue';

const POLL_INTERVAL = 10000;
const dash = '—';

const instance = getCurrentInstance();
const t = (key, params = {}) => {
  const translate = instance?.proxy?.$t;
  return typeof translate === 'function' ? translate(key, params) : key;
};

const report = ref({});
const peers = ref([]);
const peersError = ref('');
const localWorkloads = ref(null);
const tasks = ref([]);
const taskError = ref('');
const showTasks = computed(() => report.value.resources && report.value.pool?.name);
const inventories = computed(() => {
  const nodes = peers.value.filter(row => row.node?.workloads).map(row => ({
    id: row.peer.node_id, live: row.reachable, data: row.node.workloads,
  }));
  if (localWorkloads.value) nodes.unshift({ id: report.value.node_id || dash, live: true, data: localWorkloads.value });
  return nodes;
});
const loading = ref(false);
const lastUpdated = ref(dash);
let timer = null;

// The page never talks to the agent directly. It asks MOS to run
// `nodecontrol-ctl status`, which reads the agent's local Unix socket.
const query = async (command) => {
  const res = await fetch('/api/v1/mos/plugins/query', {
    method: 'POST',
    headers: {
      Authorization: 'Bearer ' + localStorage.getItem('authToken'),
      'Content-Type': 'application/json',
    },
    body: JSON.stringify({
      command: 'nodecontrol-ctl',
      args: [command],
      timeout: 10,
      parse_json: false,
    }),
  });
  if (!res.ok) throw new Error('HTTP ' + res.status);
  const data = await res.json();
  if (!data.success) throw new Error(String(data.output || 'command failed'));
  return JSON.parse(String(data.output).trim());
};

const capacity = (available, total) => {
  if (![available, total].every(Number.isFinite)) return dash;
  const gib = (value) => (value / (1024 ** 3)).toLocaleString(undefined, { maximumFractionDigits: 2 });
  return t('plugin_nodecontrol.capacity', { available: gib(available), total: gib(total) });
};

const refresh = async () => {
  if (loading.value) return;
  loading.value = true;
  try {
    report.value = await query('status');
    if (report.value.resources) {
      const [peerRead, localRead, taskRead] = await Promise.allSettled([
        query('peers'), query('workloads'), showTasks.value ? query('tasks') : Promise.resolve([]),
      ]);
      peers.value = peerRead.status === 'fulfilled' ? peerRead.value : [];
      peersError.value = peerRead.status === 'rejected' ? peerRead.reason.message : '';
      localWorkloads.value = localRead.status === 'fulfilled' ? localRead.value : { status: 'unknown', items: [] };
      tasks.value = taskRead.status === 'fulfilled' ? taskRead.value : [];
      taskError.value = taskRead.status === 'rejected' ? taskRead.reason.message : '';
    } else {
      peers.value = [];
      localWorkloads.value = null;
      peersError.value = '';
    }
  } catch (e) {
    report.value = { status: 'unreachable', error: e.message };
    localWorkloads.value = null;
    peers.value = [];
    peersError.value = '';
  } finally {
    loading.value = false;
    lastUpdated.value = new Date().toLocaleTimeString();
  }
};

onMounted(() => {
  refresh();
  timer = setInterval(refresh, POLL_INTERVAL);
});
onBeforeUnmount(() => clearInterval(timer));

const statusKey = computed(() => report.value.status || 'unreachable');
const statusText = computed(() => t('plugin_nodecontrol.status_' + statusKey.value));
const statusColor = computed(
  () => ({ ok: 'success', starting: 'info', degraded: 'warning' })[statusKey.value] || 'error',
);

const uptimeText = computed(() => {
  const s = report.value.uptime_seconds;
  if (typeof s !== 'number') return dash;
  const d = Math.floor(s / 86400);
  const h = Math.floor((s % 86400) / 3600);
  const m = Math.floor((s % 3600) / 60);
  return (d ? d + 'd ' : '') + (d || h ? h + 'h ' : '') + m + 'm ' + (s % 60) + 's';
});

const mosText = computed(() => {
  const r = report.value;
  if (!r.mos_version) return r.status ? t('plugin_nodecontrol.mos_unknown') : dash;
  return r.mos_compatible === false
    ? r.mos_version + ' (' + t('plugin_nodecontrol.mos_unsupported') + ')'
    : r.mos_version;
});

const poolText = computed(() => {
  const p = report.value.pool;
  if (!p) return dash;
  const state = t('plugin_nodecontrol.pool_' + (p.state === 'unconfigured' ? 'unconfigured' : p.state));
  return p.name ? p.name + ': ' + state : state;
});

const warnings = computed(() => report.value.warnings || []);
</script>
