<template>
  <details class="nc-lxc-storage">
    <summary>Storage for LXC moves on {{ server }}</summary>
    <p>Check which mounted pool holds this server’s LXC containers. You can use that pool for LXC moves even if the other server uses a different pool name.</p>
    <p>Approval records the local filesystem and folder for future checks. Existing data, MOS settings, plugin storage and Compose moves stay in place.</p>
    <div class="nc-storage-actions">
      <v-btn size="small" :disabled="busy" @click="refresh">{{ view ? 'Refresh storage' : 'Check LXC storage' }}</v-btn>
      <v-btn v-if="view" size="small" variant="text" :disabled="busy" @click="clear">Clear results</v-btn>
    </div>
    <div data-nc-private="true">
      <p v-if="problem" role="alert">{{ problem }}</p>
      <template v-if="view">
        <dl>
          <dt>Plugin storage</dt><dd>{{ view.plugin }}</dd>
          <dt>Current pool for LXC moves</dt><dd>{{ view.current }}</dd>
          <template v-if="view.candidate">
            <dt>Pool used by LXC</dt><dd>{{ view.candidate }}</dd>
            <template v-if="!view.blocked">
              <dt>Available on this pool</dt><dd>{{ bytes(view.available_bytes) }}</dd>
            </template>
          </template>
        </dl>
        <p v-if="view.blocked" role="alert">{{ view.blocked }}</p>
        <p v-else-if="view.existing_policy" role="status">Existing LXC profiles use plugin storage. Keep this pool mounted. These profiles retain their original storage checks.</p>
        <p v-else-if="view.verified" role="status">The approved pool and LXC folder match. Check the other server’s storage before planning a move.</p>
        <template v-else-if="valid">
          <p>Transfer files and retained source data will use <strong>{{ view.candidate }}</strong>. Keep the pool mounted on {{ server }}. Replacing the filesystem or LXC folder will block moves.</p>
          <p>Review valid until <time :datetime="view.review.review_until">{{ new Date(view.review.review_until).toLocaleTimeString() }}</time>.</p>
          <label><input type="checkbox" :disabled="busy" :checked="confirmed" @change="confirmed = $event.target.checked" />
            I approve {{ view.candidate }} for LXC moves on {{ server }}.
          </label>
          <v-btn size="small" :disabled="busy || !confirmed" @click="approve">Approve LXC storage</v-btn>
        </template>
        <p v-else role="alert">Storage approval is unavailable. Refresh storage before trying again.</p>
      </template>
    </div>
  </details>
</template>

<script setup>
import { computed, ref } from 'vue';
import { bytes } from './metrics.js';

const props = defineProps({ server: String, admin: Function, run: Function, busy: Boolean });
const view = ref(null);
const confirmed = ref(false);
const problem = ref('');
const valid = computed(() => {
  const v = view.value;
  return Boolean(v?.candidate && v.review?.review_id && Number.isFinite(Date.parse(v.review.review_until))
    && !v.verified && !v.existing_policy && !v.blocked);
});
function clear() {
  view.value = null;
  confirmed.value = false;
  problem.value = '';
}
async function read() {
  const next = await props.admin('lxc-pool-check');
  if (!next?.current || !next.plugin) throw new Error();
  view.value = next;
}
const refresh = () => props.run(async () => {
  clear();
  try { await read(); } catch {
    problem.value = 'Could not check LXC storage. Check the MOS administrator session and agent version.';
  }
}, 'storage');
const approve = () => props.run(async () => {
  if (!confirmed.value || !valid.value) return;
  const storage = { name: view.value.candidate, review_id: view.value.review.review_id, confirm: true };
  clear();
  try {
    if (await props.admin('lxc-pool-approve', { storage }) !== true) throw new Error();
    await read();
    if (!view.value?.verified || view.value.current !== storage.name) throw new Error();
  } catch {
    clear();
    problem.value = 'Could not confirm the storage choice. Check the current pool and review it again.';
  }
}, 'storage');
</script>

<style scoped>
.nc-lxc-storage { margin: 1rem 0; padding: .85rem; border: 1px solid rgba(var(--v-theme-on-surface), .25); border-radius: .5rem; overflow-wrap: anywhere; }
summary { cursor: pointer; font-weight: 600; }
p, label, .nc-storage-actions { margin: .7rem 0; }
label, .nc-storage-actions { display: flex; align-items: baseline; gap: .6rem; }
.nc-storage-actions { flex-wrap: wrap; }
input { flex-shrink: 0; }
dl { display: grid; grid-template-columns: minmax(0, 1fr) minmax(0, 1fr); max-width: 36rem; gap: .35rem 1rem; }
dd { margin: 0; font-weight: 600; }
</style>
