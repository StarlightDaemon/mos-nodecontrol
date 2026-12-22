package federation

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var errUnsafeState = errors.New("the saved pairing or network state could not be verified")

// Read the opened file, never a replacement or a symlink target. A FIFO
// cannot block startup. Hard links and files open to other users are unsafe.
func readPrivateFile(dir, name string, limit int64) ([]byte, error) {
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, os.ErrNotExist
	}
	if err != nil {
		return nil, errUnsafeState
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Size() > limit ||
		st.Sys().(*syscall.Stat_t).Nlink != 1 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil, errUnsafeState
	}
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(raw)) != st.Size() {
		return nil, errUnsafeState
	}
	return raw, nil
}

// NetworkState projects only the fields needed by the unprivileged
// worker. All permission checks stay in the main process. The mirror
// uses the existing read-only peer-list format, without permission
// decisions, review IDs or the record of consumed invitations.
func NetworkState(dir, name string) ([]byte, error) {
	switch name {
	case RegistryFile:
		r, err := read(dir)
		if err != nil {
			return nil, errUnsafeState
		}
		if !r.persisted {
			return nil, os.ErrNotExist
		}
		return json.Marshal(struct {
			Version  int              `json:"version"`
			Peers    map[string]Peer  `json:"peers"`
			Consumed map[string]int64 `json:"consumed"`
		}{2, r.Peers, map[string]int64{}})
	case PairingFile:
		return ReadPairingFile(dir)
	case AddressFile:
		raw, err := readPrivateFile(dir, name, 128)
		if err != nil {
			return nil, err
		}
		addr := strings.TrimSpace(string(raw))
		if LANEndpoint(addr) != nil {
			return nil, errUnsafeState
		}
		return []byte(addr), nil
	case LockFile:
		end, open := pairingWindow(dir, time.Now())
		if !open {
			return []byte{}, nil
		}
		return []byte(permitPrefix + strconv.FormatInt(end.Add(-enrollmentWindow).UnixNano(), 10)), nil
	default:
		return nil, errUnsafeState
	}
}
