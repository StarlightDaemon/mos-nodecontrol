// Mock answers of `nodecontrol-ctl metrics cluster` for the page tests.
// Host names are invented; no addresses appear anywhere.
export const T0 = 1_800_000_000;

export function series(res, first, count, { full = true, cpu = 20, step = res === 'coarse' ? 60 : 10, end = T0 } = {}) {
  const t = Array.from({ length: count }, (_, i) => end - (count - 1 - i) * step);
  const flat = value => t.map(() => value);
  const cols = { cpu: t.map((_, i) => cpu + i), load1: flat(0.5), load5: flat(0.4), load15: flat(0.3), mem_used: flat(4096), mem_cached: flat(2048),
    mem_avail: flat(12288), swap_used: flat(0), rx: flat(1_000_000), tx: flat(250_000), rx_all: flat(1_100_000), tx_all: flat(260_000), temp: flat(null) };
  if (res === 'coarse') cols.cpu_max = t.map((_, i) => cpu + i + 10);
  return { res, step, first_seq: first, full, t, cols };
}

export function node(id, hostname, extra = {}) {
  return {
    node_id: id, hostname, status: 'ok', plugin_version: '0.9.12', mos_version: '0.6.3-stable', epoch: 'e-' + id, history_since: T0 - 1800,
    local: false, reachable: true, last_seen: T0,
    static: { kernel: '6.12.0-example', arch: 'amd64', cpu_model: 'Example CPU 9000', sockets: 1, cores: 4, threads: 8, memory_total_bytes: 16 * 2 ** 30, swap_total_bytes: 0,
      boot_time: T0 - 86400 * 3, disks: [{ name: 'sda', size_bytes: 4e12, kind: 'hdd', model: 'Example HDD' }, { name: 'nvme0n1', size_bytes: 5e11, kind: 'nvme', model: 'Example NVMe' }] },
    current: { t: T0, uptime_seconds: 86400 * 3 + 7200, cpu: 37.5, per_core: [10, 20, 30, 40, 50, 60, 70, 20], load: [0.52, 0.4, 0.3],
      memory_total_bytes: 16 * 2 ** 30, memory_used_bytes: 4 * 2 ** 30, memory_cached_bytes: 2 * 2 ** 30, memory_available_bytes: 12 * 2 ** 30, swap_total_bytes: 0, swap_used_bytes: 0,
      rx_primary: 1_000_000, tx_primary: 250_000, rx_all: 1_100_000, tx_all: 260_000, temp_c: 45,
      pools: [{ name: 'tank', total_bytes: 1000 * 2 ** 30, available_bytes: 250 * 2 ** 30 }, { name: 'media', total_bytes: 2000 * 2 ** 30, available_bytes: 1500 * 2 ** 30 }] },
    ...extra,
  };
}

export const local = () => node('aaaaaaaa-0000-4000-8000-000000000001', 'nas-a', { local: true });
// Offline: the agent still sends what the server last reported.
export const offline = () => { const n = node('bbbbbbbb-0000-4000-8000-000000000002', 'nas-b', { reachable: false, last_seen: T0 - 1200 }); n.current.cpu_steal = 7.5; return n; };
// An older MOS NodeControl: only the /v1/node figures.
export const legacy = () => ({ node_id: 'cccccccc-0000-4000-8000-000000000003', hostname: 'nas-c', status: 'ok', plugin_version: '0.9.10', mos_version: '0.6.3-stable',
  local: false, reachable: true, last_seen: T0, legacy: true, resources: { logical_cpus: 4, load_1m: 1.5, memory_total_bytes: 8 * 2 ** 30, memory_available_bytes: 6 * 2 ** 30 },
  pool: { name: 'tank', total_bytes: 500 * 2 ** 30, available_bytes: 400 * 2 ** 30 } });

export const answer = (nodes, res = 'fine', cursor = 'cursor-1') => ({ observed_at: T0, ready: true, res, cursor, nodes });
