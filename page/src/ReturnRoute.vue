<template>
  <details v-if="former.length" class="nc-return-route">
    <summary>Review a direct return to {{ label(local) }}</summary>
    <p>Use this when a workload moved from here to a second server, then on to a third. Both servers must confirm the same handoff. All three need current agents, active links and permission to control workloads.</p>
    <div data-nc-private="true">
      <label>Workload previously moved away
        <select :disabled="busy" :value="workload" @change="choose($event.target.value)">
          <option value="" disabled>Choose a workload</option>
          <option v-for="p in former" :key="p.id" :value="p.id">{{ p.name }} ({{ p.kind }})</option>
        </select>
      </label>
      <template v-if="profile">
        <p>Last sent from here to <strong>{{ label(profile.destination) }}</strong>.</p>
        <label v-if="others.length">Current owner
          <select :value="owner" :disabled="busy" @change="selectOwner($event.target.value)">
            <option value="" disabled>Choose a linked server</option>
            <option v-for="id in others" :key="id" :value="id">{{ label(id) }}</option>
          </select>
        </label>
        <p v-else>There are no additional linked servers to approve. You can plan a return from an existing move peer.</p>
        <div class="nc-return-buttons">
          <v-btn v-if="others.length" size="small" :disabled="busy || !owner" @click="check">Check return route</v-btn>
          <v-btn size="small" variant="text" :disabled="busy" @click="choose('')">Clear results</v-btn>
        </div>
        <p v-if="problem" role="alert">{{ problem }}</p>
        <p v-if="notice" role="status">{{ notice }}</p>
        <template v-if="view?.review">
          <p><strong>{{ view.name }}</strong> moved from {{ label(local) }} to {{ label(view.via) }} and then to {{ label(owner) }}. Both signed records agree on ownership at step {{ view.epoch }}.</p>
          <p>Check the fingerprint of {{ label(owner) }} on that server.</p>
          <code>{{ view.fingerprint }}</code>
          <p>Confirm by {{ clock(view.review.review_until) }}. This allows one preparation within five minutes. Preparation saves this server pair for future moves and recovery. The workload stays on {{ label(owner) }} until you approve a move.</p>
          <label><input type="checkbox" :disabled="busy" :checked="confirmed" @change="confirmed = $event.target.checked" />
            I verified {{ label(owner) }} and approve returning {{ view.name }} to {{ label(local) }}.
          </label>
          <v-btn size="small" :disabled="busy || !confirmed" @click="approve">Allow direct return</v-btn>
        </template>
        <template v-if="view?.pending">
          <p role="status">Permission for {{ view.name }} from {{ label(view.owner) }} lasts until {{ clock(view.pending.review_until) }}. Plan the move again from that server to {{ label(local) }}. You can cancel before preparation.</p>
          <v-btn size="small" :disabled="busy" @click="cancel">Cancel unused permission</v-btn>
        </template>
      </template>
    </div>
  </details>
</template>

<script setup>
import { computed, ref, watch } from 'vue';

const props = defineProps({ local: String, profiles: Array, peers: Array, label: Function, run: Function, admin: Function, busy: Boolean });
const former = computed(() => props.profiles.filter(p => !p.owner && p.destination && ['transferred','cleaned'].includes(p.phase)
  && ['lxc','compose'].includes(p.kind) && p.peers?.includes(p.destination)));
const workload = ref('');
const owner = ref('');
const view = ref(null);
const confirmed = ref(false);
const problem = ref('');
const notice = ref('');
const profile = computed(() => former.value.find(p => p.id === workload.value));
const others = computed(() => props.peers.map(row => row.peer.node_id).filter(id =>
  profile.value && id && id !== props.local && !profile.value.peers.includes(id)));
const clock = when => new Date(when).toLocaleTimeString();
const valid = review => review?.review_id && Number.isFinite(Date.parse(review.review_until));
function reset() {
  view.value = null;
  problem.value = '';
  notice.value = '';
  confirmed.value = false;
}
function selectOwner(id) { reset(); owner.value = id; }
function choose(id) { workload.value = id; selectOwner(''); }
watch(() => JSON.stringify([profile.value?.destination, profile.value?.transaction, profile.value?.phase, profile.value?.peers]), () => {
  if (workload.value && !profile.value) choose('');
  else if (view.value) selectOwner('');
});
watch(others, ids => { if (owner.value && !ids.includes(owner.value)) selectOwner(''); });

async function request(action, extra = {}) {
  if (!profile.value || !others.value.includes(owner.value)) return;
  const { id, name, kind, destination } = profile.value;
  const source = owner.value;
  reset();
  try {
    const reply = await props.admin(action, { return: { workload: id, owner: source, ...extra } });
    if (id !== workload.value || source !== owner.value || destination !== profile.value?.destination) return;
    if (action === 'return-cancel' && reply === true) {
      notice.value = 'Unused return permission cancelled.';
      return;
    }
    if (reply?.workload !== id || reply.name !== name || reply.kind !== kind || !others.value.includes(reply.owner)) throw new Error();
    if (valid(reply.pending) && !reply.review) {
      owner.value = reply.owner;
    } else if (action !== 'return-check' || !valid(reply.review) || reply.pending || reply.owner !== source ||
      reply.via !== destination || !Number.isSafeInteger(reply.epoch) || reply.epoch < 3 ||
      !reply.fingerprint || !props.peers.some(row => row.peer.node_id === source && row.peer.fingerprint === reply.fingerprint)) {
      throw new Error();
    }
    view.value = reply;
  } catch {
    problem.value = 'Could not confirm this route. Check the last two moves, server links and workload controls. Check the route again or return through the previous server.';
  }
}
const check = () => props.run(() => request('return-check'), 'moves');
const approve = () => props.run(async () => {
  const r = view.value?.review;
  if (!confirmed.value || !valid(r)) return;
  if (Date.parse(r.review_until) <= Date.now()) {
    reset();
    problem.value = 'Review expired. Check the return route again.';
    return;
  }
  await request('return-approve', { review_id: r.review_id, confirm: true });
}, 'moves');
const cancel = () => props.run(async () => {
  const r = view.value?.pending;
  if (valid(r)) await request('return-cancel', { review_id: r.review_id, confirm: true });
}, 'moves');
</script>

<style scoped>
.nc-return-route { margin: 1rem 0; padding: .85rem; border: 1px solid rgba(var(--v-theme-on-surface), .25); border-radius: .5rem; overflow-wrap: anywhere; }
summary { cursor: pointer; font-weight: 600; }
p, label, .nc-return-buttons { margin: .75rem 0; }
label, .nc-return-buttons { display: flex; align-items: baseline; gap: .6rem; }
.nc-return-buttons { flex-wrap: wrap; }
label:has(select) { flex-wrap: wrap; }
input { flex-shrink: 0; }
select { min-width: 0; max-width: 100%; padding: .35rem; border: 1px solid currentColor; border-radius: .3rem; }
</style>
