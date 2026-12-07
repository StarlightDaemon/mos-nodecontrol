package federation

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// NodeKeysFile ties every node ID this server has ever enrolled to the key
// it was enrolled with (D-041). A server's node ID and key are created
// together, so the same node ID under another key is never a real server
// coming back: it is refused when someone tries to enroll it.
//
// Why it matters: control messages are signed, and the signature is checked
// against the key the registry holds for the sender's node ID. With pairing
// unlocked, a network process that has been taken over can ask for registry
// changes. Without this record it could have a paired server removed and
// enroll the same node ID again under a key of its own, and then sign in
// that server's name for the workloads whose profiles name it.
//
// The file is in the state folder, written only by the process that writes
// the registry (the root process), under the registry's lock, and is not
// copied to the network process. Entries are never removed by the agent.
const NodeKeysFile = "node-keys.json"

const maxNodeKeys = 1024

var errOtherKey = errors.New("this server ID was enrolled here before with another key; a server that was set up again has a new server ID")

type nodeKeys struct {
	Version int               `json:"version"`
	Keys    map[string]string `json:"keys"`
}

// readNodeKeys returns the record and whether the file exists.
func readNodeKeys(dir string) (nodeKeys, bool, error) {
	out := nodeKeys{Version: 1, Keys: map[string]string{}}
	f, err := os.OpenFile(filepath.Join(dir, NodeKeysFile), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, os.ErrNotExist) {
		return out, false, nil
	}
	if err != nil {
		return out, false, errors.New("the record of node keys cannot be read")
	}
	defer f.Close()
	var saved nodeKeys
	d := json.NewDecoder(f)
	if d.Decode(&saved) != nil || saved.Version != 1 || len(saved.Keys) > maxNodeKeys {
		return out, true, errors.New("the record of node keys is damaged")
	}
	for node, pin := range saved.Keys {
		if !nodePattern.MatchString(node) || !pinPattern.MatchString(pin) {
			return out, true, errors.New("the record of node keys is damaged")
		}
		out.Keys[node] = pin
	}
	return out, true, nil
}

// bindNodeKeys is called by edit, under the registry's lock, with the
// registry as it was and as it is about to be saved. The first time, every
// server already enrolled is recorded. After that, each newly enrolled
// server is recorded, and one whose node ID is on record under another key
// is refused.
func bindNodeKeys(dir string, before, after map[string]Peer) error {
	saved, exists, err := readNodeKeys(dir)
	if err != nil {
		return err
	}
	changed := !exists
	note := func(p Peer) error {
		switch old := saved.Keys[p.NodeID]; {
		case old == p.Fingerprint:
			return nil
		case old != "":
			return errOtherKey
		case len(saved.Keys) >= maxNodeKeys:
			return errors.New("the record of node keys is full")
		}
		saved.Keys[p.NodeID] = p.Fingerprint
		changed = true
		return nil
	}
	if !exists {
		// What is enrolled when this version first changes the registry is
		// taken as it is: there is nothing older to compare it with.
		for _, p := range before {
			saved.Keys[p.NodeID] = p.Fingerprint
		}
	}
	for pin, p := range after {
		if _, was := before[pin]; was {
			continue
		}
		if err := note(p); err != nil {
			return err
		}
	}
	if !changed {
		return nil
	}
	raw, _ := json.Marshal(saved)
	tmp, err := os.CreateTemp(dir, ".node-keys-")
	if err != nil {
		return errors.New("the record of node keys cannot be saved")
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(append(raw, '\n')); err == nil {
		err = tmp.Sync()
	}
	if e := tmp.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = os.Rename(tmp.Name(), filepath.Join(dir, NodeKeysFile))
	}
	if err != nil {
		return errors.New("the record of node keys cannot be saved")
	}
	return nil
}

// NodeKey returns the key fingerprint on record for a node ID, or "".
func NodeKey(dir, node string) (string, error) {
	saved, _, err := readNodeKeys(dir)
	return saved.Keys[node], err
}
