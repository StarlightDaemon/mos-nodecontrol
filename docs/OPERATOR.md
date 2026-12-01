# MOS NodeControl operator guide

## Install and sign in

For the private Windows kit, extract the ZIP in Downloads and double-click **Install.cmd**. Enter the address of one MOS 0.6.3-stable amd64 server. Windows OpenSSH asks you to verify its host key on the first connection and prompts for your SSH login if needed. This private installer requires the node to accept administrator SSH access as root. It upgrades the local package, preserves existing settings and opens the HTTPS Plugins page. Repeat on the second server. Distribution through MOS Hub requires a published release and Hub listing.

1. Sign in to MOS in Firefox, open **Plugins → MOS NodeControl → Open**, and choose **Connect MOS session**. Use the node's trusted HTTPS address. On a fresh installation, choose **Choose storage**, select a mounted ext4 pool and select **Use pool**. This creates the node identity on that pool. After connecting the session choose the cluster address reachable from the other servers. Saving the first pool restarts the agent. Reconnect after the page reports Healthy.
2. On the first node, enter the other server's HTTPS hostname or address and select **Add node**. Allow the new window. Sign in on the second server, open MOS NodeControl if MOS took you to its dashboard, and connect the MOS session there.
3. The second window identifies the requesting MOS origin. Select **Approve connection**. Check that each dashboard shows the other node and its workloads. Keep both windows open until confirmation. If a window closes mid-pairing, repeat Add node. Matching existing enrollment is recognized. Repeat for each pair that needs direct access.
4. Discovery leaves workload controls locked on a new node. To allow enrolled administrators to change workloads, choose **Enable workload controls** on each participating node. **Lock workload controls** withdraws that node's access. After an agent restart or MOS login expiry, reconnect and enable controls again when needed.

## Manage workloads

Select the owning node under **Node controls**. Start, stop and restart actions name the workload before confirmation. Select an operation in task history to read progress and the outcome. Workload inventory refreshes every ten seconds. An offline peer displays the last successful observation from this agent's current run.

To move an eligible LXC container, select its source in **Cluster resources** and choose a destination under **Node controls**. Open **Prepare an LXC container for migration**, choose the container, optionally enter a new destination name, and set memory and disk budgets large enough for its data. Preparation reads the source configuration, registers matching local mappings, and installs the source start check. Its task reports unsupported settings or occupied slots. Select **Check placement** and inspect that task before choosing **Move**. The container will stop during transfer. Check the application on the destination and keep source recovery data until independent verification succeeds.

Graphical preparation supports privileged directory-backed LXC on mounted ext4, a standard LXC include, one veth interface, a fixed MAC and the same bridge on both nodes. Existing 0.0.2 profiles remain readable.

For a running MOS Compose stack, open **Prepare a Compose project for migration**. Choose the project and the destination. For named volumes alone, leave the bind directory empty. For bind mounts, enter the dedicated directory relative to the source pool, such as `apps/site-data`. Confirm the budgets and choose **Prepare project**. Source preparation redeploys the project and may briefly interrupt it. The destination stages its own stopped MOS definition. The task checks exact image identities and verifies the ownership mount before cutover. Once preparation succeeds, use **Check placement** and **Move**. Check your service and its stored data on the destination.

Graphical Compose preparation supports ordinary services, published ports, restart policies, the default project network, project-owned local named volumes and dedicated bind directories. Both nodes need the images locally, identifiable by registry digest. MOS may contact a registry when saving a stack. The wizard refuses external dependencies, secrets, environment interpolation, privileged services and custom networks. A standalone Docker container has lifecycle controls. Project migration operates on a MOS Compose stack.

If a move stops after ownership has changed, open its task on the source. Restore the reported dependency, reconnect expired sessions on both nodes, and choose **Reconcile move** for the recorded destination. The durable transaction determines where work resumes. Leave both nodes and their storage intact during recovery.

Use **Enter maintenance** to prevent new starts managed by the plugin. Choose **Preview evacuation** to see eligible workloads, exclusions and placement failures. **Evacuate eligible workloads** drains managed workloads sequentially to the selected destination. Inspect the task for exclusions or failure before releasing the node. Release validation includes checking the native MOS controls and cold boot for every supported workload type.


## Check a test installation

Open the plugin on each paired node and choose **Download cluster report**. The JSON file records node reachability, inventory and task summaries seen by that browser. It stays in Downloads until you choose to share it. For reboot testing, compare the node ID before and after reboot, then reconnect its MOS session. For migration testing, check application data on the destination and source start refusal after cutover.
