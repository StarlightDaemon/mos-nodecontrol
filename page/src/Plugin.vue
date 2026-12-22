<template>
  <div ref="pageRoot" class="pa-4 nc-page" @copy="copySelection">
    <div class="mb-6">
      <h2 class="text-h5 font-weight-bold mb-2">{{ $t('plugin_nodecontrol.title') }}</h2>
      <p class="text-body-2 text-medium-emphasis">{{ $t('plugin_nodecontrol.description') }}</p>
    </div>
    <!-- Copy report: what the view below shows, as plain text. This block is
         not part of the report itself. -->
    <div class="nc-reportbar" data-nc-nocopy>
      <v-btn size="small" variant="text" @click="copyReport">Copy this view</v-btn>
      <span class="nc-hint">Includes visible names and details. For sharing, use the support report under This server.</span>
      <span v-if="copyNote" role="status">{{ copyNote }}</span>
      <textarea v-if="reportShown" readonly rows="8" aria-label="Text of this view" :value="reportShown" @focus="$event.target.select?.()"></textarea>
    </div>

    <!-- A click that came while another action was still running was not sent.
         Say so; the page never drops a click without a word. -->
    <v-alert v-if="waitNote" type="info" class="mb-4 nc-wait" role="alert">{{ waitNote }}</v-alert>

    <!-- The page in this tab is older (or newer) than the plugin installed on
         this server: the tab loaded it before an update. Offer a reload. -->
    <v-alert v-if="pageOutdated" type="info" class="mb-4 nc-outdated" role="status">
      MOS NodeControl on this server is now {{ report.plugin_version }}; this tab still shows {{ pageVersion }}.
      <v-btn size="small" variant="text" @click="reloadPage">Reload the page</v-btn>
    </v-alert>

    <!-- The agent is stopped because this MOS version is not on the plugin's
         supported list (the hooks refuse to start it). Say so plainly. -->
    <v-alert v-if="unsupportedMos" type="warning" class="mb-4 nc-unsupported">
      <strong>This MOS version ({{ report.mos_version }}) isn't supported by MOS NodeControl {{ report.plugin_version || '' }} yet.</strong>
      <span v-if="report.mos_supported?.length"> Supported: {{ report.mos_supported.join(', ') }}.</span>
      Your server identity and links are kept; update the plugin when a release adds {{ report.mos_version }}.
    </v-alert>

    <!-- Set up this server: shown before the views only while a setup step is
         left (plugin storage, or a choice between several LAN addresses), and
         for the outcome of the last step. -->
    <v-card v-if="setupNeeded || (setupMessage && setupWhere === 'setup')" class="mb-4 nc-setup">
      <v-card-title>Set up this server</v-card-title>
      <v-card-text>
        <p v-if="httpsLink && setupNeeded">Open the secure MOS page to finish setup. <a :href="httpsLink">Open over HTTPS</a></p>
        <template v-else-if="report.needs_pool_setup">
          <p>Choose plugin storage for this server’s identity, tasks and moves to finish setup.</p>
          <v-btn :disabled="busy" @click="discover">Choose storage</v-btn>
          <div v-if="poolOptions.length">
            <label>Plugin storage <select :value="chosenPool" @change="chosenPool = $event.target.value"><option disabled value="">Select mounted pool</option><option v-for="pool in poolOptions" :key="pool">{{ pool }}</option></select></label>
            <StorageProtection v-if="poolOptions.includes(chosenPool)" :candidate="chosenPool" :admin="admin" :run="setup" :busy="busy" />
            <v-btn :disabled="busy || !chosenPool" @click="savePool">Use pool</v-btn>
          </div>
        </template>
        <template v-else-if="addressNeeded">
          <p>This server has more than one LAN address. Choose the one other MOS servers use to reach it.</p>
          <label>This server’s cluster address <select v-model="chosenAddress"><option disabled value="">Select address</option><option v-for="ip in addressOptions" :key="ip" :value="ip">{{ ip }}</option></select></label>
          <v-btn :disabled="!chosenAddress || busy" @click="saveAddress('setup')">Use address</v-btn>
        </template>
        <p v-if="setupMessage && setupWhere === 'setup'" class="nc-outcome" role="status">{{ setupMessage }}</p>
      </v-card-text>
    </v-card>

    <!-- Three views: every server at a glance, one server in detail, and
         setup, pairing and workload control. -->
    <div class="nc-tabs" role="tablist" aria-label="MOS NodeControl views">
      <button v-for="tab in TABS" :key="tab.id" type="button" role="tab" :aria-selected="view === tab.id" @click="chooseView(tab.id)">{{ tab.label }}</button>
    </div>

    <ClusterView v-if="view === 'cluster'" :nodes="nodes" :range="shown" :workloads="workloadCounts" :end="observedAt" :ready="metricsReady" :error="metricsError" :query="query" :remote="rollingUpdate"
                 @open="openNode" @range="chooseRange" @manage="openPairing" />
    <NodeView v-else-if="view === 'node'" :nodes="nodes" :selected="nodeChoice" :range="shown" :inventories="inventoryByNode" :end="observedAt" :error="metricsError"
              @select="openNode" @range="chooseRange" @manage="openWorkloads" />

    <ActivityView v-else-if="view === 'activity'" :servers="activityServers" :rows="activityRows" :names="serverNames" :server="activityServer" :group="activityGroup"
                  :ready="activityReady" :error="activityError" @server="activityServer = $event" @group="activityGroup = $event" />

    <div v-else-if="view === 'manage'" class="nc-manage">
    <!-- One section at a time. Every section stays in the page (so nothing
         it is doing is interrupted); the ones not chosen are hidden. Each
         action's outcome is shown beside the action, in its own section. -->
    <div v-if="subTabs.length > 1" class="nc-subtabs" role="group" aria-label="Manage sections">
      <button v-for="tab in subTabs" :key="tab.id" type="button" :aria-pressed="sub === tab.id" @click="chooseSub(tab.id)">{{ tab.label }}<span
        v-if="tab.count" class="nc-count"> {{ tab.count }}<span class="nc-sr"> {{ tab.note }}</span></span><span v-else-if="tab.mark" class="nc-dot"><span class="nc-sr"> {{ tab.note }}</span></span></button>
    </div>
    <p v-if="pairingNotice && sub !== 'pairing'" class="nc-notice" role="status">{{ pairingNotice }}
      <v-btn size="small" variant="text" @click="chooseSub('pairing')">Show pairing requests</v-btn></p>

    <section v-if="liveCopy && ['workloads','controls','tasks'].includes(sub)" class="nc-copy" data-nc-nocopy aria-labelledby="nc-copy-stage">
      <div>
        <strong id="nc-copy-stage" role="status">{{ liveCopy.title }}</strong>
        <span>{{ nodeLabel(currentID) }} · {{ taskWords(liveCopy.job, idName) }}</span>
      </div>
      <div v-if="liveCopy.percent != null" class="nc-copy-bar">
        <progress aria-label="Archive position" :value="liveCopy.percent" max="100"></progress>
        <strong>{{ liveCopy.percent }}%</strong>
      </div>
      <p>{{ liveCopy.measures.join(' · ') }}</p>
      <p>{{ liveCopy.note }}</p>
      <v-btn v-if="sub !== 'tasks'" size="small" variant="text" @click="showCopyTask">View transfer task</v-btn>
    </section>

    <!-- Pairing on this server: the locks, servers not linked yet, requests in both directions. -->
    <v-card v-if="report.node_id" :hidden="sub !== 'pairing'" class="mb-4">
      <v-card-title>Pairing on {{ serverName }}</v-card-title>
      <v-card-text>
        <p v-if="httpsLink">Open the secure MOS page to pair servers and manage workloads. <a :href="httpsLink">Open over HTTPS</a></p>
        <div v-else-if="networkProblem" class="nc-warn" role="status">
          {{ networkProblem }}
          <v-btn size="small" variant="text" :disabled="busy" @click="loadNetwork()">Check pairing again</v-btn>
          <v-btn size="small" variant="text" :disabled="busy" @click="setLock(true)">Lock pairing</v-btn>
          <p v-if="setupMessage && setupWhere==='pairing'">{{ setupMessage }}</p>
        </div>
        <p v-if="!activeAddress && net">Choose this server’s cluster address first, under Set up this server above.</p>
        <template v-if="net && activeAddress">
          <ol v-if="!httpsLink" class="nc-pair-steps" aria-label="Pairing progress">
            <li v-for="(label,index) in pairingSteps" :key="label" :aria-current="progress.step === index+1 ? 'step' : null">
              <span aria-hidden="true">{{ index+1 }}</span>{{ label }}
            </li>
          </ol>
          <p v-if="!httpsLink" class="mt-2">
            <template v-if="net.pairing_locked">Pairing is locked on {{ serverName }}: it refuses pairing requests and automatic links. Existing links keep working.</template>
            <template v-else-if="net.pairing_until">Pairing is unlocked on {{ serverName }} until {{ clock(net.pairing_until) }} at the latest. Lock it as soon as you finish.</template>
            <template v-else>Pairing is unlocked on {{ serverName }}: other servers can ask to pair. Lock it when every server you want is linked.</template>
            <v-btn size="small" :variant="net.pairing_locked ? 'tonal' : 'text'" :color="net.pairing_locked ? 'primary' : undefined"
              :disabled="busy" @click="setLock(!net.pairing_locked)">{{ net.pairing_locked ? (windowMinutes ? 'Unlock pairing (' + windowMinutes + ' min)' : 'Unlock pairing') : 'Lock pairing' }}</v-btn>
          </p>
          <p v-if="windowMinutes && net.pairing_locked">To add a server, unlock pairing on both screens. Each server can advertise its identity on this network while unlocked. You have up to {{ windowMinutes }} minutes to compare codes.</p>
          <p v-if="!httpsLink && !net.pairing_locked" class="nc-pair-access">
            <strong>New links share a health summary.</strong> Grant inventory or control separately in Linked servers.
            <span v-if="net.accept_introductions">This server also accepts links introduced by a trusted server while pairing is open.</span>
            <span v-else>Pairing closes after the last direct link is confirmed.</span>
          </p>
          <p v-if="net.long_code">This server asks for 10-digit pairing codes (the setting "longPairingCode" is on). A server on 0.9.14 or older cannot pair with it.</p>
          <p v-if="setupMessage && setupWhere === 'pairing'" class="nc-outcome" role="status">{{ setupMessage }}</p>
          <div v-if="net.requests.length" class="mt-3">
            <h4>Pairing requests</h4>
            <div v-for="item in net.requests" :key="item.id" class="mb-2 nc-pairbox">
              <template v-if="item.state==='pending'">
                <strong>{{ item.hostname }}</strong> ({{ item.endpoint }}) wants to pair · code
                <strong class="nc-code" data-nc-private>{{ item.code }}</strong> · <span v-if="item.code_digits===10" class="nc-digits">10-digit code · </span>{{ timeLeft(item.seconds_left) }}
                <p>Approve only if the page on {{ item.hostname }} shows the same code. Decline if it differs.</p>
                <div v-if="!httpsLink" class="nc-actions">
                  <v-btn size="small" class="nc-main" :disabled="busy || net.pairing_locked || item.seconds_left <= 0" @click="answer('pair-approve',item)">Codes match · Approve</v-btn>
                  <v-btn size="small" variant="text" :disabled="busy" @click="answer('pair-decline',item)">Decline</v-btn>
                </div>
              </template>
              <p v-else-if="item.state==='approved'">Approved, waiting for {{ item.hostname }} to finish. This takes a few seconds while {{ item.hostname }} is running.</p>
              <p v-else>One-sided pairing: {{ item.hostname }} never finished. Remove {{ item.hostname }} under Linked servers, then pair again.</p>
            </div>
          </div>
          <div v-if="net.outgoing.length" class="mt-3">
            <h4>Waiting for approval</h4>
            <p>Open MOS NodeControl on each server below. Each server has its own code. Check both screens and approve on the other server only if the codes match.</p>
            <p v-for="item in net.outgoing" :key="item.id" class="nc-pairbox">
              <strong>{{ item.hostname }}</strong> · code <strong class="nc-code" data-nc-private>{{ item.code }}</strong> · <span v-if="item.code_digits===10" class="nc-digits">10-digit code · </span>
              <span class="nc-pair-address">{{ item.endpoint }} · <span class="nc-pair-key">{{ shortKey(item.fingerprint) }}</span></span>
              <span v-if="item.state==='unreachable'"> not answering right now, still trying · </span>
              {{ timeLeft(item.seconds_left) }}
              <v-btn v-if="!httpsLink" size="small" variant="text" :disabled="busy" @click="answer('pair-cancel',item)">Cancel</v-btn>
            </p>
          </div>
          <section v-if="!httpsLink && progress.outcomes.length" class="nc-pair-results" aria-label="Link results">
            <h4>Link results</h4>
            <ul data-nc-private aria-live="polite">
              <li v-for="item in progress.outcomes" :key="item.fingerprint">
                <span><strong>{{ item.hostname }}</strong> · {{ item.endpoint }} · <span class="nc-pair-key">{{ shortKey(item.fingerprint) }}</span></span>
                <span>{{ item.status }}</span>
              </li>
            </ul>
            <p v-if="!net.pairing_locked && progress.step === 3">Lock pairing on both servers when you finish.</p>
            <v-btn size="small" variant="text" :loading="loading" :disabled="busy" @click="refresh">Check links again</v-btn>
            <v-btn v-if="linkedRows.length" size="small" variant="text" @click="chooseSub('peers')">Review linked servers</v-btn>
          </section>
          <ul v-if="net.events.length" class="mt-3" aria-live="polite">
            <li v-for="(event,i) in recentEvents" :key="i">{{ event.message }}</li>
          </ul>
          <h4 class="mt-4">Servers on this network</h4>
          <p v-if="!httpsLink && discoveryNote">{{ discoveryNote }}</p>
          <template v-if="!httpsLink && !net.pairing_locked">
            <p v-if="unpaired.length">These names are unverified. Check each address. Choose Pair for one server or select several.</p>
          </template>
          <v-table v-if="unlinked.length" density="compact" class="nc-stack nc-servers">
            <thead><tr><th>Server</th><th>Address</th><th>Version</th><th>Key fingerprint</th><th>Last heard</th><th>State</th></tr></thead>
            <tbody><tr v-for="row in unlinked" :key="row.fingerprint">
              <td class="nc-wide nc-lead">
                <label v-if="!httpsLink && !net.pairing_locked && row.state==='not_paired'" class="nc-pick">
                  <input type="checkbox" :aria-label="'Select ' + row.hostname + ' at ' + row.endpoint" :disabled="busy"
                    :checked="pairChosen(row)" @change="choosePair(row,$event.target.checked)" />
                  {{ row.hostname }}
                </label>
                <template v-else>{{ row.hostname }}</template><small v-if="row.scan"> · found by scan</small>
              </td>
              <td data-label="Address">{{ row.endpoint }}</td>
              <td data-label="Version">{{ row.plugin_version }}</td>
              <td data-label="Key fingerprint">{{ shortKey(row.fingerprint) }}</td>
              <td data-label="Last heard">{{ clock(row.heard) }}</td>
              <td data-label="State" class="nc-wide">
                <template v-if="row.state==='not_paired'">Not linked <v-btn v-if="!httpsLink && !net.pairing_locked" size="small" :disabled="busy" @click="pairWith(row)">Pair</v-btn></template>
                <span v-else>{{ serverState(row) }}</span>
              </td>
            </tr></tbody>
          </v-table>
          <p v-if="pairTargets.length && !net.pairing_locked" aria-live="polite">Send requests to {{ pairTargets.map(row => row.hostname + ' (' + row.endpoint + ')').join(', ') }}</p>
          <div class="nc-actions">
            <v-btn v-if="!httpsLink && unpaired.length && !net.pairing_locked" size="small" class="nc-main" :disabled="busy || !pairTargets.length" @click="pairSelected">Pair selected ({{ pairTargets.length }})</v-btn>
            <v-btn v-if="!httpsLink && !net.pairing_locked" size="small" variant="text" :disabled="busy" @click="refreshServers">Refresh servers</v-btn>
            <v-btn v-if="!httpsLink && !net.pairing_locked" size="small" variant="text" :disabled="busy || net.scan.running" @click="scanNetwork">Scan network</v-btn>
          </div>
          <details v-if="!httpsLink && !net.pairing_locked" class="mt-3">
            <summary>Pair by address</summary>
            <p>Use this when a server is not listed. Enter its LAN address as shown under Manage → This server → This server’s cluster address on that server.</p>
            <label>Other server’s address <input v-model.trim="peerHost" type="text" placeholder="LAN address" /></label>
            <v-btn :disabled="!peerHost || busy" @click="pairByAddress">Pair</v-btn>
          </details>
          <!-- Servers linked to the linked servers (D-066): a hint fills in Pair, nothing more. -->
          <div v-if="!httpsLink && peers.length && !net.pairing_locked" class="mt-3 nc-hints">
            <h4>Known to linked servers</h4>
            <p>Ask your linked servers which other servers they are linked to. Pairing one still asks for its code to be compared and approved on that server.</p>
            <v-btn size="small" variant="text" :disabled="busy" @click="askHints">Ask linked servers</v-btn>
            <p v-if="hintsShown" role="status">{{ hintsShown }}</p>
            <v-table v-if="hints.length" density="compact" class="nc-stack nc-hinted">
              <thead><tr><th>Server</th><th>Address</th><th>Key fingerprint</th><th>Known to</th><th>State</th></tr></thead>
              <tbody><tr v-for="row in hints" :key="row.fingerprint">
                <td class="nc-wide nc-lead">{{ row.hostname || row.endpoint }}</td>
                <td data-label="Address">{{ row.endpoint }}</td>
                <td data-label="Key fingerprint">{{ shortKey(row.fingerprint) }}</td>
                <td data-label="Known to">{{ row.via.map(nodeLabel).join(', ') }}</td>
                <td data-label="State" class="nc-wide">Not linked <v-btn size="small" :disabled="busy" :aria-label="'Pair with ' + (row.hostname || row.endpoint)" @click="pairWith(row)">Pair</v-btn></td>
              </tr></tbody>
            </v-table>
          </div>
          <details v-if="!httpsLink" class="mt-3" :open="autoLockText.some(line => line.warn)">
            <summary>Automatic lock settings</summary>
            <p v-for="line in autoLockText" :key="line.text" :class="line.warn ? 'nc-warn' : 'nc-hint'" :role="line.warn ? 'status' : null">{{ line.text }}</p>
            <label class="nc-autolock">
              <template v-if="windowMinutes">Close pairing sooner if no server joins</template>
              <template v-else>Lock pairing by itself, counted from the last pairing, unlock or change of this setting, whichever is latest</template>
              <select :key="autoLockDrawn" :value="autoLockMinutes" :disabled="busy" @change="setAutoLock($event.target.value)"><option v-for="c in autoLockOptions" :key="c.minutes" :value="c.minutes">{{ c.label }}</option></select>
            </label>
          </details>
        </template>
      </v-card-text>
    </v-card>

    <!-- This server: identity and health, session, storage, permission, address, report. -->
    <div :hidden="sub !== 'node'">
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

        <v-table density="compact" class="nc-pairs">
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
        <div class="nc-support mt-3" data-nc-nocopy>
          <h4>Support report</h4>
          <p>Review versions, server health and counts before sharing. The preview updates on refresh. Unavailable readings appear as null.</p>
          <v-btn :disabled="loading" @click="previewSupport">Preview redacted report</v-btn>
          <div v-if="supportPreview" :aria-busy="loading">
            <textarea readonly rows="10" aria-label="Redacted support report" :value="supportPreview"></textarea>
            <v-btn :disabled="loading" @click="saveSupport">Save redacted JSON</v-btn>
            <v-btn variant="text" @click="supportPreview = null">Close preview</v-btn>
          </div>
          <details v-if="report.node_id">
            <summary>Private diagnostics</summary>
            <p>Includes names, identifiers, activity and error details. Keep this file private.</p>
            <v-btn variant="text" :disabled="loading" @click="downloadReport">Download private report (JSON)</v-btn>
          </details>
        </div>
      </v-card-text>
    </v-card>
    <v-card v-if="report.node_id || report.needs_pool_setup" class="mt-4">
      <v-card-title>Session, storage and address</v-card-title>
      <v-card-text>
        <p v-if="httpsLink">Open the secure MOS page to connect your MOS session and change these settings. <a :href="httpsLink">Open over HTTPS</a></p>
        <template v-else-if="!report.needs_pool_setup">
          <v-btn :disabled="busy" @click="discover">Connect MOS session</v-btn>
          <StorageProtection v-if="report.node_id && report.pool?.name && view === 'manage' && sub === 'node'"
            :key="JSON.stringify([report.node_id, report.started_at, report.pool?.state, report.pool?.name])"
            :admin="admin" :run="setup" :busy="busy" />
          <NetworkLabels v-if="report.node_id && sub === 'node'" :key="report.node_id"
            :server="serverName" :admin="admin" :run="setup" :busy="busy" />
          <LXCStorage v-if="report.node_id && sub === 'node'" :key="'lxc-storage-' + report.node_id"
            :server="serverName" :admin="admin" :run="setup" :busy="busy" />
          <HostPreparation v-if="report.node_id && sub === 'node'" :key="'host-' + report.node_id"
            :server="serverName" :node="report.node_id" :admin="admin" :run="setup" :busy="busy" />
          <v-btn v-if="selected==='local' && controls && (controls.unlocked || localWorkloads?.status==='ok')" :disabled="busy" @click="toggleWrite">{{ controls.unlocked ? 'Lock workload controls' : 'Enable workload controls' }}</v-btn>
          <div v-if="poolOptions.length && !report.pool?.name">
            <label>Plugin storage <select :value="chosenPool" @change="chosenPool = $event.target.value"><option disabled value="">Select mounted pool</option><option v-for="pool in poolOptions" :key="pool">{{ pool }}</option></select></label>
            <StorageProtection v-if="poolOptions.includes(chosenPool)" :candidate="chosenPool" :admin="admin" :run="setup" :busy="busy" />
            <v-btn :disabled="busy || !chosenPool" @click="savePool">Use pool</v-btn>
          </div>
        </template>
        <template v-if="report.node_id && activeAddress">
          <p>This server’s cluster address · {{ activeAddress }}</p>
          <details v-if="!httpsLink && addressOptions.length && !peers.length" class="mt-2">
            <summary>Change address</summary>
            <p>The address can be changed until this server is linked to another.</p>
            <label>This server’s cluster address <select v-model="chosenAddress"><option disabled value="">Select address</option><option v-for="ip in addressOptions" :key="ip" :value="ip">{{ ip }}</option></select></label>
            <v-btn :disabled="!chosenAddress || chosenAddress===activeAddress || busy" @click="saveAddress('server')">Use address</v-btn>
          </details>
        </template>
        <p v-else-if="report.node_id && net && !addressOptions.length">No LAN address was found on this server. Connect it to your network; the address appears here by itself.</p>
        <p v-if="setupMessage && setupWhere === 'server'" class="nc-outcome" role="status">{{ setupMessage }}</p>
        <p v-if="keepOnText" class="nc-hint nc-keepon" role="status">{{ keepOnText }}</p>
        <p v-if="syncSummary" aria-live="polite">{{ syncSummary }}</p>
        <!-- Remote maintenance (D-069): each action off until turned on here. -->
        <div v-if="report.node_id && remoteAllow" class="mt-3 nc-remote-allow">
          <h4>Maintenance from linked servers</h4>
          <p>{{ allowWords(remoteAllow) }} Each needs workload controls and permission for that link under Linked servers. Unfinished moves or tasks block maintenance.</p>
          <template v-if="!httpsLink">
            <label><input type="checkbox" :checked="allowDraft.update" @change="allowDraft = { ...allowDraft, update: $event.target.checked }"> Update MOS NodeControl (MOS's own plugin update, to the exact version asked)</label>
            <label><input type="checkbox" :checked="allowDraft.restart" @change="allowDraft = { ...allowDraft, restart: $event.target.checked }"> Restart this server</label>
            <label><input type="checkbox" :checked="allowDraft.shutdown" @change="allowDraft = { ...allowDraft, shutdown: $event.target.checked }"> Shut down this server</label>
            <v-btn size="small" :disabled="busy" @click="saveAllow">Save</v-btn>
          </template>
        </div>
        <!-- Read-only commands from linked servers (D-074): off until turned on here. -->
        <div v-if="report.node_id && terminalState" class="mt-3 nc-terminal-allow">
          <h4>Read-only commands from linked servers</h4>
          <p>{{ terminalAllowText(terminalState.allowed) }} Each caller also needs terminal permission under Linked servers.</p>
          <label v-if="!httpsLink"><input type="checkbox" :checked="terminalDraft" @change="terminalDraft = $event.target.checked"> Allow linked servers to run read-only commands here</label>
          <v-btn v-if="!httpsLink" size="small" :disabled="busy" @click="saveTerminalAllow">Save</v-btn>
        </div>
        <!-- Compose deploys from linked servers (D-073): off until turned on here. -->
        <div v-if="report.node_id && deployState" class="mt-3 nc-deploy-allow">
          <h4>Compose projects from linked servers</h4>
          <p>{{ allowText(deployState.allowed) }} Deployment needs workload controls and permission for that link under Linked servers.</p>
          <label v-if="!httpsLink"><input type="checkbox" :checked="deployDraft" @change="deployDraft = $event.target.checked"> Allow linked servers to deploy Compose projects here</label>
          <v-btn v-if="!httpsLink" size="small" :disabled="busy" @click="saveDeployAllow">Save</v-btn>
        </div>
      </v-card-text>
    </v-card>
    </div>

    <!-- Linked servers: one list from the saved links, with what discovery adds. -->
    <v-card v-if="linkedRows.length || peersError || removal || (setupMessage && setupWhere === 'linked')" :hidden="sub !== 'peers'" class="mt-4">
      <v-card-title>{{ $t('plugin_nodecontrol.paired_nodes') }}</v-card-title>
      <v-card-text>
        <v-alert v-if="peersError" type="warning">{{ peersError }}</v-alert>
        <p v-if="setupMessage && setupWhere === 'linked'" class="nc-outcome" role="status">{{ setupMessage }}</p>
        <section v-if="removal && !httpsLink" ref="removalPanel" tabindex="-1" data-nc-nocopy class="nc-review-link mb-4" aria-labelledby="nc-remove-heading">
          <h4 id="nc-remove-heading">Remove the link between {{ removal.here }} and {{ removal.there }}?</h4>
          <p v-if="removal.address">Address {{ removal.address }}</p>
          <p>Key fingerprint <code>{{ removal.facts.fingerprint }}</code></p>
          <p>Access this server will revoke — {{ accessText(removal.facts.allow) }}</p>
          <p v-if="removal.facts.profiles_incomplete || removal.facts.tasks_incomplete" role="alert">
            Some workloads or tasks could not be checked. Check both servers before going ahead unless access must be revoked now.
          </p>
          <p v-if="removal.facts.tasks.length || removal.facts.profiles.some(p => p.unfinished)" role="alert">
            Removing this link could interrupt work. Finish or recover any move first if possible.
          </p>
          <div v-if="removal.facts.profiles.length || removal.facts.tasks.length" class="nc-link-impact" tabindex="0" role="region" aria-label="Affected workloads and active tasks">
            <ul>
              <li v-for="p in removal.facts.profiles" :key="p.id">
                <strong>{{ p.kind }}/{{ p.name }}</strong> · {{ linkPhase(p) }}
              </li>
              <li v-for="job in removal.facts.tasks" :key="job.id">
                {{ job.state === 'queued' ? 'Queued' : 'Running' }} {{ job.move ? 'move' : 'task' }} · {{ job.workload || job.profile || job.id }}
              </li>
            </ul>
          </div>
          <p v-else-if="!removal.facts.profiles_incomplete && !removal.facts.tasks_incomplete">No local move profiles or active tasks reference this link.</p>
          <p>Removing a link leaves ownership and stored data in place. {{ removal.there }} will be asked to remove its entry too. Check that server for any work in progress.</p>
          <p v-if="removal.facts.notify.length">Send a suggestion to {{ removal.facts.notify.map(nodeLabel).join(', ') }}. Each administrator decides whether to remove their link.</p>
          <p v-else>Other links are unaffected.</p>
          <div class="nc-actions">
            <v-btn size="small" variant="outlined" :disabled="busy" @click="removal = null">Keep link</v-btn>
            <v-btn size="small" color="error" :disabled="busy" @click="confirmRemoval">Confirm removal</v-btn>
          </div>
        </section>
        <section v-if="!httpsLink && linkedRows.length" class="nc-access mb-4" data-nc-nocopy>
          <h4>Access to {{ serverName }}</h4>
          <p>Each linked server starts with identity and health only. This includes existing links after the upgrade. Grant access here for requests coming into {{ serverName }}. To move workloads, allow workload control at both ends and enable workload controls on each.</p>
          <div class="nc-actions">
            <v-btn size="small" :disabled="busy" @click="reviewAccess">Review permissions</v-btn>
            <v-btn size="small" variant="outlined" :disabled="busy" @click="suspendAccess">Suspend remote control</v-btn>
          </div>
          <template v-if="accessRows.length">
            <p class="mt-2">Host maintenance, deployment and terminal commands also need their separate switches under This server. These choices cannot enable pairing or change host networks or pools.</p>
            <div v-for="entry in accessRows" :key="entry.review" class="nc-pairbox">
              <strong>{{ nodeLabel(entry.node_id) }}</strong>
              <p>Current access · {{ accessText(entry.allow) }}</p>
              <v-btn v-if="accessDraft?.review !== entry.review" size="small" variant="text" :disabled="busy"
                :aria-label="'Edit access for ' + nodeLabel(entry.node_id)" @click="editAccess(entry)">Edit access</v-btn>
              <fieldset v-else class="nc-access-options">
                <legend>Permissions for {{ nodeLabel(entry.node_id) }}</legend>
                <p>Key fingerprint <code>{{ entry.fingerprint }}</code></p>
                <label v-for="choice in accessChoices" :key="choice.key">
                  <input type="checkbox" :checked="accessDraft.allow[choice.key]"
                    :disabled="busy || (choice.key !== 'inventory' && !accessDraft.allow.inventory)"
                    @change="chooseAccess(choice.key, $event.target.checked)"> {{ choice.label }}
                </label>
                <div class="nc-actions">
                  <v-btn size="small" class="nc-main" :disabled="busy || !accessChanged(entry)" @click="saveAccess">Save permissions</v-btn>
                  <v-btn size="small" variant="text" :disabled="busy" @click="accessDraft = null">Cancel</v-btn>
                </div>
              </fieldset>
            </div>
          </template>
        </section>
        <!-- Removal suggestions from other linked servers (D-066): nothing is removed until you choose Remove link. -->
        <div v-if="suggestions.length" class="nc-suggestions">
          <p v-for="item in suggestions" :key="item.id" class="nc-pairbox">{{ suggestionText(item, nodeLabel) }}
            <template v-if="!httpsLink">
              <v-btn size="small" variant="text" :disabled="busy" @click="removeSuggested(item)">Remove link</v-btn>
              <v-btn size="small" variant="text" :disabled="busy" @click="dismissSuggestion(item)">Dismiss</v-btn>
            </template>
          </p>
        </div>
        <!-- Remote maintenance (D-069): one action, one server, asked twice. -->
        <details v-if="!httpsLink && remoteTargets.length" class="nc-remote">
          <summary>Maintenance of a linked server</summary>
          <p>Update MOS NodeControl, restart or shut down a linked server through its own MOS. The server must allow it (Manage → This server on that server) and have workload controls on. A MOS update is not offered: do it on that server's own MOS page.</p>
          <label>Server <select :value="remoteNode" @change="remoteNode = $event.target.value"><option value="" disabled>Select server</option>
            <option v-for="row in remoteTargets" :key="row.id" :value="row.id">{{ row.name }}</option></select></label>
          <template v-if="remoteRow">
            <p>{{ remoteRow.name }}: MOS NodeControl {{ remoteRow.plugin || 'unknown' }} (this server: {{ report.plugin_version }}) · {{ runningCount(remoteRow.node) }} running</p>
            <v-btn v-if="remoteRow.plugin && report.plugin_version && remoteRow.plugin !== report.plugin_version" size="small" :disabled="busy || askedRecently(remoteRow.id)" @click="sendRemote('update')">Update MOS NodeControl on {{ remoteRow.name }} to {{ report.plugin_version }}</v-btn>
            <v-btn size="small" :disabled="busy || askedRecently(remoteRow.id)" @click="sendRemote('restart')">Restart {{ remoteRow.name }}</v-btn>
            <v-btn size="small" :disabled="busy || askedRecently(remoteRow.id)" @click="sendRemote('shutdown')">Shut down {{ remoteRow.name }}</v-btn>
            <p v-if="askedRecently(remoteRow.id)">{{ remoteRow.name }} accepted an action; these buttons stay off for two minutes, so it is not asked twice.</p>
          </template>
        </details>
        <!-- Cluster terminal (D-074): named read-only commands, never free text. -->
        <details v-if="!httpsLink && linkedRows.length && terminalState" class="nc-terminal">
          <summary>Read-only commands on linked servers</summary>
          <p>Choose a command and run it on one linked server or on all of them. Each server must allow it (Manage → This server on that server). Only these named commands exist; nothing typed is run.</p>
          <label>Command <select :value="terminalCommand" @change="terminalCommand = $event.target.value">
            <option v-for="c in terminalState.commands" :key="c.name" :value="c.name">{{ c.name }}: {{ c.shows }}</option></select></label>
          <label>On <select :value="terminalTarget" @change="terminalTarget = $event.target.value"><option value="">All linked servers</option>
            <option v-for="row in linkedRows.filter(r => r.id)" :key="row.id" :value="row.id">{{ row.name }}</option></select></label>
          <v-btn size="small" :disabled="busy" @click="runTerminal">Run</v-btn>
          <div v-for="run in terminalRuns" :key="run.at" class="nc-terminal-run">
            <h5>{{ run.title }}</h5>
            <template v-for="r in run.results" :key="r.node"><p>{{ nodeLabel(r.node) }}</p><pre>{{ terminalResult(r) }}</pre></template>
          </div>
        </details>
        <!-- Compose deploy to several servers (D-073). -->
        <details v-if="!httpsLink && remoteTargets.length && deployState" class="nc-deploy">
          <summary>Deploy a Compose project to linked servers</summary>
          <p>Each chosen server creates the project through its own MOS, if it allows it (Manage → This server on that server). Each copy is then its own workload. At most 16 KiB; no .env file is sent, so put no secrets in it.</p>
          <label>Project name <input :value="deployName" @input="deployName = $event.target.value"></label>
          <label>Compose definition <textarea rows="8" :value="deployYAML" @input="deployYAML = $event.target.value"></textarea></label>
          <label v-for="row in remoteTargets" :key="row.id"><input type="checkbox" :checked="deployNodes.includes(row.id)" @change="toggleDeployNode(row.id, $event.target.checked)"> {{ row.name }}</label>
          <label><input type="checkbox" :checked="deployStart" @change="deployStart = $event.target.checked"> Start it after creating</label>
          <v-btn size="small" :disabled="busy || deployState.running" @click="sendDeploy">Deploy</v-btn>
          <p v-if="deployState.running">Sending {{ deployState.name }}: {{ deployState.waiting.length }} server(s) still to answer.</p>
          <ul v-if="deployState.results.length" class="nc-deploy-results">
            <li v-for="item in deployState.results" :key="item.node">{{ resultText(item, nodeLabel(item.node)) }}</li>
          </ul>
        </details>
        <!-- Wake-on-LAN addresses (D-071): learned only when an administrator asks, also while pairing is locked. -->
        <p v-if="!httpsLink && linkedRows.length" class="nc-wake-learn"><v-btn size="small" variant="text" :disabled="busy" @click="learnWake">Learn wake addresses</v-btn> Asks the linked servers that answer now for the address Wake needs. Nothing asks them on a timer.</p>
        <label v-if="!httpsLink && linkedRows.length > 1" class="nc-tell"><input type="checkbox" :checked="tellOthers" @change="tellOthers = $event.target.checked"> When I remove a link, also tell the other linked servers (each shows a suggestion and removes nothing by itself)</label>
        <v-table v-if="linkedRows.length" density="compact" class="nc-stack nc-many nc-linked">
          <thead><tr>
            <th>Server</th><th>{{ $t('plugin_nodecontrol.status') }}</th><th>Address</th><th>Plugin version</th><th>{{ $t('plugin_nodecontrol.mos_version') }}</th>
            <th>{{ $t('plugin_nodecontrol.cpu') }}</th><th>{{ $t('plugin_nodecontrol.memory_available') }}</th><th>{{ $t('plugin_nodecontrol.pool_available') }}</th>
            <th>Key fingerprint</th><th>Linked since</th><th>{{ $t('plugin_nodecontrol.last_seen') }}</th>
          </tr></thead>
          <tbody><tr v-for="row in linkedRows" :key="row.fingerprint">
            <td class="nc-wide nc-lead">{{ row.name }}<template v-if="row.id"><br><small>{{ row.id }}</small></template><small v-if="row.via"> · added via {{ viaLabel(row.via) }}</small>
              <v-btn v-if="!httpsLink" size="small" variant="text" :disabled="busy" :aria-label="'Remove the link between ' + serverName + ' and ' + row.name" @click="removeNode(row.link, row.name)">Remove link</v-btn>
              <v-btn v-if="!httpsLink && wakeable(row)" size="small" variant="text" :disabled="busy" @click="wakeNode(row)">Wake {{ row.name }}</v-btn></td>
            <td :data-label="$t('plugin_nodecontrol.status')">{{ row.status }}</td>
            <td data-label="Address">{{ row.address || dash }}</td>
            <td data-label="Plugin version">{{ row.plugin || dash }}</td>
            <td :data-label="$t('plugin_nodecontrol.mos_version')">{{ row.node?.mos_version || dash }}</td>
            <td :data-label="$t('plugin_nodecontrol.cpu')">{{ row.node?.resources?.logical_cpus ?? dash }}</td>
            <td :data-label="$t('plugin_nodecontrol.memory_available')">{{ capacity(row.node?.resources?.memory_available_bytes, row.node?.resources?.memory_total_bytes) }}</td>
            <td :data-label="$t('plugin_nodecontrol.pool_available')">{{ capacity(row.node?.pool_space?.available_bytes, row.node?.pool_space?.total_bytes) }}</td>
            <td data-label="Key fingerprint">{{ shortKey(row.fingerprint) }}</td>
            <td data-label="Linked since">{{ clock(row.added) }}</td>
            <td :data-label="$t('plugin_nodecontrol.last_seen')">{{ row.lastSeen ? new Date(row.lastSeen).toLocaleString() : dash }}</td>
          </tr></tbody>
        </v-table>
      </v-card-text>
    </v-card>

    <!-- Workloads: every server's inventory; actions and moves for the chosen source server only. -->
    <v-card id="nc-workloads" v-if="report.node_id || inventories.length" :hidden="sub !== 'workloads'" class="mt-4">
      <v-card-title>{{ $t('plugin_nodecontrol.workloads') }}</v-card-title>
      <label class="pa-4 nc-filter">Filter workloads <input type="search" v-model="filter" placeholder="Name, server, type or state" /></label>
      <v-card-text>
        <template v-if="report.node_id">
          <label>Source server <select :value="selected" @change="selectNode($event.target.value)">
            <option value="local">{{ serverName }} (this server)</option>
            <option v-for="row in peers.filter(p => p.reachable)" :key="row.peer.node_id" :value="row.peer.node_id">{{ nodeLabel(row.peer.node_id) }}</option>
          </select></label>
          <p v-if="controlError" role="alert">Could not read workload controls on {{ nodeLabel(currentID) }}: {{ controlError }}</p>
          <p v-for="state in serverStates(controls, nodeLabel(currentID))" :key="state.key" :class="'nc-state nc-state-' + state.key"><strong>{{ state.title }}</strong> · <small>{{ state.note }}</small></p>
          <p v-if="controls && !controls.unlocked && controls.workload_access !== false" class="nc-hint">{{ selected === 'local' ? `To start, stop or move workloads on ${serverName}, choose Enable workload controls under This server.` : `To start, stop or move workloads on ${nodeLabel(currentID)}, enable workload controls on ${nodeLabel(currentID)} itself.` }}</p>
        </template>
        <VMCheck v-if="!httpsLink && selected === 'local' && report.node_id && sub === 'workloads'"
          :key="'vm-' + report.node_id"
          :server="serverName" :peers="peers" :label="nodeLabel" :admin="admin" :run="setup" :busy="busy" />
        <DockerCheck v-if="!httpsLink && selected === 'local' && report.node_id && sub === 'workloads' && localWorkloads?.status === 'ok'"
          :key="report.node_id"
          :server="serverName" :items="localWorkloads?.items" :admin="admin" :run="setup" :busy="busy" />
        <div v-for="source in inventories" :key="source.id" class="mb-3 nc-source">
          <strong>{{ nodeLabel(source.id) }}</strong><small v-if="source.id === report.node_id"> · this server</small>
          <span v-if="!source.live"> · {{ $t('plugin_nodecontrol.offline') }}</span>
          <p v-if="source.data.status === 'restricted'">Health summary only. To share workloads, review permissions for {{ serverName }} under Manage → Linked servers on {{ nodeLabel(source.id) }}.</p>
          <p v-else-if="source.data.status !== 'ok'">{{ $t('plugin_nodecontrol.inventory_' + source.data.status, { server: nodeLabel(source.id) }) }} {{ source.data.unavailable?.join(', ') }}</p>
          <p v-else-if="!source.data.items.length">{{ $t('plugin_nodecontrol.empty_workloads') }}</p>
          <v-table v-if="source.data.items.length" density="compact" class="nc-stack">
            <thead><tr><th>{{ $t('plugin_nodecontrol.kind') }}</th><th>{{ $t('plugin_nodecontrol.name') }}</th><th>{{ $t('plugin_nodecontrol.status') }}</th><th>Compose</th><th>Actions</th></tr></thead>
            <tbody><template v-for="item in filtered(source)" :key="item.kind + '/' + item.name"><tr>
              <td :data-label="$t('plugin_nodecontrol.kind')">{{ kindWord(item.kind) }}</td><td :data-label="$t('plugin_nodecontrol.name')">{{ item.name }}</td><td :data-label="$t('plugin_nodecontrol.status')">{{ item.state }}</td><td data-label="Compose">{{ item.compose || dash }}</td>
              <td data-label="Actions" class="nc-wide"><template v-if="actsOn(source)">
                <v-btn v-for="verb in startDenied(item) ? ['stop'] : ['start','stop','restart']" :key="verb" size="small" variant="text" :aria-label="VERBS[verb] + ' ' + item.name + ' on ' + nodeLabel(currentID)"
                       :disabled="busy || (controls.maintenance && verb !== 'stop')" @click="submit({ operation: verb, kind: item.kind, name: item.name }, item.name + ' (' + kindWord(item.kind) + ')')">{{ VERBS[verb] }}</v-btn>
                <small v-if="startDenied(item)"> Start is blocked on this server. See Manage → Moves.</small>
              </template><template v-else>{{ dash }}</template></td>
            </tr>
            <tr v-if="message && messageWhere === 'row:' + source.id + '/' + item.kind + '/' + item.name"><td colspan="5" class="nc-outcome" :role="messageRefused ? 'alert' : 'status'">{{ message }}</td></tr>
            </template></tbody>
          </v-table>
        </div>
        <p v-if="submittedStatus" class="nc-outcome" role="status">{{ submittedStatus }}</p>
        <div v-if="controls?.unlocked && !httpsLink && moveTargets.length" class="mt-4 nc-move">
          <strong>Move a workload from {{ nodeLabel(currentID) }}</strong>
          <div role="group" aria-label="Move mode" class="mt-1">
            <v-btn size="small" :variant="moveMode==='automatic' ? 'flat' : 'text'" :aria-pressed="moveMode==='automatic'" @click="moveMode='automatic'">Automatic</v-btn>
            <v-btn size="small" :variant="moveMode==='advanced' ? 'flat' : 'text'" :aria-pressed="moveMode==='advanced'" @click="moveMode='advanced'">Advanced</v-btn>
          </div>
          <template v-if="moveMode==='automatic'">
            <p>Pick the workload and the destination, read the plan, and confirm once. Every check of a step-by-step move still runs. Evacuating a server is in Moves.</p>
            <label>Workload <select :value="moveKey" @change="chooseMove($event.target.value, moveDestination)"><option value="" disabled>Select workload</option>
              <option v-for="item in movableItems" :key="item.kind+'/'+item.name" :value="item.kind+'/'+item.name">{{ item.label }}</option></select></label>
            <label>Destination <select :value="moveDestination" @change="chooseMove(moveKey, $event.target.value)"><option value="" disabled>Select destination</option>
              <option v-for="choice in moveChoices" :key="choice.id" :value="choice.id" :disabled="choice.disabled">{{ choice.label }}</option></select></label>
            <label v-if="moveItem?.kind==='compose'">Bind data folder, relative to {{ nodeLabel(currentID) }}'s pool <input v-model.trim="moveBind" placeholder="Leave empty to detect one folder" /></label>
            <v-btn :disabled="busy || checkingMove || !canPlan" @click="planMove">Plan the move</v-btn>
            <p v-if="message && messageWhere === 'auto'" class="nc-outcome" :role="messageRefused ? 'alert' : 'status'">{{ message }}</p>
            <v-btn v-if="destinationState[moveDestination]?.unlocked === false" :disabled="busy || !moveItem" @click="retryPlan">Recheck destination controls</v-btn>
            <p v-if="planWaiting" role="status">{{ planWaiting }}</p>
            <div v-if="planView" class="mt-2 nc-plan">
              <strong>{{ planView.title }}</strong>
              <p v-if="planView.blocked" role="alert"><span v-for="(part,j) in namedParts(planView.blocked, idName)" :key="j" :title="part.title">{{ part.text }}</span></p>
              <ul><li v-for="[label,value] in planView.facts" :key="label">{{ label }}: {{ value }}</li></ul>
              <p v-if="planView.saved" class="nc-saved">{{ planView.saved }}</p>
              <p v-if="!planView.preview && !planView.blocked" role="status">This move is blocked. Planning left the workload unchanged. Review the checks and plan again.</p>
              <section v-if="planView.hostNeeds.length" aria-label="Destination preparation">
                <strong>Check {{ nodeLabel(movePlan.destination) }} before moving</strong>
                <ul><li v-for="line in planView.hostNeeds" :key="line">{{ line }}</li></ul>
                <p>Open Manage → This server → Prepare this host on the destination. Host changes require separate local approval. After setup, plan the move again.</p>
              </section>
              <template v-if="planView.preview">
                <label v-if="planView.question">{{ planView.question }} (MiB) <input v-model.number="memoryAnswer" type="number" min="1"/></label>
                <p v-if="movePlan.kind === 'lxc'">{{ backupWarning(nodeLabel(currentID), movePlan.listed_backups) }}</p>
                <p>{{ planView.stop }}</p>
                <p v-if="planView.onSource.length">Planned changes on {{ nodeLabel(currentID) }}</p>
                <ul v-if="planView.onSource.length"><li v-for="line in planView.onSource" :key="line">{{ line }}</li></ul>
                <p v-if="planView.onDestination.length">Planned changes on {{ nodeLabel(movePlan.destination) }}</p>
                <ul v-if="planView.onDestination.length"><li v-for="line in planView.onDestination" :key="line">{{ line }}</li></ul>
              </template>
              <template v-if="planView.ties.length">
                <p>What ties it to {{ nodeLabel(currentID) }}:</p>
                <ul><li v-for="(tie,i) in planView.ties" :key="'tie'+i">{{ tie.heading }}: {{ tie.line }}</li></ul>
              </template>
              <template v-if="planView.checks.length">
                <p>Checks on the destination:</p>
                <ul><li v-for="(check,i) in planView.checks" :key="'check'+i">{{ check.line }}</li></ul>
              </template>
              <!-- Destination suggestion (D-068): advice only; the choice stays with you. -->
              <div v-if="suggested.length" class="nc-suggested">
                <p>{{ suggested[0] }}</p>
                <ul v-if="suggested.length > 1"><li v-for="line in suggested.slice(1)" :key="line">{{ line }}</li></ul>
              </div>
              <template v-if="moveStarted!==planTask && planView.preview">
                <p v-if="movePlan.review_id && Date.parse(movePlan.review_until)>reviewNow">Confirm by {{ clock(movePlan.review_until) }}. Both servers will check the plan again before preparation.</p>
                <p v-else-if="movePlan.review_id" role="status">This review expired. Choose Plan the move again.</p>
                <p v-else-if="movePlan.ready" role="status">This plan cannot be confirmed. Check that both servers are updated and their pools and networks are available, then choose Plan the move again.</p>
              </template>
              <v-btn :disabled="busy || checkingMove || moveStarted===planTask || !canPlan || !canMove(movePlan, memoryAnswer, reviewNow)" @click="autoMove">Move {{ movePlan.name }}</v-btn>
              <p v-if="checkingMove" role="status">Checking the source state before confirmation…</p>
              <v-btn variant="text" :disabled="busy" @click="useInAdvanced">Use these values in Advanced</v-btn>
            </div>
          </template>
          <div v-if="destinations.length && moveMode==='advanced'" class="mt-2">
            <label>Destination <select :value="destination" @change="destination = $event.target.value"><option disabled value="">Select destination</option>
              <option v-for="node in destinations" :key="node" :value="node">{{ nodeLabel(node) }}</option></select></label>
            <details v-if="actionItems.some(item=>item.kind==='lxc')" class="mt-2">
              <summary>Prepare an LXC container for a move</summary>
              <p>Select a container and destination. Preparation keeps it on the source and installs the ownership check used during a move.</p>
              <label>Container <select v-model="prepareName"><option value="" disabled>Select container</option><option v-for="item in actionItems.filter(item=>item.kind==='lxc')" :key="item.name">{{ item.name }}</option></select></label>
              <label>Destination container name <input v-model.trim="targetName" placeholder="Keep source name" /></label>
              <label>Required RAM (MiB) <input v-model.number="memoryMiB" type="number" min="1"/></label>
              <label>Maximum archive (MiB) <input v-model.number="archiveMiB" type="number" min="1"/></label>
              <label>Maximum expanded data (MiB) <input v-model.number="expandedMiB" type="number" min="1"/></label>
              <v-btn :disabled="busy || !destination || !actionItems.some(i => i.kind==='lxc' && i.name===prepareName) || !validBudgets" @click="submit({operation:'prepare-lxc',name:prepareName,destination_name:targetName,destination,memory_mib:memoryMiB,archive_mib:archiveMiB,expanded_mib:expandedMiB})">Prepare container</v-btn>
            </details>
            <details v-if="actionItems.some(item=>item.kind==='compose')" class="mt-2">
              <summary>Prepare a Compose project for a move</summary>
              <p>Choose a running project. Its images must be available by digest on both servers. Preparation registers a stopped destination project and redeploys the source with an ownership check. The source can be briefly unavailable.</p>
              <label>Project <select v-model="composeName"><option value="" disabled>Select project</option><option v-for="item in actionItems.filter(item=>item.kind==='compose')" :key="item.name">{{ item.name }}</option></select></label>
              <label>Bind data directory, relative to the source pool <input v-model.trim="bindDirectory" placeholder="Leave empty for named volumes only" /></label>
              <label>Required RAM (MiB) <input v-model.number="memoryMiB" type="number" min="1"/></label>
              <label>Maximum archive (MiB) <input v-model.number="archiveMiB" type="number" min="1"/></label>
              <label>Maximum expanded data (MiB) <input v-model.number="expandedMiB" type="number" min="1"/></label>
              <v-btn :disabled="busy || !destination || !actionItems.some(i => i.kind==='compose' && i.name===composeName) || !validBudgets" @click="submit({operation:'prepare-compose',name:composeName,bind_directory:bindDirectory,destination,memory_mib:memoryMiB,archive_mib:archiveMiB,expanded_mib:expandedMiB})">Prepare project</v-btn>
            </details>
            <div v-for="item in controls.profiles.filter(p => p.owner && (!destination || p.peers?.includes(destination)))" :key="item.id">
              <v-btn :disabled="!destination || busy" variant="text" @click="submit({operation:'preview', workload:item.id, destination}, item.name)">Check whether this move can run</v-btn>
              <v-btn :disabled="!destination || busy" @click="submit({operation:'move', workload:item.id, destination}, item.name)">Move {{ item.name }}<template v-if="destination"> from {{ nodeLabel(currentID) }} to {{ nodeLabel(destination) }}</template></v-btn>
            </div>
            <p v-if="message && messageWhere === 'advanced'" class="nc-outcome" :role="messageRefused ? 'alert' : 'status'">{{ message }}</p>
          </div>
        </div>
      </v-card-text>
    </v-card>

    <!-- Moves: unfinished and finished moves, limits, maintenance and evacuation for the chosen server. -->
    <v-card id="nc-controls" v-if="report.node_id" :hidden="sub !== 'controls'" class="mt-4">
      <v-card-title>Moves on {{ nodeLabel(currentID) }}</v-card-title>
      <v-card-text>
        <label>Source server <select :value="selected" @change="selectNode($event.target.value)">
          <option value="local">{{ serverName }} (this server)</option>
          <option v-for="row in peers.filter(p => p.reachable)" :key="row.peer.node_id" :value="row.peer.node_id">{{ nodeLabel(row.peer.node_id) }}</option>
        </select></label>
        <p v-if="controlError" role="alert">Could not read workload controls on {{ nodeLabel(currentID) }}: {{ controlError }}</p>
        <template v-if="controls">
          <p v-for="state in serverStates(controls, nodeLabel(currentID))" :key="state.key" :class="'nc-state nc-state-' + state.key"><strong>{{ state.title }}</strong> · <small>{{ state.note }}</small></p>
          <p v-if="message && messageWhere === 'moves'" class="nc-outcome" :role="messageRefused ? 'alert' : 'status'">{{ message }}</p>
          <template v-if="resumeRows.length">
            <h4 class="mt-3">Moves to resume</h4>
            <p v-if="controls.session === false && controls.workload_access !== false" role="status">Open MOS NodeControl as an administrator on {{ nodeLabel(currentID) }} to reconnect the source. Check workload controls and refresh before resuming.</p>
            <div v-for="{ item, problem } in resumeRows" :key="'transfer-'+item.id" class="mt-2">
              <strong>{{ item.name }}</strong> · {{ movePhase(item.phase,item.kept_stopped) }} · to {{ nodeLabel(item.destination) }}
              <p v-if="!item.transaction" role="alert">The original transfer ID is unavailable. Update and refresh the source before resuming.</p>
              <template v-else-if="controls.unlocked && controls.session !== false && !httpsLink">
                <p v-if="problem" role="status" class="nc-resume-help">{{ problem }}</p>
                <v-btn :disabled="busy || !!problem" @click="resumeTransfer(item)">Resume interrupted move</v-btn>
              </template>
            </div>
          </template>
          <template v-if="movesRetained.length">
            <h4 class="mt-3">Completed moves with retained source data</h4>
            <div v-for="item in movesRetained" :key="'transfer-'+item.id" class="mt-2">
              <strong>{{ item.name }}</strong> · {{ movePhase(item.phase,item.kept_stopped) }} · to {{ nodeLabel(item.destination) }}
              <v-btn v-if="selected==='local' && controls.unlocked && !httpsLink"
                     :disabled="busy || !destinations.includes(item.destination)"
                     @click="submit({operation:'remove-retained',workload:item.id,transaction:item.transaction},item.name,false,item.destination)">Permanently delete retained source data</v-btn>
            </div>
          </template>
          <template v-if="movesCleaned.length">
            <h4 class="mt-3">Completed moves, source data deleted</h4>
            <div v-for="item in movesCleaned" :key="'transfer-'+item.id" class="mt-2">
              <strong>{{ item.name }}</strong> · {{ movePhase(item.phase,item.kept_stopped) }} · to {{ nodeLabel(item.destination) }}
            </div>
          </template>
          <template v-if="startFailures.length">
            <h4 class="mt-3">Workloads that did not start on {{ nodeLabel(currentID) }}</h4>
            <p>The last start by MOS NodeControl failed. Look on {{ nodeLabel(currentID) }} for the details.</p>
            <div v-for="item in startFailures" :key="'start-'+item.id" class="mt-2 nc-start-failure">
              <strong>{{ item.name }}</strong> ({{ kindWord(item.kind) }}) · {{ startFailure(item).words }}
              <div v-if="startFailure(item).where" class="text-caption"><code>{{ startFailure(item).where }}</code></div>
            </div>
          </template>
          <ReturnRoute v-if="sub === 'controls' && selected === 'local' && controls.unlocked && !httpsLink && controls.profiles.length"
            :key="'return-' + report.node_id" :local="report.node_id" :profiles="controls.profiles" :peers="peers"
            :label="nodeLabel" :admin="admin" :run="setup" :busy="busy" />
          <details v-if="selected==='local' && controls.unlocked && !httpsLink && controls.profiles.length" class="mt-2">
            <summary>Move memory and storage limits</summary>
            <p>Increase the figures saved on {{ nodeLabel(currentID) }} for a prepared workload. A move uses the figures approved on both servers. The memory figure sets no limit on the workload: it is what the destination's free-memory check asks for.</p>
            <label>Workload <select :value="limitProfile" @change="chooseLimits($event.target.value)">
              <option value="">Select workload</option><option v-for="p in controls.profiles" :key="p.id" :value="p.id">{{ p.name }} ({{ kindWord(p.kind) }})</option>
            </select></label>
            <template v-if="limitRecord">
              <label>Archive limit (MiB) <input v-model.number="newArchive" type="number" :min="limitRecord.archive_mib"/></label>
              <label>Expanded limit (MiB) <input v-model.number="newExpanded" type="number" :min="limitRecord.expanded_mib"/></label>
              <label v-if="limitRecord.memory_mib">Memory (MiB) <input v-model.number="newMemory" type="number" :min="limitRecord.memory_mib"/></label>
              <v-btn :disabled="busy || !limitsIncreased" @click="submit(limitFields(),limitRecord.name)">Save increased limits</v-btn>
            </template>
          </details>
          <template v-if="controls.unlocked && !httpsLink">
            <h4 class="mt-3">Maintenance and evacuation</h4>
            <v-btn :disabled="busy" @click="submit({ operation: controls.maintenance ? 'maintenance-off' : 'maintenance-on' })">{{ controls.maintenance ? 'Leave maintenance' : 'Enter maintenance' }}</v-btn>
            <div v-if="destinations.length" class="mt-2">
              <p>Only prepared LXC containers and Compose projects can move. Check what stays on this server before taking it offline.</p>
              <label>Evacuate to <select :value="evacuateTo" @change="evacuateTo = $event.target.value"><option disabled value="">Select destination</option>
                <option v-for="node in destinations" :key="node" :value="node">{{ nodeLabel(node) }}</option></select></label>
              <v-btn :disabled="!evacuateTo || busy" variant="text" @click="submit({operation:'preview-evacuation', destination: evacuateTo})">Preview evacuation</v-btn>
              <v-btn :disabled="!evacuateTo || busy" @click="submit({operation:'evacuate', destination: evacuateTo})">Evacuate eligible workloads<template v-if="evacuateTo"> from {{ nodeLabel(currentID) }} to {{ nodeLabel(evacuateTo) }}</template></v-btn>
            </div>
          </template>
        </template>
      </v-card-text>
    </v-card>
    <!-- Placement tags and rules (D-067): a rule only refuses a destination; it moves nothing. -->
    <v-card v-if="report.node_id && placement" :hidden="sub !== 'controls'" class="mt-4 nc-placement">
      <v-card-title>Placement tags</v-card-title>
      <v-card-text>
        <p>Tags say what a server has, such as ssd, gpu or ups. A workload's rule says which tags its destination needs and which it must avoid. A move or an evacuation to a server that does not meet the rule is refused before anything stops; nothing is ever moved because of a rule.</p>
        <p v-if="message && messageWhere === 'placement'" class="nc-outcome" :role="messageRefused ? 'alert' : 'status'">{{ message }}</p>
        <p v-if="placementStale" role="status">The latest read failed: these tags and rules are from {{ placementAt ? placementAt.toLocaleTimeString() : 'an earlier read' }}. A move still checks the destination's tags itself.</p>
        <p>Tags of {{ serverName }}: {{ tagsText(placement.tags) }}</p>
        <template v-if="!httpsLink">
          <label>Tags of {{ serverName }} (lower-case letters, digits and -, separated by commas) <input :value="tagsDraft" @input="tagsDraft = $event.target.value" placeholder="ssd, ups" /></label>
          <v-btn size="small" :disabled="busy" @click="saveTags">Save tags</v-btn>
        </template>
        <h4 class="mt-3">Tags of linked servers</h4>
        <ul><li v-for="row in peers" :key="row.peer.node_id">{{ nodeLabel(row.peer.node_id) }}: {{ Array.isArray(placement.servers?.[row.peer.node_id]) ? tagsText(placement.servers[row.peer.node_id]) : 'not reported (not answering, or an older MOS NodeControl)' }}</li></ul>
        <h4 class="mt-3">Workload rules on {{ serverName }}</h4>
        <ul v-if="ruleRows.length"><li v-for="[ref, rule] in ruleRows" :key="ref">{{ refWord(ref) }}: {{ ruleWords(rule) }}</li></ul>
        <p v-else>No workload has a rule.</p>
        <template v-if="!httpsLink">
          <label>Workload <select :value="ruleRef" @change="chooseRule($event.target.value)"><option value="" disabled>Select workload</option>
            <option v-for="item in ruleItems" :key="item.ref" :value="item.ref">{{ item.label }}</option></select></label>
          <label>Needs <input :value="needsDraft" @input="needsDraft = $event.target.value" placeholder="ssd" /></label>
          <label>Avoids <input :value="avoidDraft" @input="avoidDraft = $event.target.value" placeholder="" /></label>
          <v-btn size="small" :disabled="busy || !ruleRef" @click="saveRule">Save rule</v-btn>
        </template>
      </v-card-text>
    </v-card>

    <v-card v-if="report.node_id && report.resources" :hidden="sub !== 'alerts'" class="mt-4">
      <v-card-title>Notifications</v-card-title>
      <v-card-text><AlertsCard :query="query" :admin="admin" /></v-card-text>
    </v-card>
    <v-card v-if="showTasks" :hidden="sub !== 'tasks'" class="mt-4">
      <v-card-title>{{ $t('plugin_nodecontrol.tasks', { server: nodeLabel(currentID) }) }}</v-card-title>
      <v-card-text>
        <label>Server <select :value="selected" @change="selectNode($event.target.value)">
          <option value="local">{{ serverName }} (this server)</option>
          <option v-for="row in peers.filter(p => p.reachable)" :key="row.peer.node_id" :value="row.peer.node_id">{{ nodeLabel(row.peer.node_id) }}</option>
        </select></label>
        <p v-if="taskError" role="alert">Could not read tasks on {{ nodeLabel(currentID) }}: {{ taskError }}</p>
        <p v-else-if="!tasks.length">{{ $t('plugin_nodecontrol.empty_tasks', { server: nodeLabel(currentID) }) }}</p>
        <v-table v-else density="compact" class="nc-stack">
          <thead><tr><th>{{ $t('plugin_nodecontrol.operation') }}</th><th>{{ $t('plugin_nodecontrol.status') }}</th><th>{{ $t('plugin_nodecontrol.progress') }}</th><th>{{ $t('plugin_nodecontrol.last_updated') }}</th></tr></thead>
          <tbody><tr v-for="job in tasks" :key="job.id"><td :data-label="$t('plugin_nodecontrol.operation')"><v-btn variant="text" @click="inspectTask(job.id)">{{ taskWords(job, idName) }}</v-btn></td><td :data-label="$t('plugin_nodecontrol.status')" :class="{ 'nc-needs-resume': resumeMarked.has(job.id) }">{{ taskState(job, resumeMarked) }}</td><td :data-label="$t('plugin_nodecontrol.progress')"><template v-if="liveCopy?.id === job.id">{{ liveCopy.title }}</template><template v-else-if="['queued','running','succeeded'].includes(job.state) && Number.isFinite(job.progress)">{{ job.progress }}%</template><template v-else>{{ dash }}</template></td><td :data-label="$t('plugin_nodecontrol.last_updated')">{{ new Date(job.updated_at).toLocaleString() }}</td></tr></tbody>
        </v-table>
        <p v-if="detailError" role="status">Could not read the task detail on {{ nodeLabel(currentID) }}: {{ detailError }}</p>
        <div v-if="detail">
          <strong>{{ taskWords(detail, idName) }} · requested by {{ actorWord(detail.actor) }}</strong>
          <p v-if="resumeMarked.has(detail.id)" class="nc-needs-resume" role="status"><strong>{{ NEEDS_RESUME }}</strong> · {{ resumeNote(nodeLabel(currentID)) }}</p>
          <ul><li v-for="(event,i) in detail.events" :key="i">{{ event.time }} · <span v-for="(part,j) in namedParts(eventText(event.detail), idName)" :key="j" :title="part.title">{{ part.text }}</span></li></ul>
          <v-btn v-if="detail.state === 'queued' && !httpsLink" :disabled="busy" @click="submit({operation:'cancel',name:detail.id})">Cancel queued task</v-btn>
        </div>
        <p v-if="message && messageWhere === 'tasks'" class="nc-outcome" :role="messageRefused ? 'alert' : 'status'">{{ message }}</p>
      </v-card-text>
    </v-card>
    </div>
  </div>
</template>

<script setup>
import { administer, taskSubmitter } from './operator.js';
import { archiveProgress } from './transfer.js';
import { advancedDefaults, autoFields, backupWarning, canMove, confirmText, destinationChoices, eventText, kindWord, learned, movable, moveOutcome, namedParts, namedText, NEEDS_RESUME, operationWord, planFrom, refWord, resumeMarks, resumeNote, serverStates, sourceChanged, startFailure, summary, taskState, taskWords, toResume } from './moveplan.js';
import { computed, getCurrentInstance, nextTick, onBeforeUnmount, onMounted, ref, shallowRef, watch } from 'vue';
import ActivityView from './ActivityView.vue';
import AlertsCard from './AlertsCard.vue';
import { hintsNote, linkPhase, removedText, suggestionText } from './links.js';
import { parseTags, ruleWords, tagsText, withRule } from './tags.js';
import { suggestionLines } from './workloadusage.js';
import { allowWords, confirmTexts, remoteOutcome, runningCount } from './remote.js';
import { allowText, confirmText as deployConfirm, definitionProblem, resultText } from './deploy.js';
import { allowText as terminalAllowText, KEEP as TERMINAL_KEEP, resultText as terminalResult, runTitle } from './terminal.js';
import { createActivityStore, describe as describeActivity, notes as activityNotes } from './activity.js';
import ClusterView from './ClusterView.vue';
import NodeView from './NodeView.vue';
import VMCheck from './VMCheck.vue';
import DockerCheck from './DockerCheck.vue';
import NetworkLabels from './NetworkLabels.vue';
import LXCStorage from './LXCStorage.vue';
import StorageProtection from './StorageProtection.vue';
import HostPreparation from './HostPreparation.vue';
import ReturnRoute from './ReturnRoute.vue';
import { RANGES, createPoller, createStore, query, shownRange } from './metrics.js';
import { supportReport } from './support.js';
import { reportText, selectionPart, textOf } from './copytext.js';
import { autoLockChoices, autoLockLines, period } from './autolock.js';
import { pairingProgress, pairingReader, sameComparison, trackComparisons } from './pairing.js';

const POLL_INTERVAL = 10000;
const dash = '—';
const VERBS = { start: 'Start', stop: 'Stop', restart: 'Restart' };
// What a refused operation is called in its refusal ("Move web on nas-a was refused: …").
const REFUSED = { plan: 'Plan the move of', 'auto-move': 'Move', 'prepare-lxc': 'Prepare', 'prepare-compose': 'Prepare', preview: 'Check whether this move can run for',
  move: 'Move', 'preview-evacuation': 'Preview evacuation', evacuate: 'Evacuate eligible workloads', 'remove-retained': 'Permanently delete retained source data of',
  'increase-storage': 'Increase move limits for', 'maintenance-on': 'Enter maintenance', 'maintenance-off': 'Leave maintenance', cancel: 'Cancel task' };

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
const syncSummary = computed(() => {
  if (!report.value.node_id || peersError.value || !peers.value.length) return '';
  const ready = peers.value.filter(p => p.reachable && p.node?.workloads?.status === 'ok').length;
  const total = peers.value.length;
  if (ready === total && localWorkloads.value?.status === 'ok') {
    return `Inventory synchronized with ${ready} of ${total} linked servers.`;
  }
  const offline = peers.value.filter(p => !p.reachable).length;
  const incomplete = total - ready - offline;
  const states = [`Current linked server inventories: ${ready} of ${total}.`];
  if (offline) states.push(`${offline} offline.`);
  if (incomplete) states.push(`${incomplete} awaiting complete MOS inventory.`);
  if (localWorkloads.value?.status !== 'ok') states.push('Inventory on this server incomplete.');
  return states.join(' ');
});
const loading = ref(false);
const lastUpdated = ref(dash);
let timer = null;

// The page never talks to the agent directly: `query` (metrics.js) asks MOS
// to run `nodecontrol-ctl`, which reads the agent's local Unix socket.

// Views. The choice lives in this component and in localStorage; the host's
// router and address bar are never touched.
const TABS = [{ id: 'cluster', label: 'Cluster' }, { id: 'node', label: 'Server' }, { id: 'activity', label: 'Activity' }, { id: 'manage', label: 'Manage' }];
const remember = (key, value) => { try { globalThis.localStorage?.setItem?.('nodecontrol.' + key, value); } catch { /* storage unavailable */ } };
const recall = (key, allowed) => {
  let value = '';
  try { value = globalThis.localStorage?.getItem?.('nodecontrol.' + key) || ''; } catch { /* storage unavailable */ }
  return allowed(value) ? value : '';
};
const viewChoice = ref(recall('view', v => TABS.some(tab => tab.id === v)));
const viewClicked = ref(false);
// Cluster once this server has its identity; Manage while setup is
// unfinished, because that is where setup happens.
const view = computed(() => {
  if (!report.value.status) return viewChoice.value === 'manage' ? 'manage' : '';
  if (!report.value.node_id) return viewClicked.value ? viewChoice.value : 'manage';
  return viewChoice.value || 'cluster';
});
const range = ref(recall('range', v => v in RANGES) || '1h');
// What is remembered stays as chosen; what is shown falls back to 24 hours
// while no server offers it.
const shown = computed(() => shownRange(range.value, nodes.value));
const nodeChoice = ref(recall('node', v => /^[A-Za-z0-9-]{1,64}$/.test(v)));
const store = createStore();
const nodes = shallowRef([]);
const observedAt = ref(0);
const metricsReady = ref(true);
const metricsError = ref('');
const askedAt = {}; // resolution -> when it was last asked (long rings only)
const askMetrics = async res => {
  const cursor = store.cursors[res];
  nodes.value = store.apply(await query('metrics', 'cluster', '--res', res, ...(cursor ? ['--since', cursor] : [])), res);
  observedAt.value = store.observedAt;
  metricsReady.value = store.ready;
};
// Every 5 seconds while the page is visible and a dashboard view is open.
// The slower rings (1 minute, 5 minutes, 1 hour) change slowly, so the one
// the shown range needs is asked at most once a minute; the others not at all.
const askSlow = async () => {
  const res = RANGES[shown.value].res;
  if (res !== 'fine' && Date.now() - (askedAt[res] || 0) >= 60000) { await askMetrics(res); askedAt[res] = Date.now(); }
};
const poller = createPoller(async () => {
  try {
    await askSlow();
    await askMetrics('fine');
    // The first answers can reveal that a longer range is offered.
    await askSlow();
    metricsError.value = '';
  } catch (e) { metricsError.value = e.message; throw e; }
});
// The activity timeline: asked only while its view is open, every 20
// seconds, with the cursor of the previous answer so only new entries travel.
const activity = createActivityStore();
const activityServers = shallowRef([]);
const activityTick = ref(0);
const activityServer = ref('');
const activityGroup = ref('all');
const activityReady = ref(false);
const activityError = ref('');
const activityRows = computed(() => (activityTick.value, activity.rows({ server: activityServer.value, group: activityGroup.value })));
const activityPoller = createPoller(async () => {
  try {
    activityServers.value = activity.apply(await query('activity', 'cluster', ...(activity.cursor ? ['--since', activity.cursor] : [])));
    activityTick.value++;
    activityReady.value = true;
    activityError.value = '';
  } catch (e) { activityError.value = e.message; throw e; }
}, { interval: 20000, slow: 60000 });
// Names for key fingerprints, from what this page already knows.
const serverNames = computed(() => {
  const names = {};
  if (report.value.public_key_fingerprint) names[report.value.public_key_fingerprint] = report.value.hostname || 'this server';
  for (const row of peers.value) if (row.peer?.fingerprint && row.node?.hostname) names[row.peer.fingerprint] = row.node.hostname;
  // Server and workload IDs as names (OL-065 note 1); the ID stays as hover text.
  if (report.value.node_id && report.value.hostname) names[report.value.node_id] = report.value.hostname;
  for (const row of peers.value) if (row.peer?.node_id && row.node?.hostname) names[row.peer.node_id] = row.node.hostname;
  for (const p of controls.value?.profiles || []) if (p.id && p.name && !names[p.id]) names[p.id] = p.name;
  return names;
});
const syncPoller = () => {
  if (view.value === 'cluster' || view.value === 'node') poller.start(); else poller.stop();
  if (view.value === 'activity') activityPoller.start(); else activityPoller.stop();
};
const chooseView = id => {
  viewChoice.value = id; viewClicked.value = true; remember('view', id);
  syncPoller();
  if (id === 'manage') refresh();
};
const chooseRange = key => { range.value = key; remember('range', key); for (const res of Object.keys(askedAt)) askedAt[res] = 0; poller.now(); };
const openNode = id => { nodeChoice.value = id; remember('node', id); chooseView('node'); };
// From the Server view: Workloads, with the server being viewed as the source
// when it is this server or a linked server that answers.
const openWorkloads = id => {
  chooseView('manage'); chooseSub('workloads');
  const target = !id || id === report.value.node_id || id === 'local' ? 'local' : peers.value.some(p => p.peer.node_id === id && p.reachable) ? id : '';
  if (target && target !== selected.value) selectNode(target);
};
// From the Cluster view while this server is alone: Pairing.
const openPairing = () => { chooseView('manage'); chooseSub('pairing'); };
const inventoryByNode = computed(() => Object.fromEntries(inventories.value.map(source => [source.id, source.data])));
const workloadCounts = computed(() => Object.fromEntries(inventories.value.filter(source => source.data.status === 'ok' || source.data.items.length).map(source => [source.id, source.data.items.length])));
const hidden = () => globalThis.document?.visibilityState === 'hidden';

// Manage shows one section at a time. Like the view, the choice lives in
// this component and in localStorage, never in the host's address or router.
// A section is offered only while it has something to show.
const SUBS = [
  { id: 'pairing', label: 'Pairing', has: () => report.value.node_id },
  { id: 'node', label: 'This server', has: () => true },
  { id: 'peers', label: 'Linked servers', has: () => linkedRows.value.length || peersError.value || removal.value || (setupMessage.value && setupWhere.value === 'linked') },
  { id: 'workloads', label: 'Workloads', has: () => report.value.node_id || inventories.value.length },
  { id: 'controls', label: 'Moves', has: () => report.value.node_id },
  { id: 'alerts', label: 'Notifications', has: () => report.value.node_id && report.value.resources },
  { id: 'tasks', label: 'Tasks', has: () => showTasks.value },
];
const subChoice = ref(recall('manage', v => SUBS.some(tab => tab.id === v)));
const subClicked = ref(false);
const chooseSub = id => { subChoice.value = id; subClicked.value = true; remember('manage', id); };
// What is waiting in a section is counted on its tab, so it is noticed from
// any other section: pairing requests in either direction, moves to finish,
// tasks under way, warnings; a dot where a section holds an error.
const waiting = computed(() => {
  const requests = (net.value?.requests || []).filter(r => r.state === 'pending').length + (net.value?.outgoing || []).length;
  const moves = (controls.value?.profiles || []).filter(p => p.destination && !p.owner && !['transferred', 'cleaned'].includes(p.phase)).length;
  const running = tasks.value.filter(job => ['queued', 'running'].includes(job.state)).length;
  const plural = (n, one, many) => n === 1 ? one : many;
  return {
    pairing: { count: requests, note: plural(requests, 'pairing request waiting', 'pairing requests waiting') },
    node: { count: warnings.value.length, mark: !!report.value.error, note: warnings.value.length ? plural(warnings.value.length, 'warning', 'warnings') : 'has a message' },
    peers: { mark: !!peersError.value, note: 'has a message' },
    workloads: { mark: !!controlError.value, note: 'has a message' },
    controls: { count: moves, mark: !!controlError.value, note: moves ? plural(moves, 'move to finish', 'moves to finish') : 'has a message' },
    tasks: { count: running, mark: !!taskError.value || !!detailError.value, note: running ? plural(running, 'task under way', 'tasks under way') : 'has a message' },
  };
});
const subTabs = computed(() => SUBS.filter(tab => tab.has()).map(tab => ({ id: tab.id, label: tab.label, count: 0, mark: false, note: '', ...waiting.value[tab.id] })));
// Setup happens in the Set up this server card above the views; while it is
// unfinished Manage opens on This server, whatever was remembered, until a
// section is chosen by hand.
const sub = computed(() => {
  if (report.value.needs_pool_setup && !subClicked.value) return 'node';
  return subTabs.value.some(tab => tab.id === subChoice.value) ? subChoice.value : subTabs.value[0]?.id || 'node';
});
const pairingNotice = computed(() => {
  const asking = (net.value?.requests || []).filter(r => r.state === 'pending').map(r => r.hostname);
  if (!asking.length) return '';
  return asking.length === 1 ? `${asking[0]} wants to pair with this server.` : `${asking.length} servers want to pair with this server: ${asking.join(', ')}.`;
});

// The page as text (copytext.js). Copy report puts the view now on the
// screen on the clipboard; where the browser does not allow that (a page
// opened over plain HTTP), the text is shown in a box to copy by hand.
const pageRoot = shallowRef(null);
const copyNote = ref('');
const reportShown = ref('');
const copyReport = async () => {
  const tab = TABS.find(item => item.id === view.value);
  const section = view.value === 'manage' && subTabs.value.length > 1 ? SUBS.find(item => item.id === sub.value)?.label : '';
  const text = reportText(pageRoot.value, { view: [tab?.label, section].filter(Boolean).join(' · '),
    server: report.value.hostname || globalThis.location?.hostname, plugin: report.value.plugin_version, mos: report.value.mos_version });
  reportShown.value = '';
  try {
    await globalThis.navigator.clipboard.writeText(text);
    copyNote.value = `View copied (${text.split('\n').length} lines). Review private details before sharing.`;
  } catch {
    reportShown.value = text;
    copyNote.value = 'This browser did not allow copying here. Select the text below and copy it.';
  }
};
// Copying a selection made inside the plugin gives the same text form, so
// button names and states are in it whatever the browser does with buttons.
const copySelection = event => {
  const part = pageRoot.value && event?.clipboardData && selectionPart(pageRoot.value, globalThis.getSelection?.());
  if (!part) return;
  const text = textOf(pageRoot.value, part);
  if (!text) return;
  event.clipboardData.setData('text/plain', text);
  event.preventDefault();
};

const selected = ref('local');
const controls = ref(null);
const controlError = ref('');
const message = ref('');
// Where the last control operation's outcome is shown (see whereOf), and whether it was refused.
const messageWhere = ref('');
const messageRefused = ref(false);
const peerHost = ref('');
const setupMessage = ref('');
// Where the outcome of an administrator action is shown: 'setup', 'pairing', 'server' or 'linked'.
const setupWhere = ref('');
const net = ref(null);
const addressOptions = ref([]);
const chosenAddress = ref('');
const activeAddress = ref('');
const poolOptions=ref([]);
const chosenPool=ref('');
const filter = ref('');
const httpsLink = globalThis.location?.protocol === 'http:' ? globalThis.location.href.replace(/^http:/,'https:') : '';
// The name of this server, for text that names it.
const serverName = computed(() => report.value.hostname || globalThis.location?.hostname || 'this server');
// Who asked for a task: a linked server by name, or the console or administrator.
const actorWord = actor => ({ 'local-console': 'Console', administrator: 'Administrator' })[actor] || nodeLabel(actor);
const nodeLabel = id => {
  if (id===report.value.node_id) return report.value.hostname || globalThis.location?.hostname || id;
  const peer=peers.value.find(p=>p.peer.node_id===id);
  return peer?.node?.hostname || peer?.peer.endpoint || id;
};
// The name this page shows for a server or workload ID, or '' (OL-065).
const idName = id => {
  const server = nodeLabel(id);
  if (server && server !== id) return server;
  const profile = (controls.value?.profiles || []).find(p => p.id === id);
  return profile?.name || '';
};
const filtered = row => row.data.items.filter(item => [row.id,nodeLabel(row.id),item.name,item.kind,kindWord(item.kind),item.state,item.compose].join(' ').toLowerCase().includes(filter.value.trim().toLowerCase()));
const admin = (action, fields) => administer(query, action, fields);
const submitTask = taskSubmitter(query);
// One action at a time. A click that arrives while another action is still
// running is not sent, and the page says so (test-server note: a click that
// seemed to be ignored). The note goes when the next action is accepted.
const waitNote = ref('');
const notSent = () => { waitNote.value = 'Your last click was not sent: another action on this page was still running. Nothing was changed by that click. Choose it again.'; };
const setup = async (fn, where = 'pairing') => {
  if (busy.value) { notSent(); return; }
  waitNote.value = '';
  busy.value = true;
  setupWhere.value = where;
  try { await fn(); } catch(e) { setupMessage.value = e.message; }
  finally {busy.value = false;}
};
const discover = () => setup(async () => {
  if (report.value.needs_pool_setup) {
    poolOptions.value=await admin('pools');
    chosenPool.value=poolOptions.value.length===1 ? poolOptions.value[0] : '';
    setupMessage.value=poolOptions.value.length ? 'Select the pool this server should use for plugin storage.' : 'Mount an ext4 pool in MOS, then choose storage again.';
    return;
  }
  await admin('discover');
  setupMessage.value = 'Connected to MOS. Workload discovery is available.';
  if (!report.value.pool?.name) {
    poolOptions.value = await admin('pools');
    if (poolOptions.value.length===1) chosenPool.value=poolOptions.value[0];
    if (!poolOptions.value.length) setupMessage.value='Mount an ext4 pool in MOS, then connect again to choose plugin storage.';
  }
  await refresh();
}, report.value.needs_pool_setup ? 'setup' : 'server');
const savePool = () => setup(async () => {
  await admin('pool',{address:chosenPool.value}); poolOptions.value=[];
  setupMessage.value='Plugin storage saved. The agent is restarting. Connect your MOS session again when this server shows Healthy under Manage → This server.';
}, report.value.needs_pool_setup ? 'setup' : 'server');
const saveAddress = (where = 'server') => setup(async () => {
  await admin('address',{address:chosenAddress.value});
  activeAddress.value = chosenAddress.value;
  setupMessage.value = 'Cluster address saved. Other servers on this network appear under Manage → Pairing within a minute.';
  await loadNetwork();
}, where);
// Discovery includes local comparison codes alongside unverified names.
// Keep these readings on the secure page and expire them independently
// of the general status refresh.
const pairTargets = ref([]);
const networkProblem = ref('');
const pairingSteps = ['Choose servers', 'Compare codes', 'Check links'];
const compared = ref([]);
const linkReading = ref(0);
const progress = computed(() => pairingProgress(compared.value,net.value,peers.value,linkReading.value,!!peersError.value));
const sameTarget = (a,b) => a.fingerprint===b.fingerprint && a.endpoint===b.endpoint && a.hostname===b.hostname;
const pairChosen = row => pairTargets.value.some(item => sameTarget(item,row));
const choosePair = ({fingerprint,endpoint,hostname},checked) => {
  const remaining = pairTargets.value.filter(item => item.fingerprint!==fingerprint);
  if (checked) remaining.push({fingerprint,endpoint,hostname});
  pairTargets.value = remaining;
};
const applyNetwork = state => {
  if (net.value && !state.pairing_locked && (net.value.pairing_locked || state.pairing_until !== net.value.pairing_until)) {
    compared.value = [];
    pairTargets.value = [];
  }
  // Clear the whole selection if a reviewed identity changes. Never select a
  // server just because it appeared during a refresh or reused an address.
  if (state.pairing_locked || pairTargets.value.some(item => !state.servers.some(row => row.state==='not_paired' && sameTarget(item,row)))) {
    pairTargets.value = [];
  }
  networkProblem.value = '';
  compared.value = trackComparisons(compared.value,state,linkReading.value);
  net.value = state;
  addressOptions.value = state.choices || [];
  if (!addressOptions.value.includes(chosenAddress.value)) {
    chosenAddress.value = state.cluster_address || addressOptions.value.find(ip => ip === globalThis.location?.hostname + ':9443') ||
      (addressOptions.value.length === 1 ? addressOptions.value[0] : '');
  }
};
let disposed = false;
const pairing = pairingReader({
  read: async (...extra) => {
    if (!httpsLink) return query('discovered', ...extra);
    const { servers } = await query('discovered', 'servers');
    return { servers, requests: [], outgoing: [], events: [], scan: {}, discovery: {} };
  },
  apply: applyNetwork,
  available: () => !disposed && !hidden() && !!report.value.node_id && view.value === 'manage',
  clear: message => {
    net.value = null;
    pairTargets.value = [];
    networkProblem.value = message;
  },
});
const loadNetwork = pairing.load;
watch([view, () => report.value.node_id], () => {
  pairing.reset();
  compared.value = [];
}, { flush: 'sync' });
const refreshServers = () => setup(async () => {
  if (!await loadNetwork('refresh')) return;
  await new Promise(resolve => setTimeout(resolve, 1500));
  if (!await loadNetwork()) return;
  setupMessage.value = net.value?.servers.length ? '' : 'No servers answered. If you expected one, choose Scan network, or use Pair by address.';
});
const scanNetwork = () => setup(async () => {
  await admin('scan');
  setupMessage.value = 'Scanning this network for MOS NodeControl servers. This takes up to a minute; servers appear in the list as they answer.';
  await loadNetwork();
});
// The request then shows under "Waiting for approval" with its code.
const pairWith = row => setup(async () => {
  if (!pairing.current() || net.value?.pairing_locked) return;
  await admin('pair',{pin:row.fingerprint,endpoint:row.endpoint});
  setupMessage.value = '';
  await loadNetwork();
});
// A setup step is left: plugin storage, or a choice between several LAN addresses.
const addressNeeded = computed(() => !!report.value.node_id && !!net.value && !activeAddress.value && addressOptions.value.length > 0);
const setupNeeded = computed(() => !!report.value.needs_pool_setup || addressNeeded.value);
const unpaired = computed(() => (net.value?.servers || []).filter(row => row.state==='not_paired'));
const pairSelected = () => setup(async () => {
  if (!pairing.current() || !pairTargets.value.length || net.value?.pairing_locked) return;
  const result = await admin('pair-selected',{targets:pairTargets.value});
  pairTargets.value = [];
  const failed = result.failed || [];
  setupMessage.value = failed.length
    ? `Asked ${result.requested.length} server${result.requested.length===1?'':'s'}. Not asked: ${failed.map(f => `${f.hostname} at ${f.endpoint} (${f.error})`).join('; ')}`
    : '';
  await loadNetwork();
});
const setLock = on => setup(async () => {
  if (on) pairing.reset('Closing pairing…');
  try { await admin(on ? 'pair-lock' : 'pair-unlock',{}); }
  catch (e) { pairing.reset('Could not confirm the pairing lock.'); throw e; }
  setupMessage.value = '';
  await loadNetwork();
  await readAutoLock();
});
// The automatic pairing lock: the agent reports it in the status answer.
const autoLockMinutes = computed(() => report.value.pairing_auto_lock?.minutes || 0);
const windowMinutes = computed(() => net.value?.pairing_window_minutes || 0);
const autoLockOptions = computed(() => autoLockChoices(report.value.pairing_auto_lock, windowMinutes.value));
const autoLockText = computed(() => autoLockLines(report.value.pairing_auto_lock, !!net.value?.pairing_locked, undefined, windowMinutes.value));
const readAutoLock = async () => { report.value = { ...report.value, pairing_auto_lock: (await query('status')).pairing_auto_lock }; };
// The list is drawn again after every try, so that after a refusal it shows
// the period in force and not the one that was picked.
const autoLockDrawn = ref(0);
const setAutoLock = minutes => setup(async () => {
  try {
    await admin('pair-autolock',{minutes:Number(minutes)});
    setupMessage.value = windowMinutes.value
      ? 'Pairing still closes after ' + period(windowMinutes.value) + ' at most.'
      : Number(minutes) ? `Pairing will lock itself ${period(Number(minutes))} from now, or that long after a later pairing or unlock.` : 'Pairing no longer locks itself.';
    await readAutoLock();
  } finally { autoLockDrawn.value++; }
});
const pairByAddress = () => setup(async () => {
  if (!pairing.current() || net.value?.pairing_locked) return;
  await admin('pair',{address:peerHost.value});
  setupMessage.value = '';
  peerHost.value = '';
  await loadNetwork();
});
const answer = (action, item) => setup(async () => {
  if (action === 'pair-approve') {
    const visit = reviewStep;
    const match = () => visit === reviewStep && sub.value === 'pairing' && pairing.current() && !net.value?.pairing_locked &&
      net.value?.requests.some(fresh => sameComparison(item, fresh));
    if (!match() || !await loadNetwork() || !match()) {
      setupMessage.value = 'Approval was not sent. Check the current request and compare the codes again.';
      return;
    }
  }
  await admin(action,{id:item.id});
  setupMessage.value = {
    'pair-approve':`Approved ${item.hostname}. Check the link after both servers finish.`,
    'pair-decline':`Declined ${item.hostname}. Nothing was changed.`,
    'pair-cancel':`Cancelled the request to ${item.hostname}. Nothing was changed.`,
  }[action];
  await loadNetwork();
  await refresh();
});
const serverState = row => ({
  paired:'Linked',
  waiting:'Waiting for approval',
  requested:'Wants to pair. See Pairing requests.',
  key_changed:'Key changed: do not pair. If this server was reinstalled, remove its old entry under Linked servers and wait two minutes.',
  clock:`Clock differs from ${row.hostname}: set the date and time on both servers, then choose Refresh servers`,
  incompatible:'Incompatible version: update MOS NodeControl on both servers',
})[row.state] || row.state;
const timeLeft = seconds => seconds >= 60 ? `${Math.ceil(seconds/60)} min left` : `${seconds} s left`;
const recentEvents = computed(() => (net.value?.events || []).slice(-4).reverse());
const discoveryNote = computed(() => {
  const state = net.value;
  if (!state) return '';
  if (state.pairing_locked) return 'Public announcements and scans are paused. Unlock pairing on both servers to add a link.';
  if (state.scan.running) return 'Scanning this network…';
  const fallback = ' Choose Scan network, or use Pair by address.';
  if (state.discovery.state === 'disabled') return 'Automatic discovery is turned off in this server’s settings.' + fallback;
  if (state.discovery.state === 'error') return `Automatic discovery could not start (${state.discovery.error}).` + fallback;
  if (state.discovery.state === 'unavailable') return 'Automatic discovery needs an IPv4 cluster address. Use Pair by address.';
  if (state.servers.length && !unlinked.value.length) return 'Every server found on this network is linked to this server. They are listed under Linked servers.';
  if (state.servers.length) return '';
  return 'No other servers found yet. A server appears here within a minute of starting MOS NodeControl 0.9.9 or later. If one is missing, your network may block discovery: choose Scan network, or use Pair by address.';
});
const viaLabel = pin => {
  const via = peers.value.find(p => p.peer.fingerprint === pin);
  return via ? nodeLabel(via.peer.node_id) : 'a server that is no longer linked';
};
// The registry entry behind a discovered linked server, for Remove link when
// the saved list could not be read.
const linkOf = row => peers.value.find(p => p.peer.fingerprint === row.fingerprint)?.peer || { node_id: row.node_id, fingerprint: row.fingerprint, endpoint: row.endpoint };
const shortKey = pin => /^[0-9a-f]{64}$/.test(pin || '') ? `${pin.slice(0, 8)}…${pin.slice(-4)}` : dash;
const clock = value => {
  const time = new Date(typeof value === 'number' ? value * 1000 : value || NaN);
  return Number.isNaN(time.getTime()) || time.getTime() <= 0 ? dash : time.toLocaleString();
};
// Servers on this network that are not linked to this one.
const unlinked = computed(() => (net.value?.servers || []).filter(row => row.state !== 'paired'));
// Linked servers: one row per saved link, with what discovery adds (address,
// plugin version). A discovered server that says it is linked but is missing
// from the saved list read just now (that read failed) is listed too, so its
// link can still be removed.
const linkedRows = computed(() => {
  const found = new Map((net.value?.servers || []).map(row => [row.fingerprint, row]));
  const rows = peers.value.map(row => {
    const seen = found.get(row.peer.fingerprint);
    return { fingerprint: row.peer.fingerprint, link: row.peer, name: nodeLabel(row.peer.node_id), id: row.peer.node_id, via: row.peer.introduced_by,
      status: row.reachable ? t('plugin_nodecontrol.status_' + row.node?.status) : t('plugin_nodecontrol.offline'), address: row.peer.endpoint || seen?.endpoint,
      plugin: seen?.plugin_version || row.node?.plugin_version, node: row.node, added: row.peer.added, lastSeen: row.last_seen };
  });
  for (const seen of found.values()) {
    if (seen.state !== 'paired' || rows.some(row => row.fingerprint === seen.fingerprint)) continue;
    rows.push({ fingerprint: seen.fingerprint, link: linkOf(seen), name: seen.hostname, id: seen.node_id, status: 'Linked (not in the saved list read just now)',
      address: seen.endpoint, plugin: seen.plugin_version });
  }
  return rows;
});
// A fresh local administrator review is required for each change. These
// rows stay in memory and never enter the dashboard or support reports.
const accessRows = ref([]);
const accessDraft = ref(null);
const accessChoices = [
  { key: 'inventory', name: 'Inventory', label: 'Inventory, metrics, activity, tasks, storage and linked server details' },
  { key: 'workloads', name: 'Workloads', label: 'Start, stop, restart, prepare and move workloads, including maintenance mode' },
  { key: 'maintenance', name: 'Host maintenance', label: 'Request host restarts, shutdowns and plugin updates' },
  { key: 'deploy', name: 'Compose deployment', label: 'Deploy new Compose projects' },
  { key: 'terminal', name: 'Terminal', label: 'Run the listed read-only terminal commands' },
];
const accessText = allow => accessChoices.filter(c => allow[c.key]).map(c => c.name).join(', ') || 'Health summary only';
const loadAccess = async (action, fields) => {
  accessRows.value = [];
  accessDraft.value = null;
  const rows = await admin(action, fields);
  if (!Array.isArray(rows)) throw new Error('Permissions could not be read. Review them again on this server.');
  accessRows.value = rows;
};
const reviewAccess = () => setup(async () => {
  await loadAccess('access-list');
  setupMessage.value = 'Current inbound permissions on ' + serverName.value + '.';
}, 'linked');
const editAccess = entry => { accessDraft.value = { ...entry, allow: { ...entry.allow } }; };
const chooseAccess = (key, value) => {
  const allow = accessDraft.value.allow;
  if (key !== 'inventory' && !allow.inventory) return;
  allow[key] = value;
  if (!allow.inventory) for (const c of accessChoices) allow[c.key] = false;
};
const accessChanged = entry => accessChoices.some(c => accessDraft.value.allow[c.key] !== entry.allow[c.key]);
const saveAccess = () => setup(async () => {
  const draft = accessDraft.value;
  if (!draft) return;
  const name = nodeLabel(draft.node_id);
  const next = accessText(draft.allow);
  if (!globalThis.confirm(`Change access for ${name} on ${serverName.value}?\n\nKey fingerprint ${draft.fingerprint}\nNew access · ${next}\n\nExisting tasks may pause at their next permission check.`)) return;
  await loadAccess('access-set', { access: draft });
  setupMessage.value = `Saved permissions for ${name} on ${serverName.value}. ${next}.`;
}, 'linked');
const suspendAccess = () => setup(async () => {
  if (!globalThis.confirm(`Suspend remote control of ${serverName.value} for all linked servers?\n\nThis clears workload, host maintenance, Compose deployment and terminal permissions. Inventory access stays as it is. Actions already handed to MOS may finish. Interrupted moves may need administrator recovery.`)) return;
  await loadAccess('access-suspend');
  setupMessage.value = 'Remote control suspended. Review each link to grant access again.';
}, 'linked');
const toggleWrite = () => setup(async () => {
  const lock = controls.value.unlocked;
  if (!lock && !globalThis.confirm(`Allow administrators and authorized linked servers to control workloads on ${serverName.value} using your current MOS session?\n\n${serverName.value} remembers this choice until you choose Lock workload controls. Workload controls come back on when an administrator opens this page after a restart. Review permissions under Linked servers to choose which servers may act.`)) return;
  autoNote.value = '';
  await admin(lock ? 'lock' : 'enable');
  await refresh();
  setupMessage.value = `Workload controls ${lock ? 'locked' : 'enabled'} on ${serverName.value}.`;
}, 'server');
// Workload controls come back by themselves (D-081). The agent saves the
// administrator's choice when controls are enabled and clears it on Lock;
// the session itself lives only in the agent's memory and is gone after an
// agent restart or when MOS's login expires. When an administrator opens
// this page and the agent holds no session, the page hands it over again
// (Connect MOS session) and, if the saved choice is on, enables workload
// controls without asking again: the consent was given when the choice was
// saved. One try per page load, and one more each time the agent restarted
// or lost the session; never in a hidden tab, during first setup, over
// plain HTTP or while another action runs. A failure (not an administrator,
// MOS login expired) only shows the line below; the agent refuses an
// automatic enable once the choice is off, whatever this page does.
const autoNote = ref('');
const autoFailed = ref(false);
let autoTried = false, autoStarted = '', autoWasReady = false;
const autoConnect = async () => {
  const r = report.value, wc = r.workload_controls;
  if (!wc || !r.node_id || r.needs_pool_setup || !r.pool?.name || !['ok', 'degraded'].includes(r.status) || httpsLink) return;
  if (r.started_at !== autoStarted) { autoStarted = r.started_at; autoTried = false; }
  if (wc.session && (!wc.wanted || wc.unlocked)) { autoWasReady = true; return; }
  if (autoWasReady) { autoWasReady = false; autoTried = false; }
  if (autoTried || hidden() || busy.value) return;
  autoTried = true;
  busy.value = true;
  let enabled = false;
  try {
    if (!wc.session) await admin('discover');
    if (wc.wanted && !wc.unlocked) { await admin('enable', { auto: true }); enabled = true; }
    autoFailed.value = false;
    autoNote.value = enabled ? `Workload controls on ${serverName.value} came back on by themselves when this page opened.` : 'Connected to MOS by itself when this page opened.';
  } catch {
    autoFailed.value = true;
    autoNote.value = '';
  } finally { busy.value = false; }
  await refresh();
};
const keepOnText = computed(() => {
  const wc = report.value.workload_controls;
  if (!wc || report.value.needs_pool_setup) return '';
  if (wc.wanted && !wc.unlocked && !busy.value && (autoFailed.value || httpsLink)) return `Workload controls are on for ${serverName.value}, but they wait for an administrator to open this page.`;
  return autoNote.value && wc.session ? autoNote.value : '';
});
// Removing a link affects this server and the one named, nothing else; with
// the box ticked the other linked servers get a suggestion (D-066).
const tellOthers = ref(false);
const removal = shallowRef(null);
const removalPanel = ref(null);
let reviewStep = 0;
const removeNode = (peer, name) => setup(async () => {
  const step = ++reviewStep;
  removal.value = null;
  setupMessage.value = '';
  const here = serverName.value, there = name || peer.endpoint;
  const fields = { pin: peer.fingerprint, id: peer.node_id, ...(tellOthers.value ? { tell: true } : {}) };
  const facts = await admin('removal-review', fields);
  if (step !== reviewStep) return;
  if (!fields.id || !facts?.review?.review_id || facts.node_id !== fields.id || facts.fingerprint !== fields.pin ||
      !facts.allow || ![facts.tasks, facts.profiles, facts.notify].every(Array.isArray)) {
    throw new Error('This link could not be reviewed. Refresh the page and check both servers.');
  }
  removal.value = { here, there, address: peer.endpoint, facts, fields };
  await nextTick();
  removalPanel.value?.focus?.();
}, 'linked');
const confirmRemoval = () => setup(async () => {
  const seen = removal.value;
  if (!seen) return;
  removal.value = null;
  const result = await admin('remove', { ...seen.fields, removal_review: seen.facts.review.review_id });
  if (result?.local !== true) throw new Error('Local removal could not be confirmed. Check both servers.');
  accessRows.value = [];
  accessDraft.value = null;
  setupMessage.value = removedText(result, seen.here, seen.there, seen.fields.tell, nodeLabel);
  await refresh();
}, 'linked');
// Wake-on-LAN (D-071): offered for a linked server that has not answered
// for a minute; "sent", never "woken", until it answers.
const wakeable = row => {
  const seen = peers.value.find(p => p.peer.node_id === row.id);
  if (!seen || seen.reachable) return false;
  return !seen.last_seen || Date.now() - new Date(seen.last_seen).getTime() >= 60000;
};
const learnWake = () => setup(async () => {
  await admin('link-hints', {});
  setupMessage.value = 'Wake addresses asked from the linked servers that answer. Wake works for a server once its address is known here and it has not answered for a minute.';
}, 'linked');
const wakeNode = row => setup(async () => {
  await admin('wake', { id: row.id });
  setupMessage.value = `Wake packet sent to ${row.name}. It counts as awake only when it answers again; MOS starts its workloads as at any boot.`;
}, 'linked');
// Remote maintenance (D-069).
const remoteAllow = ref(null);
const allowDraft = ref({ update: false, restart: false, shutdown: false });
// The ticks are copied from the saved setting only on the first read, after
// a Save, or when the saved setting changed: the 10-second refresh must not
// undo a tick that is not saved yet.
const readRemote = async (reset = false) => {
  try {
    const saved = await query('remote');
    const changed = JSON.stringify(saved) !== JSON.stringify(remoteAllow.value);
    remoteAllow.value = saved;
    if (reset || changed) allowDraft.value = { ...saved };
  } catch { /* keep the last answer and the unsaved ticks */ }
};
const saveAllow = () => setup(async () => {
  await admin('remote-allow', { allow: { ...allowDraft.value } });
  await readRemote(true);
  setupMessage.value = 'Saved. ' + allowWords(remoteAllow.value);
}, 'server');
const remoteNode = ref('');
const remoteTargets = computed(() => linkedRows.value.filter(row => row.id && row.node));
const remoteRow = computed(() => remoteTargets.value.find(row => row.id === remoteNode.value) || null);
// A server that accepted an action is not offered another for two minutes
// (it takes one at a time and acts 10 seconds later). The times are kept in
// this browser, so a reload does not offer it again.
const ASKED_KEY = 'nodecontrol.remoteAsked';
const readAsked = () => {
  try {
    const kept = JSON.parse(globalThis.localStorage?.getItem(ASKED_KEY) || '{}');
    return Object.fromEntries(Object.entries(kept).filter(([, at]) => typeof at === 'number' && Date.now() - at < 120000));
  } catch { return {}; }
};
const remoteAsked = ref(readAsked());
const askedRecently = id => Date.now() - (remoteAsked.value[id] || 0) < 120000;
const noteAsked = (id, answer) => {
  if (!answer || !answer.accepted) return;
  remoteAsked.value = { ...readAsked(), ...remoteAsked.value, [id]: Date.now() };
  try { globalThis.localStorage?.setItem(ASKED_KEY, JSON.stringify(remoteAsked.value)); } catch { /* storage unavailable: this page still remembers */ }
};
const sendRemote = action => setup(async () => {
  const row = remoteRow.value;
  if (!row) return;
  const running = runningCount(row.node), version = report.value.plugin_version;
  for (const question of confirmTexts(action, row.name, running, version)) if (!globalThis.confirm(question)) return;
  const answer = await admin('remote-send', { remote: { node: row.id, action, version: action === 'update' ? version : '', running } });
  noteAsked(row.id, answer);
  setupMessage.value = remoteOutcome(answer, row.name);
}, 'linked');
// Cluster terminal (D-074).
const terminalState = ref(null);
const terminalDraft = ref(false);
const terminalCommand = ref('status');
const terminalTarget = ref('');
const terminalRuns = ref([]);
const readTerminal = async () => {
  try {
    const got = await query('terminal');
    const was = terminalState.value;
    terminalState.value = got && typeof got.allowed === 'boolean' && Array.isArray(got.commands) ? got : null;
    if (terminalState.value && (!was || was.allowed !== got.allowed)) terminalDraft.value = got.allowed;
  } catch { terminalState.value = null; }
};
const saveTerminalAllow = () => setup(async () => {
  await admin('terminal-allow', { on: terminalDraft.value });
  terminalState.value = null;
  await readTerminal();
  setupMessage.value = 'Saved. ' + terminalAllowText(terminalState.value?.allowed);
}, 'server');
const runTerminal = () => setup(async () => {
  const command = terminalCommand.value, target = terminalTarget.value;
  const results = await admin('terminal', { terminal: command, nodes: target ? [target] : [] });
  const title = runTitle(command, target ? nodeLabel(target) : 'all linked servers');
  terminalRuns.value = [{ at: Date.now() + Math.random(), title, results: Array.isArray(results) ? results : [] }, ...terminalRuns.value].slice(0, TERMINAL_KEEP);
}, 'linked');
// Compose deploys (D-073).
const deployState = ref(null);
const deployDraft = ref(false);
const deployName = ref('');
const deployYAML = ref('');
const deployNodes = ref([]);
const deployStart = ref(false);
const readDeploy = async () => {
  try {
    const was = deployState.value;
    const got = await query('deploy');
    deployState.value = got && typeof got.allowed === 'boolean' ? { ...got, waiting: got.waiting || [], results: got.results || [] } : null;
    if (!deployState.value) return;
    if (!was || was.allowed !== deployState.value.allowed) deployDraft.value = deployState.value.allowed;
  } catch { deployState.value = null; }
};
const toggleDeployNode = (id, on) => { deployNodes.value = on ? [...new Set([...deployNodes.value, id])] : deployNodes.value.filter(n => n !== id); };
const saveDeployAllow = () => setup(async () => {
  await admin('deploy-allow', { on: deployDraft.value });
  deployState.value = null;
  await readDeploy();
  setupMessage.value = 'Saved. ' + allowText(deployState.value?.allowed);
}, 'server');
const sendDeploy = () => setup(async () => {
  const problem = definitionProblem(deployName.value, deployYAML.value, deployNodes.value);
  if (problem) throw new Error(problem);
  const names = deployNodes.value.map(id => nodeLabel(id));
  if (!globalThis.confirm(deployConfirm(deployName.value, names, deployStart.value))) return;
  await admin('deploy-send', { deploy: { nodes: [...deployNodes.value], name: deployName.value, yaml: deployYAML.value, start: deployStart.value } });
  await readDeploy();
  setupMessage.value = `Sending ${deployName.value} to ${names.join(', ')}. The answers appear below as each server finishes (MOS downloads the images first).`;
}, 'linked');
// The rolling update's step 2 (D-070): item 9's update, asked twice.
const rollingUpdate = async (id, version) => {
  const row = peers.value.find(p => p.peer.node_id === id);
  if (!row) throw new Error('That server is not linked to this one.');
  const name = nodeLabel(id), running = runningCount(row.node);
  for (const question of confirmTexts('update', name, running, version)) if (!globalThis.confirm(question)) return 'Nothing sent.';
  const answer = await admin('remote-send', { remote: { node: id, action: 'update', version, running } });
  noteAsked(id, answer);
  return { text: remoteOutcome(answer, name), accepted: !!answer?.accepted };
};
// Placement tags and rules (D-067).
const placement = ref(null);
const tagsDraft = ref('');
const ruleRef = ref('');
const needsDraft = ref('');
const avoidDraft = ref('');
// When a read fails the last answer is kept, with the time it was read.
const placementAt = ref(null);
const placementStale = ref(false);
const readPlacement = async () => {
  try {
    const first = !placement.value;
    placement.value = await query('placement');
    placementAt.value = new Date();
    placementStale.value = false;
    if (first) tagsDraft.value = (placement.value.tags || []).join(', ');
  } catch { if (placement.value) placementStale.value = true; }
};
const ruleRows = computed(() => Object.entries(placement.value?.rules || {}).sort(([a], [b]) => a.localeCompare(b)));
const ruleItems = computed(() => movable(localWorkloads.value?.items || []).map(item => ({ ref: item.kind + '/' + item.name, label: item.label })));
const chooseRule = ref_ => {
  ruleRef.value = ref_;
  const rule = placement.value?.rules?.[ref_] || {};
  needsDraft.value = (rule.needs || []).join(', ');
  avoidDraft.value = (rule.avoid || []).join(', ');
};
const placementSetup = fn => setup(async () => {
  try { await fn(); messageRefused.value = false; } catch (e) { message.value = e.message; messageRefused.value = true; }
  messageWhere.value = 'placement';
  await readPlacement();
});
const saveTags = () => placementSetup(async () => {
  const result = await admin('tags-set', { tags: parseTags(tagsDraft.value) });
  tagsDraft.value = (result.tags || []).join(', ');
  message.value = `Tags of ${serverName.value} saved: ${tagsText(result.tags)}.`;
});
const saveRule = () => placementSetup(async () => {
  const result = await admin('rule-set', { ref: ruleRef.value, needs: parseTags(needsDraft.value), avoid: parseTags(avoidDraft.value) });
  message.value = `Rule for ${refWord(ruleRef.value)} saved: ${ruleWords(result)}.`;
});
// Hints: servers the linked servers are linked to (D-066).
const hints = ref([]);
const hintsShown = ref('');
const askHints = () => setup(async () => {
  const result = await admin('link-hints',{});
  hints.value = result.hints || [];
  hintsShown.value = hintsNote(result, nodeLabel);
});
// Removal suggestions waiting here, read with the other Manage data.
const suggestions = ref([]);
const readSuggestions = async () => {
  try { suggestions.value = (await query('suggestions'))?.suggestions || []; } catch { suggestions.value = []; }
};
const removeSuggested = item => removeNode({ node_id: item.node_id, fingerprint: item.fingerprint, endpoint: peers.value.find(p => p.peer.fingerprint === item.fingerprint)?.peer.endpoint }, nodeLabel(item.node_id));
const dismissSuggestion = item => setup(async () => {
  await admin('suggestion-dismiss',{id:item.id});
  setupMessage.value = `Suggestion dismissed. ${nodeLabel(item.node_id)} stays linked to ${serverName.value}.`;
  await readSuggestions();
}, 'linked');
const busy = ref(false);
const destination = ref('');
const evacuateTo = ref('');
const prepareName=ref('');
const targetName=ref('');
const composeName=ref('');
const bindDirectory=ref('');
const memoryMiB=ref(512);
const archiveMiB=ref(2048);
const expandedMiB=ref(4096);
const validBudgets=computed(()=>[memoryMiB.value,archiveMiB.value,expandedMiB.value].every(n=>Number.isSafeInteger(n)&&n>0&&n<=2**30));
const detail = ref(null);
const detailError = ref('');
// Move a workload (OL-059): automatic mode plans, then runs the three steps as one task.
const moveMode = ref('automatic');
const moveKey = ref('');
const moveDestination = ref('');
const moveBind = ref('');
const memoryAnswer = ref(null);
const planTask = ref('');
const reviewNow = ref(Date.now());
const destinationState = ref({});
const currentID = computed(() => selected.value === 'local' ? report.value.node_id : selected.value);
// The agent reports its start decision as profile.owner. Match the same
// Compose names as the agent, including Docker's name on a boot without labels.
// The server still checks every request independently.
const deniedStarts = computed(() => {
  const refs = new Set();
  for (const p of controls.value?.profiles || []) {
    if (p.owner !== false) continue;
    refs.add(p.kind + '/' + p.name);
    if (p.kind === 'compose') refs.add('project/compose_' + p.name);
  }
  return refs;
});
const startDenied = item => {
  const refs = deniedStarts.value;
  if (item.kind !== 'docker' || !item.compose) return refs.has(item.kind + '/' + item.name);
  return refs.has('compose/' + item.compose) || refs.has('project/' + item.compose);
};
const actionItems = computed(() => {
  const inventory = inventories.value.find(row => row.live && row.id === currentID.value);
  const rows = new Map();
  for (const item of inventory?.data.items || []) {
    if (!startDenied(item)) rows.set(item.kind + '/' + item.name, item);
  }
  return Array.from(rows.values());
});
const movableItems = computed(() => movable(actionItems.value));
const moveItem = computed(() => movableItems.value.find(item => item.kind+'/'+item.name === moveKey.value));
const moveTargets = computed(() => [report.value.node_id, ...peers.value.map(p => p.peer.node_id)].filter(id => id && id !== currentID.value));
const moveChoices = computed(() => {
  const choices = destinationChoices(moveTargets.value,
    id => id === report.value.node_id || !!peers.value.find(p => p.peer.node_id === id)?.reachable, destinationState.value, nodeLabel);
  // Rules are kept on the server that owns the workload: shown here for this server's own workloads.
  return selected.value === 'local' && placement.value ? withRule(choices, placement.value.rules?.[moveKey.value], placement.value.servers) : choices;
});
const moveChoice = computed(() => moveChoices.value.find(choice => choice.id === moveDestination.value));
// The plan stays on screen after the task detail moves on to the move itself.
const movePlan = ref(null);
const checkingMove = ref(false);
const sendingMove = ref(false);
const submittedMove = ref(null);
const moveStarted = computed(() => submittedMove.value?.plan || '');
watch(currentID, () => { submittedMove.value = null; }, { flush: 'sync' });
const acceptPlan = value => {
  if (!planTask.value || value?.id !== planTask.value) return;
  const plan = planFrom(value);
  if (!plan) {
    movePlan.value = null;
    return;
  }
  // A blank folder lets the server supply the saved mapping for a return move.
  if (plan.kind + '/' + plan.name !== moveKey.value || plan.destination !== moveDestination.value ||
      (moveBind.value && plan.bind_directory !== moveBind.value)) {
    invalidatePlan();
    messageWhere.value = 'auto';
    messageRefused.value = true;
    message.value = 'The returned plan does not match the current selection. Plan the move again.';
    return;
  }
  reviewNow.value = Date.now();
  movePlan.value = plan;
};
watch(detail, acceptPlan);
const planView = computed(() => summary(movePlan.value, nodeLabel, nodeLabel(currentID.value)));
const suggested = computed(() => suggestionLines(movePlan.value, nodeLabel));
const planWaiting = computed(() => {
  if (!planTask.value || movePlan.value) return '';
  if (detail.value?.id !== planTask.value) return 'Planning the move…';
  if (detail.value.state === 'succeeded') return 'The completed task has no usable plan. Check the server versions and plan again.';
  if (['failed','interrupted','cancelled'].includes(detail.value.state)) {
    const reason = detail.value.events?.at(-1)?.detail;
    return 'Planning failed. ' + namedText(typeof reason === 'string' && !reason.startsWith('plan ') ? reason : detail.value.state, idName);
  }
  return 'Planning the move…';
});
let planRevision = 0;
const invalidatePlan = () => {
  ++planRevision;
  planTask.value = ''; memoryAnswer.value = null; movePlan.value = null;
};
watch([moveBind, currentID], invalidatePlan, { flush: 'sync' });
const chooseMove = (key, dest) => {
  invalidatePlan();
  if (key !== moveKey.value) moveBind.value = '';
  moveKey.value = key; moveDestination.value = dest;
};
// A refresh can withdraw a workload, a destination or the source's controls
// during planning. Keep a refusal visible when it disables its own destination.
const canPlan = computed(() => !!controls.value?.unlocked && !!moveItem.value && moveChoice.value?.disabled === false);
const withdrawReview = () => {
  invalidatePlan();
  messageWhere.value = 'auto';
  messageRefused.value = true;
  message.value = 'The source state changed or could not be verified. Check the workload and choose Plan the move again.';
};
watch(() => {
  if (sendingMove.value || moveStarted.value === planTask.value) return false;
  const source = inventories.value.find(row => row.id === currentID.value && row.live);
  return sourceChanged(movePlan.value, source?.data);
}, changed => { if (changed) withdrawReview(); }, { flush: 'sync' });
watch(canPlan, available => {
  if (!available && !movePlan.value?.blocked) invalidatePlan();
}, { flush: 'sync' });
watch(composeName, () => { bindDirectory.value = ''; }, { flush: 'sync' });
watch(prepareName, () => { targetName.value = ''; }, { flush: 'sync' });
watch(movePlan, plan => {
  const state = learned(plan);
  if (state) destinationState.value = { ...destinationState.value, [plan.destination]: state };
});
let selectedTask = '';
let detailRequest = 0;

const destinations = computed(() => [report.value.node_id, ...peers.value.filter(p => p.reachable).map(p => p.peer.node_id)].filter(id => id && id !== currentID.value));
// Moves of workloads away from the chosen server, apart by what is left to do:
// resume an interrupted one; permanently delete what a finished one left behind.
const moveRecords = computed(() => (controls.value?.profiles || []).filter(p => p.destination && !p.owner));
const resuming = item => tasks.value.some(t => ['queued', 'running'].includes(t.state) &&
  (t.id === item.transaction || (t.operation === 'resume-move' && t.transaction === item.transaction && t.workload_id === item.id)));
// A reachable peer may have lost its MOS session during a restart. Use the
// dashboard's current observation. A restricted view says nothing about a
// different pair of servers' permissions. They check the grant themselves.
const resumeProblem = item => {
  if (resuming(item)) return 'This transfer already has a task in progress. Check Tasks on the source.';
  if (!destinations.value.includes(item.destination)) return 'The destination is unreachable from this dashboard. Check the connection and refresh before resuming.';
  const target = item.destination;
  const name = nodeLabel(target);
  const snapshot = inventories.value.find(row => row.live && row.id === target);
  const local = target === report.value.node_id ? report.value.workload_controls : null;
  if (snapshot?.data?.status === 'locked' || local?.session === false) {
    return `Open MOS NodeControl as an administrator on ${name} to reconnect its MOS session. Check workload controls there, then refresh this page before resuming.`;
  }
  if (local?.unlocked === false) return `Workload controls are locked on ${name}. Check Manage → This server there, then refresh this page before resuming.`;
  return '';
};
const resumeRows = computed(() => toResume(controls.value?.profiles).map(item => ({ item, problem: resumeProblem(item) })));
const resumeTransfer = item => {
  const row = resumeRows.value.find(({ item: m }) => m.id === item.id && m.transaction === item.transaction &&
    m.destination === item.destination && m.name === item.name && m.kind === item.kind);
  if (!row || !row.item.transaction || row.problem || !controls.value?.unlocked || controls.value.session === false || httpsLink) {
    messageWhere.value = 'moves';
    messageRefused.value = true;
    message.value = 'Resume was not sent. The transfer or access changed. Check Moves on the source again.';
    return;
  }
  const current = row.item;
  return submit({operation:'resume-move',workload:current.id,destination:current.destination,transaction:current.transaction},current.name,true);
};
// Failed or interrupted move tasks that wait for Resume (OL-085, D-092): read from the
// same server's moves to resume and task list; no request of its own.
const resumeMarked = computed(() => resumeMarks(tasks.value, controls.value?.profiles));
const submittedStatus = computed(() => {
  const receipt = submittedMove.value;
  if (!receipt || receipt.source !== currentID.value || controls.value?.workload_access === false) return '';
  const outcome = controlError.value || taskError.value
    ? 'Task recorded. Check Tasks for its current status.'
    : moveOutcome(receipt, tasks.value, detail.value, resumeMarked.value);
  return `Move ${receipt.name} from ${nodeLabel(receipt.source)} to ${nodeLabel(receipt.destination)} · ${outcome}`;
});
const liveCopy = computed(() => !showTasks.value || controlError.value || taskError.value || controls.value?.workload_access === false
  ? null : archiveProgress(tasks.value));
const showCopyTask = () => {
  const id = liveCopy.value?.id;
  if (id) { chooseSub('tasks'); return inspectTask(id); }
};
const movesRetained = computed(() => moveRecords.value.filter(p => p.phase === 'transferred'));
const movesCleaned = computed(() => moveRecords.value.filter(p => p.phase === 'cleaned'));
// Workloads whose last start on the chosen server failed (OL-064).
const startFailures = computed(() => (controls.value?.profiles || []).filter(p => startFailure(p)));
// Start, stop and restart sit on the rows of the chosen server only, while it answers and allows them.
const actsOn = source => source.live && source.id === currentID.value && !!controls.value?.unlocked && !httpsLink;
const movePhase = (phase, keptStopped) => (keptStopped && ({
  relinquished:'Source released ownership. Waiting for confirmation that the container was installed stopped',
  transferred:'Installed without starting. Verify the container after starting it before deleting retained data'
})[phase]) || ({
  fencing:'Source starts blocked. Its running copy may still be active', fenced:'Source stop confirmed. Ownership still held back',
  relinquished:'Source released ownership. The destination may already be running', transferred:'Activation confirmed', cleaned:'Retained source data removed after verification'
})[phase] || phase;
const limitProfile = ref('');
const newArchive = ref(0);
const newExpanded = ref(0);
// The saved memory figure (D-084) is shown and sent only when the agent
// reports it; an older agent's rows have no memory_mib.
const newMemory = ref(0);
const limitRecord = computed(() => controls.value?.profiles?.find(p=>p.id===limitProfile.value));
const chooseLimits = id => {
  limitProfile.value = id;
  newArchive.value = limitRecord.value?.archive_mib || 0;
  newExpanded.value = limitRecord.value?.expanded_mib || 0;
  newMemory.value = limitRecord.value?.memory_mib || 0;
};
const limitsIncreased = computed(() => {
  const p = limitRecord.value;
  if (!p) return false;
  const pairs = [[newArchive.value,p.archive_mib],[newExpanded.value,p.expanded_mib],...(p.memory_mib ? [[newMemory.value,p.memory_mib]] : [])];
  return pairs.every(([n,old])=>Number.isSafeInteger(n) && n>0 && n<=2**30 && n>=old) && pairs.some(([n,old])=>n>old);
});
const limitFields = () => {
  const p = limitRecord.value;
  return {operation:'increase-storage',workload:p.id,archive_mib:newArchive.value,expanded_mib:newExpanded.value,...(p.memory_mib ? {memory_mib:newMemory.value} : {})};
};
let controlRequest = 0;
const clearControlSnapshot = reason => {
  ++controlRequest;
  ++detailRequest;
  controls.value = null;
  tasks.value = [];
  detail.value = null;
  selectedTask = '';
  detailError.value = '';
  controlError.value = reason;
  taskError.value = reason;
  invalidatePlan();
};
const readControls = async () => {
  const node = selected.value;
  const request = ++controlRequest;
  const current = () => request === controlRequest && selected.value === node;
  try {
    const result = await query('control',node,'status');
    if (!current()) return;
    controls.value = result; controlError.value = '';
    if (!destinations.value.includes(destination.value)) destination.value = '';
    if (!destinations.value.includes(evacuateTo.value)) evacuateTo.value = '';
  } catch(e) {
    if (current()) { controls.value = null; controlError.value = e.message; }
  }
  if (!current()) return;
  try {
    const list = await query('control',node,'history');
    if (current()) { tasks.value = list; taskError.value = ''; }
    if (current() && selectedTask) await inspectTask(selectedTask);
  } catch(e) {
    if (current()) {
      tasks.value = [];
      taskError.value = e.message;
      ++detailRequest;
      detail.value = null;
      detailError.value = '';
    }
  }
};
const selectNode = node => {
  selected.value = node;
  chooseMove('', ''); moveBind.value = ''; destinationState.value = {};
  chooseLimits('');
  prepareName.value=''; composeName.value=''; targetName.value=''; bindDirectory.value='';
  clearControlSnapshot('');
  message.value = '';
  readControls();
};
const inspectTask = async id => {
  const node = selected.value;
  const request = ++detailRequest;
  if (selectedTask !== id) { detail.value = null; detailError.value = ''; }
  selectedTask = id;
  try {
    const result = await query('control',node,'detail',id);
    if (request === detailRequest) { detail.value = result; detailError.value = ''; }
  } catch(e) {
    if (request === detailRequest) { detail.value = null; detailError.value = e.message; }
  }
};
// submit asks, sends and reports one control operation. Every question and
// every outcome names the server it acts on (OL-060); `dest` names the
// destination of a finished move for the deletion question only and is not sent.
const submit = async (fields, label = '', recovery = false, dest = '') => {
  if (busy.value) { notSent(); return; }
  const ask = confirmation(fields, label, recovery, dest);
  if (ask && !globalThis.confirm(ask)) return;
  waitNote.value = '';
  busy.value = true;
  const node = selected.value;
  const server = nodeLabel(currentID.value);
  messageWhere.value = whereOf(fields, recovery); messageRefused.value = false;
  try {
    const job = await submitTask(report.value.node_id, {...fields,node:currentID.value});
    if (node !== selected.value) return;
    message.value = job.id ? `Task recorded on ${server} · ${job.id}. Its steps are in Tasks on ${server}.` : `Task updated on ${server}.`;
    await readControls();
    if (job.id && node === selected.value) await inspectTask(job.id);
    return job;
  } catch(e) { if (selected.value === node) { message.value = refusal(fields, label, recovery, server, namedText(e.message, idName)); messageRefused.value = true; } }
  finally { busy.value = false; }
};
// Where an operation's outcome is shown: beside the button that sent it.
const whereOf = (fields, recovery) => {
  if (recovery) return 'moves';
  const op = fields.operation;
  if (['start', 'stop', 'restart'].includes(op)) return `row:${currentID.value}/${fields.kind}/${fields.name}`;
  if (op === 'plan' || op === 'auto-move') return 'auto';
  if (['prepare-lxc', 'prepare-compose', 'preview', 'move'].includes(op)) return 'advanced';
  if (op === 'cancel') return 'tasks';
  return 'moves';
};
// The question before an operation, or '' for one that changes nothing.
const confirmation = (fields, label, recovery, dest) => {
  const what = label || fields.name || '';
  const server = nodeLabel(currentID.value);
  const to = fields.destination ? nodeLabel(fields.destination) : '';
  const ask = (first, ...more) => [first, ...more].filter(Boolean).join('\n\n');
  if (recovery) return ask(`Resume the interrupted move of ${what} from ${server} to ${to}?`, 'Continue only the recorded transfer after checking both servers. Do not start a copy manually.');
  switch (fields.operation) {
  case 'remove-retained': {
    const there = dest ? nodeLabel(dest) : 'the destination';
    return ask(`Permanently delete the retained source data of ${what} on ${server}?`,
      `Verify ${what} and its data on ${there} first. This permanently deletes the retained data and archive on ${server}. It does not resume or undo the move.`);
  }
  case 'increase-storage':
    return ask(`Increase the move limits for ${what} on ${server}?`, `Approve archive and expanded limits of ${fields.archive_mib} MiB and ${fields.expanded_mib} MiB`
      + (fields.memory_mib ? ` and a memory figure of ${fields.memory_mib} MiB` : '') + ` on ${server}.`);
  case 'prepare-lxc':
    return ask(`Prepare ${what} (LXC container) on ${server} for a move to ${to}${fields.destination_name ? ' as ' + fields.destination_name : ''}?`, 'The source will keep running with an ownership check installed.');
  case 'prepare-compose':
    return ask(`Prepare ${what} (Compose project) on ${server} for a move to ${to}?`,
      fields.bind_directory && `Bind data folder on ${server}: ${fields.bind_directory}`, 'MOS will redeploy the source project and stage a stopped copy on the destination.');
  case 'move':
    return ask(`Move ${what} from ${server} to ${to}?`, controls.value?.stopped_lxc
      ? 'Running workloads stop for the copy and start after handover. A stopped LXC container stays stopped.'
      : 'This source may start a stopped container on the destination. Update the source first if it must stay stopped.',
      controls.value?.profiles?.find(p => p.id === fields.workload)?.kind === 'lxc' && backupWarning(server));
  case 'evacuate':
    return ask(`Evacuate eligible workloads from ${server} to ${to}?`, `Any interrupted moves to ${to} resume first. The source checks available space and memory for the remaining workloads before starting new moves. Workloads move one at a time while the source is in maintenance.`, `VMs and standalone Docker containers stay on ${server}. Check MOS before taking it offline.`, backupWarning(server));
  case 'maintenance-on': return ask(`Enter maintenance on ${server}?`);
  case 'maintenance-off': return ask(`Leave maintenance on ${server}?`);
  case 'start': case 'stop': case 'restart': return ask(`${VERBS[fields.operation]} ${what} on ${server}?`);
  case 'cancel': return ask(`Cancel task ${what} on ${server}?`);
  default: return '';
  }
};
// No task was confirmed (a refusal, or an answer that never came): the
// reason as it arrived, whole, after the action and the server it was for.
const refusal = (fields, label, recovery, server, reason) => {
  const verb = recovery ? 'Resume interrupted move of' : (REFUSED[fields.operation] || operationWord(fields.operation));
  const what = label || (fields.operation === 'cancel' ? '' : fields.name) || '';
  return `${[verb, what].filter(Boolean).join(' ')} on ${server}: no task was confirmed. ${reason}`;
};

const planMove = async () => {
  const item = moveItem.value;
  if (!canPlan.value) return;
  invalidatePlan();
  const revision = planRevision;
  const fields = { operation: 'plan', kind: item.kind, name: item.name, destination: moveDestination.value,
    ...(item.kind === 'compose' && moveBind.value ? { bind_directory: moveBind.value } : {}) };
  const job = await submit(fields, item.name);
  // The operator can edit the form while the server prepares its answer.
  if (revision !== planRevision) return;
  if (job?.id) { planTask.value = job.id; acceptPlan(detail.value); }
};
const retryPlan = () => {
  // Forget only the previous lock response. planMove still checks reachability
  // and placement, and the destination must answer a fresh plan request.
  delete destinationState.value[moveDestination.value];
  invalidatePlan();
  return planMove();
};
const autoMove = async () => {
  reviewNow.value = Date.now();
  const plan = movePlan.value;
  const source = currentID.value;
  const task = planTask.value;
  const revision = planRevision;
  const memory = memoryAnswer.value;
  const fields = autoFields(plan, memory);
  const current = () => planRevision === revision && plan === movePlan.value && memory === memoryAnswer.value &&
    view.value === 'manage' && sub.value === 'workloads' && moveMode.value === 'automatic' && !hidden() &&
    canPlan.value && !busy.value && moveStarted.value !== task && canMove(plan, memory, reviewNow.value);
  if (!fields || checkingMove.value || sendingMove.value || !current()) return;
  // A cached remote snapshot can still lag. The source agent always repeats
  // the checks against MOS, the native runtime and the reviewed resources.
  checkingMove.value = true;
  let snapshot;
  try {
    snapshot = selected.value === 'local' ? await query('workloads')
      : (await query('peers')).find(p => p.reachable && p.peer.node_id === source)?.node.workloads;
  } catch { /* A failed read cannot authorize confirmation. */ }
  finally { checkingMove.value = false; }
  reviewNow.value = Date.now();
  if (!current()) return;
  if (sourceChanged(plan, snapshot)) { withdrawReview(); return; }
  if (!globalThis.confirm(confirmText(plan, fields, nodeLabel, nodeLabel(source)))) return;
  reviewNow.value = Date.now();
  if (!current()) return;
  sendingMove.value = true;
  try {
    const job = await submit(fields, plan.name);
    if (job?.id && source === currentID.value) {
      submittedMove.value = { id: job.id, plan: task, source, name: plan.name, destination: plan.destination };
    }
  } finally { sendingMove.value = false; }
};
const useInAdvanced = () => {
  const plan = movePlan.value;
  const values = advancedDefaults(plan, memoryAnswer.value);
  if (!values) return;
  moveMode.value = 'advanced';
  destination.value = destinations.value.includes(plan.destination) ? plan.destination : '';
  if (plan.kind === 'lxc') prepareName.value = plan.name;
  else { composeName.value = plan.name; bindDirectory.value = values.bind; }
  if (values.memory) memoryMiB.value = values.memory;
  if (values.archive) archiveMiB.value = values.archive;
  if (values.expanded) expandedMiB.value = values.expanded;
};

const capacity = (available, total) => {
  if (![available, total].every(Number.isFinite)) return dash;
  const gib = (value) => (value / (1024 ** 3)).toLocaleString(undefined, { maximumFractionDigits: 2 });
  return t('plugin_nodecontrol.capacity', { available: gib(available), total: gib(total) });
};

const refresh = async () => {
  if (loading.value) return;
  loading.value = true;
  const managing = view.value === 'manage' || !view.value;
  try {
    report.value = await query('status');
    activeAddress.value = report.value.cluster_address || '';
    if (report.value.resources && !report.value.needs_pool_setup) {
      const [peerRead, localRead] = await Promise.allSettled([
        query('peers'), query('workloads'),
      ]);
      peers.value = peerRead.status === 'fulfilled' ? peerRead.value : [];
      linkReading.value++;
      peersError.value = peerRead.status === 'rejected' ? peerRead.reason.message : '';
      localWorkloads.value = localRead.status === 'fulfilled' ? localRead.value : { status: 'unknown', items: [] };
      // Pairing state and workload controls are only shown in Manage.
      if (managing) {
        if (report.value.node_id) await loadNetwork();
        await readControls();
        if (report.value.node_id) await readSuggestions();
        if (report.value.node_id) await readPlacement();
        if (report.value.node_id) await readRemote();
        if (report.value.node_id) await readDeploy();
        if (report.value.node_id) await readTerminal();
      }
    } else {
      clearControlSnapshot('Workload information is unavailable until server status and storage are ready.');
      peers.value = [];
      localWorkloads.value = null;
      peersError.value = '';
      pairing.reset();
    }
  } catch (e) {
    clearControlSnapshot(e.message);
    report.value = { status: 'unreachable', error: e.message };
    activeAddress.value = '';
    pairing.reset();
    localWorkloads.value = null;
    peers.value = [];
    peersError.value = '';
  } finally {
    // Publish a complete reading, including failures, before enabling Save.
    if (supportPreview.value !== null && managing) {
      supportPreview.value = JSON.stringify(supportReport(reportSnapshot()), null, 2);
    }
    loading.value = false;
    lastUpdated.value = new Date().toLocaleTimeString();
    syncPoller();
    // The first answer may have chosen Manage: load what only Manage shows.
    if (!managing && view.value === 'manage') refresh();
  }
  await autoConnect();
};

// The timeline for the downloaded report (D-060): every server's own record,
// merged as the Activity view merges it, asked for afresh so it is complete.
const reportActivity=async()=>{
  try {
    const store=createActivityStore();
    const servers=store.apply(await query('activity','cluster'));
    return {notes:activityNotes(servers),servers:servers.map(({id,hostname,local,reachable,supported,persistent})=>({id,name:hostname,local,reachable,supported,persistent})),
      entries:store.rows().map(e=>{const d=describeActivity(e,serverNames.value);return {time:e.time,server:e.server,server_id:e.node,kind:e.kind,actor:e.actor,subject:e.subject,detail:e.detail,text:d.title,note:d.note || undefined};})};
  } catch (e) { return {error:e.message}; }
};
// null is closed. An empty string means the first reading is in progress.
const supportPreview = ref(null);
const reportSnapshot=()=>{
  const inventory=snapshot=>({inventory_status:snapshot?.status || 'unavailable',workloads:(snapshot?.items || []).map(({kind,name,state,compose})=>({kind,name,state,compose}))});
  return {observed_at:new Date().toISOString(),plugin_version:report.value.plugin_version,mos_version:report.value.mos_version,
    local:{name:report.value.hostname,id:report.value.node_id,status:report.value.status,pool:report.value.pool?.state,...inventory(localWorkloads.value)},
    peers:peers.value.map(p=>({id:p.peer.node_id,name:p.node?.hostname,status:p.node?.status,reachable:p.reachable,last_seen:p.last_seen,observed_at:p.node?.observed_at,...inventory(p.node?.workloads)})),
    peer_error:peersError.value || (!report.value.resources || report.value.needs_pool_setup ? 'Linked server information is unavailable.' : undefined),
    task_node:currentID.value,control_error:controlError.value || undefined,task_error:taskError.value || undefined,
    migrations:(controls.value?.profiles || []).map(({id,name,kind,phase,destination,transaction})=>({id,name,kind,phase,destination,transaction})),
    tasks:tasks.value.map(({id,operation,state,progress,updated_at})=>({id,operation,state,progress,updated_at,needs_resume:resumeMarked.value.has(id) || undefined})),
  };
};
const previewSupport = () => {
  if (loading.value) return;
  supportPreview.value = '';
  return refresh();
};
const saveSupport = () => {
  if (!loading.value && supportPreview.value) saveReport(supportPreview.value, 'mos-nodecontrol-support.json');
};
const downloadReport = async () => {
  if (!globalThis.confirm('Download private diagnostics including server and workload names, IDs, activity and errors? Keep the file private.')) return;
  await refresh();
  const data = reportSnapshot();
  data.activity = await reportActivity();
  saveReport(JSON.stringify(data, null, 2), 'mos-nodecontrol-private-' + data.observed_at.replace(/:/g, '-') + '.json');
};
const saveReport = (text, filename) => {
  const url=URL.createObjectURL(new Blob([text],{type:'application/json'}));
  const a=document.createElement('a');a.href=url;
  a.download=filename;a.click();
  setTimeout(()=>URL.revokeObjectURL(url),1000);
};
onMounted(() => {
  refresh();
  // A hidden tab asks nothing; it catches up when it is shown again.
  timer = setInterval(() => {
    if (hidden()) return;
    if (movePlan.value) reviewNow.value = Date.now();
    return refresh();
  }, POLL_INTERVAL);
  globalThis.document?.addEventListener?.('visibilitychange', onShown);
});
const onShown = () => {
  if (hidden()) { pairing.reset(); return; }
  reviewNow.value = Date.now();
  if (loading.value) loadNetwork();
  refresh();
};
onBeforeUnmount(() => {
  invalidatePlan();
  disposed = true;
  pairing.reset();
  clearInterval(timer); poller.stop(); activityPoller.stop();
  globalThis.document?.removeEventListener?.('visibilitychange', onShown);
});

const statusKey = computed(() => report.value.status || 'unreachable');
// The version this page was built as (Vite replaces the name at build time;
// the page tests compile the source without it).
const pageVersion = typeof __PLUGIN_VERSION__ === 'string' ? __PLUGIN_VERSION__ : '';
const pageOutdated = computed(() => !!pageVersion && !!report.value.plugin_version && report.value.plugin_version !== pageVersion);
function reloadPage() { globalThis.location?.reload(); }
const unsupportedMos = computed(() => report.value.status === 'stopped' && report.value.mos_compatible === false && !!report.value.mos_version);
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
watch([view, sub, () => report.value.node_id], () => { reviewStep++; removal.value = null; }, { flush: 'sync' });
watch([view, sub, selected], () => { supportPreview.value = null; }, { flush: 'sync' });
</script>

<style scoped>
/* Phone first: the plain rules are the narrow layout, and @container rules
   widen it by the width the plugin itself gets inside MOS's page (not the
   browser window), so a MOS sidebar or a Dashboard column is accounted for.
   Every rule here is scoped to the plugin; the host page is never styled. */
.nc-page { container-type: inline-size; }
input, select { min-height: 44px; max-width: 100%; margin: .25rem 0; padding: 0 .6rem; border: 1px solid rgba(var(--v-theme-on-surface), .3); border-radius: 6px;
  font-size: 1rem; background: transparent; color: inherit; }
label { display: inline-flex; flex-wrap: wrap; align-items: center; gap: 0 .5rem; max-width: 100%; margin-inline-end: .5rem; }
label input, label select { min-width: 0; }
.nc-autolock { display: flex; flex-direction: column; align-items: flex-start; font-size: .85rem; margin: .2rem 0 .6rem; }
.nc-hint { font-size: .85rem; opacity: .8; margin: .2rem 0; }
.nc-warn { font-size: .85rem; color: rgb(var(--v-theme-warning)); }
.nc-filter { display: flex; padding-bottom: 0 !important; }
.nc-filter input { flex: 1 1 12rem; }
h4 { font-size: 1rem; margin-bottom: .35rem; }
ul { padding-inline-start: 1.25rem; }
/* A summary is a tap target too: 24 px of text plus padding makes 44 px. */
summary { cursor: pointer; padding-block: .625rem; line-height: 1.5rem; }
/* Vuetify's buttons are 28 or 36 px high and never wrap; on a phone they
   need 44 px and room to wrap a long label. */
.nc-manage :deep(.v-btn) { min-height: 44px; height: auto; margin: .25rem .5rem .25rem 0; }
.nc-outdated :deep(.v-btn) { min-height: 44px; height: auto; color: inherit; }
.nc-manage :deep(.v-btn__content) { white-space: normal; text-align: center; }
.nc-page :deep(.v-card-title) { white-space: normal; overflow-wrap: anywhere; }
.nc-actions { display: flex; flex-wrap: wrap; align-items: center; margin: .25rem 0; }
.nc-actions :deep(.v-btn) { flex: 1 1 7rem; }
.nc-actions :deep(.nc-main) { flex-basis: 100%; font-weight: 700; background: rgba(var(--v-theme-primary), .18); }
/* The pairing code is compared by eye, often on a phone held at arm's length:
   large, evenly spaced digits in the groups the agent sends, never split. */
.nc-code { display: inline-block; font-size: min(1.75rem, 7.5cqi); line-height: 1.25; font-variant-numeric: tabular-nums; letter-spacing: .06em; white-space: nowrap; vertical-align: -.15em; }
.nc-pairbox { margin: .5rem 0; padding: .6rem .75rem; border: 1px solid rgba(var(--v-theme-on-surface), .2); border-radius: 8px; }
.nc-pair-steps { display: grid; grid-template-columns: repeat(3,minmax(0,1fr)); gap: .5rem; margin: 0 0 1rem; padding: 0; list-style: none; }
.nc-pair-steps li { display: flex; align-items: center; gap: .5rem; padding: .3rem 0 .55rem; border-bottom: 2px solid rgba(var(--v-theme-on-surface), .16); }
.nc-pair-steps span { display: inline-grid; place-items: center; min-width: 1.65rem; height: 1.65rem; border: 1px solid currentColor; border-radius: 50%; }
.nc-pair-steps [aria-current] { border-color: rgb(var(--v-theme-primary)); font-weight: 700; }
.nc-pair-steps [aria-current] span { color: rgb(var(--v-theme-on-primary,255,255,255)); background: rgb(var(--v-theme-primary)); border-color: transparent; }
@container (max-width: 36rem) {
  .nc-pair-steps li { flex-direction: column; gap: .25rem; text-align: center; font-size: .85rem; overflow-wrap: anywhere; }
}
.nc-pair-access { margin: .75rem 0; padding-inline-start: .75rem; border-inline-start: 3px solid rgb(var(--v-theme-primary)); }
.nc-pair-address { display: block; overflow-wrap: anywhere; }
.nc-digits, .nc-pair-key { white-space: nowrap; }
.nc-pair-results { margin: 1rem 0; }
.nc-pair-results ul { margin: .25rem 0 .5rem; padding: 0; list-style: none; }
.nc-pair-results li { display: flex; flex-wrap: wrap; justify-content: space-between; padding: .4rem 0; gap: .15rem 1rem; overflow-wrap: anywhere; border-bottom: 1px solid rgba(var(--v-theme-on-surface), .14); }
.nc-access { overflow-wrap: anywhere; }
.nc-review-link { padding: 1rem; border: 1px solid rgba(var(--v-theme-on-surface), .35); border-radius: 6px; overflow-wrap: anywhere; }
.nc-review-link p, .nc-link-impact { margin: .6rem 0; }
.nc-review-link [role="alert"] { padding-left: .7rem; border-left: .25rem solid rgb(var(--v-theme-warning)); font-weight: 600; }
.nc-link-impact { max-height: 15rem; overflow-y: auto; padding: .5rem 1.5rem; }
.nc-access-options { padding: .65rem; margin-top: .5rem; min-width: 0; border: 1px solid rgba(var(--v-theme-on-surface), .3); border-radius: 6px; }
.nc-access-options label { display: block; margin: .5rem 0; }
.nc-access-options input { margin-right: .35rem; }
.nc-pick { display: inline-flex; align-items: center; min-height: 2.75rem; gap: .5rem; cursor: pointer; }
.nc-pick input { width: 1.15rem; height: 1.15rem; }
/* Everything on the page can be selected and copied, button names included:
   Vuetify's buttons and chips are not selectable by default. Only inside the plugin. */
.nc-page :deep(.v-btn), .nc-page :deep(.v-btn__content), .nc-page :deep(.v-chip), .nc-page :deep(button), .nc-page :deep(summary) { -webkit-user-select: text; user-select: text; }
.nc-reportbar { display: flex; flex-wrap: wrap; align-items: center; gap: .25rem .75rem; margin: -1rem 0 1rem; }
.nc-reportbar :deep(.v-btn) { min-height: 44px; }
.nc-outcome { font-weight: 500; }
.nc-copy { margin-block: 1rem; padding: 1rem; border: 1px solid rgba(var(--v-theme-on-surface), .24); border-radius: 6px; overflow-wrap: anywhere; }
.nc-copy div { display: flex; align-items: baseline; gap: .3rem 1rem; flex-wrap: wrap; }
.nc-copy .nc-copy-bar { align-items: center; margin-top: .55rem; font-variant-numeric: tabular-nums; }
.nc-copy progress { flex: 1; min-width: 5rem; height: .85rem; accent-color: rgb(var(--v-theme-primary)); }
.nc-copy p { margin-top: .35rem; }
.nc-copy p:first-of-type { font-variant-numeric: tabular-nums; font-weight: 500; }
.nc-copy .v-btn { margin-top: .45rem; }
.nc-needs-resume { color: rgb(var(--v-theme-warning)); font-weight: 500; }
.nc-support textarea { display: block; width: 100%; margin: .6rem 0; }
.nc-support summary { cursor: pointer; margin-top: .8rem; }
.nc-support textarea, .nc-reportbar textarea { flex: 1 0 100%; max-width: 100%; padding: .5rem; border: 1px solid rgba(var(--v-theme-on-surface), .3); border-radius: 6px; font: .8rem/1.4 monospace; background: transparent; color: inherit; }
/* The sections of Manage: the same pills the Node view uses to choose a server. */
.nc-subtabs { display: flex; flex-wrap: wrap; gap: .5rem; margin-bottom: 1rem; }
.nc-subtabs button { min-height: 44px; padding: .3rem .9rem; border-radius: 999px; border: 1px solid rgba(var(--v-theme-on-surface), .3); }
.nc-subtabs button[aria-pressed=true] { background: rgba(var(--v-theme-primary), .2); font-weight: 600; }
.nc-subtabs button:focus-visible { outline: 2px solid currentColor; outline-offset: 2px; }
.nc-count { display: inline-block; min-width: 1.4em; margin-inline-start: .4rem; padding: 0 .35em; border-radius: 999px; font-size: .8rem; font-weight: 700; line-height: 1.4rem; text-align: center;
  background: rgba(var(--v-theme-warning), .35); }
.nc-dot { display: inline-block; width: .55rem; height: .55rem; margin-inline-start: .4rem; border-radius: 50%; background: rgb(var(--v-theme-warning)); }
.nc-sr { position: absolute; width: 1px; height: 1px; overflow: hidden; clip-path: inset(50%); white-space: nowrap; }
.nc-notice { margin: 0 0 1rem; padding: .5rem .75rem; border: 1px solid rgba(var(--v-theme-warning), .6); border-radius: 8px; }
/* Vuetify gives a card its own display, which would beat the hidden attribute. */
.nc-manage > [hidden] { display: none !important; }
.nc-tabs { display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); margin-bottom: 1.25rem; border: 1px solid rgba(var(--v-theme-on-surface), .3); border-radius: 8px; overflow: hidden; }
.nc-tabs button { min-height: 44px; padding: .25rem .2rem; font-size: .875rem; font-weight: 500; }
.nc-tabs button[aria-selected=true] { background: rgba(var(--v-theme-primary), .2); font-weight: 700; }
.nc-tabs button:focus-visible { outline: 2px solid currentColor; outline-offset: -2px; }
/* Four tabs need about 17.5rem; a narrower box gets two rows of two. */
@container (max-width: 17.5rem) { .nc-tabs { grid-template-columns: repeat(2, minmax(0, 1fr)); } }
@container (min-width: 30rem) {
  .nc-tabs { display: inline-flex; }
  .nc-tabs button { padding: .45rem 1.3rem; font-size: 1rem; }
  .nc-actions :deep(.v-btn), .nc-actions :deep(.nc-main) { flex: 0 1 auto; }
}
@media (prefers-reduced-motion: reduce) {
  .nc-page, .nc-page :deep(*) { transition: none !important; animation: none !important; scroll-behavior: auto !important; }
}
</style>
<style scoped src="./stack.css"></style>
