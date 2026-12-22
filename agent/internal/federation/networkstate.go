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

// Every attempt checks its own descriptor. Never follow a replacement
// link, block on a pipe or read a file open to other users.
func readPrivateFile(dir, name string, limit int64) ([]byte, error) {
	return privateSnapshot(func() (*os.File, error) {
		return os.OpenFile(filepath.Join(dir, name), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	}, limit)
}

var errReplaced = errors.New("private state was replaced during the read")

// An atomic save can unlink the old inode between open and stat. Discard
// that snapshot and reopen the current name. Once the record was present
// disappearance must not be interpreted as an empty initial registry.
func privateSnapshot(open func() (*os.File, error), limit int64) ([]byte, error) {
	for attempt := 0; attempt < 4; attempt++ {
		f, err := open()
		if attempt == 0 && errors.Is(err, os.ErrNotExist) {
			return nil, os.ErrNotExist
		}
		if err != nil {
			return nil, errUnsafeState
		}
		raw, err := readPrivateRecord(f, limit)
		if err != errReplaced {
			return raw, err
		}
	}
	return nil, errUnsafeState
}

func readPrivateRecord(f *os.File, limit int64) ([]byte, error) {
	defer f.Close()
	check := func() (int64, error) {
		st, err := f.Stat()
		if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Size() > limit ||
			st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
			return 0, errUnsafeState
		}
		switch st.Sys().(*syscall.Stat_t).Nlink {
		case 0:
			return 0, errReplaced
		case 1:
			return st.Size(), nil
		default:
			return 0, errUnsafeState
		}
	}
	size, err := check()
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(raw)) != size {
		return nil, errUnsafeState
	}
	end, err := check()
	if err != nil {
		return nil, err
	}
	if end != size {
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
