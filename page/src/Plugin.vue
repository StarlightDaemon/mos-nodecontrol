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
const loading = ref(false);
const lastUpdated = ref(dash);
let timer = null;

// The page never talks to the agent directly. It asks MOS to run
// `nodecontrol-ctl status`, which reads the agent's local Unix socket.
const fetchStatus = async () => {
  const res = await fetch('/api/v1/mos/plugins/query', {
    method: 'POST',
    headers: {
      Authorization: 'Bearer ' + localStorage.getItem('authToken'),
      'Content-Type': 'application/json',
    },
    body: JSON.stringify({
      command: 'nodecontrol-ctl',
      args: ['status'],
      timeout: 10,
      parse_json: false,
    }),
  });
  if (!res.ok) throw new Error('HTTP ' + res.status);
  const data = await res.json();
  if (!data.success) throw new Error(String(data.output || 'command failed'));
  return JSON.parse(String(data.output).trim());
};

const refresh = async () => {
  loading.value = true;
  try {
    report.value = await fetchStatus();
  } catch (e) {
    report.value = { status: 'unreachable', error: e.message };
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
