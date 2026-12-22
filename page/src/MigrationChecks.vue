<template>
  <section v-for="group in groups" :key="group.title" class="nc-check-group">
    <h5>{{ group.title }} ({{ group.rows.length }})</h5>
    <ul>
      <li v-for="(check,i) in group.rows" :key="i">
        <strong>{{ check.subject }} · {{ check.status }}</strong> — {{ check.detail }}
      </li>
    </ul>
  </section>
</template>

<script setup>
import { computed } from 'vue';
const props = defineProps({ checks: { type: Array, required: true } });
const groups = computed(() => [
  { title: 'Blockers', rows: props.checks.filter(row => row.status === 'blocked') },
  { title: 'Still to verify', rows: props.checks.filter(row => row.status !== 'blocked' && row.status !== 'observed') },
  { title: 'Observed', rows: props.checks.filter(row => row.status === 'observed') },
].filter(group => group.rows.length));
</script>

<style scoped>
.nc-check-group h5 { margin-top: 1rem; font-size: inherit; font-weight: 600; }
.nc-check-group ul { padding-inline-start: 1.2rem; }
.nc-check-group li { margin: .45rem 0; }
</style>
