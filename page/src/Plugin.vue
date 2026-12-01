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
    <v-card v-if="report.node_id" class="mt-4">
      <v-card-title>Node controls</v-card-title>
      <v-card-text>
        <label>Node <select :value="selected" @change="selectNode($event.target.value)">
          <option value="local">This node</option>
          <option v-for="row in peers.filter(p => p.reachable)" :key="row.peer.node_id" :value="row.peer.node_id">{{ row.peer.node_id }}</option>
        </select></label>
        <p v-if="controlError" role="alert">{{ controlError }}</p>
        <template v-if="controls">
          <p>{{ controls.maintenance ? 'Maintenance mode' : 'Accepting workloads' }} · {{ controls.unlocked ? 'MOS write access unlocked' : 'Read-only discovery' }}</p>
          <template v-if="controls.unlocked">
            <v-btn v-if="!publicKey" @click="enableBrowser">Authorize this browser</v-btn>
            <details v-else><summary>Browser authorization</summary><p>Run at this node’s administrator console. Approval lasts one hour.</p>
              <code>nodecontrold approve-browser {{ publicKey }}</code>
            </details>
            <template v-if="publicKey">
              <v-btn @click="submit({ operation: controls.maintenance ? 'maintenance-off' : 'maintenance-on' })">{{ controls.maintenance ? 'Leave maintenance' : 'Enter maintenance' }}</v-btn>
              <div v-for="item in actionItems" :key="item.kind + item.name" class="mt-3">
                <strong>{{ item.kind }} · {{ item.name }}</strong>
                <v-btn v-for="verb in ['start','stop','restart']" :key="verb" size="small" variant="text"
                       :disabled="busy || (controls.maintenance && verb !== 'stop')" @click="submit({ operation: verb, kind: item.kind, name: item.name })">{{ verb }}</v-btn>
              </div>
              <div v-if="destinations.length && controls.profiles.length" class="mt-4">
                <label>Move to <select :value="destination" @change="destination = $event.target.value"><option disabled value="">Select destination</option>
                  <option v-for="node in destinations" :key="node" :value="node">{{ node }}</option></select></label>
                <div v-for="item in controls.profiles.filter(p => p.owner)" :key="item.id">
                  <v-btn :disabled="!destination || busy" variant="text" @click="submit({operation:'preview', workload:item.id, destination}, item.name)">Check placement</v-btn>
                  <v-btn :disabled="!destination || busy" @click="submit({operation:'move', workload:item.id, destination}, item.name)">Move {{ item.name }}</v-btn>
                </div>
                <v-btn :disabled="!destination || busy" @click="submit({operation:'evacuate', destination})">Evacuate eligible workloads</v-btn>
              </div>
            </template>
          </template>
        </template>
        <p v-if="message" role="status">{{ message }}</p>
      </v-card-text>
    </v-card>
    <v-card v-if="showTasks" class="mt-4">
      <v-card-title>{{ $t('plugin_nodecontrol.tasks') }}</v-card-title>
      <v-card-text>
        <p v-if="taskError">{{ taskError }}</p>
        <p v-else-if="!tasks.length">{{ $t('plugin_nodecontrol.empty_tasks') }}</p>
        <v-table v-else density="compact">
          <thead><tr><th>{{ $t('plugin_nodecontrol.operation') }}</th><th>{{ $t('plugin_nodecontrol.status') }}</th><th>{{ $t('plugin_nodecontrol.progress') }}</th><th>{{ $t('plugin_nodecontrol.last_updated') }}</th></tr></thead>
          <tbody><tr v-for="job in tasks" :key="job.id"><td><v-btn variant="text" @click="inspectTask(job.id)">{{ job.operation }}</v-btn></td><td>{{ job.state }}</td><td>{{ job.progress }}%</td><td>{{ new Date(job.updated_at).toLocaleString() }}</td></tr></tbody>
        </v-table>
        <div v-if="detail">
          <strong>{{ detail.operation }} · {{ detail.actor }}</strong>
          <ul><li v-for="(event,i) in detail.events" :key="i">{{ event.time }} · {{ event.detail }}</li></ul>
          <v-btn v-if="detail.state === 'queued' && publicKey" @click="submit({operation:'cancel',name:detail.id})">Cancel queued task</v-btn>
        </div>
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
const showTasks = computed(() => report.value.resources && (selected.value !== 'local' || report.value.pool?.name));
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
const query = async (...args) => {
  const res = await fetch('/api/v1/mos/plugins/query', {
    method: 'POST',
    headers: {
      Authorization: 'Bearer ' + localStorage.getItem('authToken'),
      'Content-Type': 'application/json',
    },
    body: JSON.stringify({
      command: 'nodecontrol-ctl',
      args,
      timeout: 10,
      parse_json: false,
    }),
  });
  if (!res.ok) throw new Error('HTTP ' + res.status);
  const data = await res.json();
  if (!data.success) throw new Error(String(data.output || 'command failed'));
  return JSON.parse(String(data.output).trim());
};

const selected = ref('local');
const controls = ref(null);
const controlError = ref('');
const message = ref('');
const publicKey = ref('');
const busy = ref(false);
const destination = ref('');
const detail = ref(null);
let signingKey;
const currentID = computed(() => selected.value === 'local' ? report.value.node_id : selected.value);
const destinations = computed(() => [report.value.node_id, ...peers.value.filter(p => p.reachable).map(p => p.peer.node_id)].filter(id => id && id !== currentID.value));
const actionItems = computed(() => {
  const inventory = inventories.value.find(row => row.live && row.id === currentID.value);
  const rows = new Map();
  for (const item of inventory?.data.items || []) {
    rows.set(item.kind + '/' + item.name, item);
  }
  return Array.from(rows.values());
});
const encode = buffer => btoa(String.fromCharCode(...new Uint8Array(buffer))).replaceAll('+','-').replaceAll('/','_').replace(/=+$/, '');
const enableBrowser = async () => {
  try {
    if (!globalThis.crypto?.subtle) throw new Error('Open the MOS WebUI over HTTPS to authorize this browser, or use the node console.');
    const pair = await crypto.subtle.generateKey({name:'ECDSA',namedCurve:'P-256'},false,['sign','verify']);
    signingKey = pair.privateKey;
    publicKey.value = encode(await crypto.subtle.exportKey('raw',pair.publicKey));
    message.value = 'Approve the displayed public key at the console of the node serving this page.';
  } catch (e) { message.value = e.message; }
};
const readControls = async () => {
  const node = selected.value;
  try {
    const result = await query('control',node,'status');
    if (selected.value !== node) return;
    controls.value = result; controlError.value = '';
    if (!destinations.value.includes(destination.value)) destination.value = '';
  } catch(e) {
    if (selected.value === node) { controls.value = null; controlError.value = e.message; }
  }
  try {
    const list = await query('control',node,'history');
    if (selected.value === node) { tasks.value = list; taskError.value = ''; }
    if (selected.value === node && detail.value) await inspectTask(detail.value.id);
  } catch(e) {
    if (selected.value === node) { tasks.value = []; taskError.value = e.message; }
  }
};
const selectNode = node => {
  selected.value = node;
  detail.value = null;
  controls.value = null;
  tasks.value = [];
  message.value = '';
  readControls();
};
const inspectTask = async id => {
  const node = selected.value;
  try { const result = await query('control',node,'detail',id); if (selected.value === node) detail.value = result; }
  catch(e) { detail.value = null; taskError.value = e.message; }
};
const submit = async (fields, label = '') => {
  if (busy.value || !globalThis.confirm([`Confirm ${fields.operation}`,label || fields.name, 'on ' + currentID.value, fields.destination && 'to ' + fields.destination].filter(Boolean).join(' '))) return;
  busy.value = true;
  const node = selected.value;
  try {
    const payload = new TextEncoder().encode(JSON.stringify({...fields,node:currentID.value,request_id:crypto.randomUUID()}));
    const signature = await crypto.subtle.sign({name:'ECDSA',hash:'SHA-256'},signingKey,payload);
    const job = await query('signed',encode(payload),encode(signature));
    message.value = job.id ? 'Task accepted · ' + job.id : 'Task updated';
    await readControls();
    if (job.id && node === selected.value) await inspectTask(job.id);
  } catch(e) { message.value = e.message; }
  finally { busy.value = false; }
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
      const [peerRead, localRead] = await Promise.allSettled([
        query('peers'), query('workloads'),
      ]);
      peers.value = peerRead.status === 'fulfilled' ? peerRead.value : [];
      peersError.value = peerRead.status === 'rejected' ? peerRead.reason.message : '';
      localWorkloads.value = localRead.status === 'fulfilled' ? localRead.value : { status: 'unknown', items: [] };
      await readControls();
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
