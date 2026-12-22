package identity

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io/fs"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// A public record staged before the new private key lets startup finish
// an interrupted first commit without choosing a different node ID.
const pendingRecord = ".identity.pending"

func initialize(dir *os.File) (*Identity, error) {
	pending, err := readEntry(dir, pendingRecord, false)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, ErrCorrupt
	}
	if pending != nil {
		defer pending.close()
		if _, err := parseRecord(pending.data); err != nil {
			return nil, ErrCorrupt
		}
	}
	key, err := readEntry(dir, KeyFile, false)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, ErrCorrupt
	}
	if key != nil {
		defer key.close()
		if pending != nil {
			return finish(dir)
		}
		// A usable key without its record may be a damaged established
		// store. Preserve it. Only an isolated short, incomplete legacy
		// write can be discarded under the original first-run rule.
		names, e := dir.Readdirnames(2)
		if e != nil || len(names) != 1 || names[0] != KeyFile || len(key.data) >= ed25519.SeedSize ||
			bytes.Contains(key.data, []byte("-----")) || key.info.Mode().Perm() != 0600 ||
			!key.current(dir) || !stillHere(dir) || unix.Unlinkat(int(dir.Fd()), KeyFile, 0) != nil {
			return nil, ErrCorrupt
		}
	}
	if pending != nil {
		// No key was ever committed. Only a complete, unchanged public
		// preparation in this private directory may be retired.
		if !pending.current(dir) || !stillHere(dir) || unix.Unlinkat(int(dir.Fd()), pendingRecord, 0) != nil {
			return nil, ErrCorrupt
		}
	}
	if err := prepare(dir); err != nil {
		return nil, err
	}
	return finish(dir)
}

func prepare(dir *os.File) error {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	defer clear(priv)
	node, err := newUUID()
	if err != nil {
		return err
	}
	rec, err := json.MarshalIndent(record{
		Version: recordVersion, NodeID: node,
		PublicKey: base64.StdEncoding.EncodeToString(pub),
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}, "", "  ")
	if err != nil {
		return err
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return err
	}
	defer clear(der)
	encoded := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	defer clear(encoded)
	if err := publish(dir, pendingRecord, append(rec, '\n')); err != nil {
		return err
	}
	return publish(dir, KeyFile, encoded)
}

func finish(dir *os.File) (*Identity, error) {
	id, err := readIdentity(dir, pendingRecord, "", false)
	if err != nil {
		return nil, ErrCorrupt
	}
	fd := int(dir.Fd())
	if unix.Renameat2(fd, pendingRecord, fd, RecordFile, unix.RENAME_NOREPLACE) != nil || dir.Sync() != nil {
		return nil, ErrCorrupt
	}
	current, err := readIdentity(dir, RecordFile, id.NodeID, false)
	if err != nil || !current.PublicKey.Equal(id.PublicKey) {
		return nil, ErrCorrupt
	}
	return current, nil
}

// Write only inside the pinned directory. The new file must actually be
// private before any bytes are written, including on mounted boot media.
func publish(dir *os.File, name string, data []byte) error {
	if (name != pendingRecord && name != KeyFile) || !stillHere(dir) {
		return ErrCorrupt
	}
	suffix, err := newUUID()
	if err != nil {
		return err
	}
	fd := int(dir.Fd())
	tmp := ".identity-" + suffix
	n, err := unix.Openat(fd, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(n), tmp)
	defer f.Close()
	installed := false
	defer func() {
		if !installed {
			_ = unix.Unlinkat(fd, tmp, 0)
		}
	}()
	st, err := f.Stat()
	if err != nil || !regular(st) || st.Mode().Perm() != 0600 {
		return ErrCorrupt
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	now, err := f.Stat()
	if err != nil || !regular(now) || now.Mode().Perm() != 0600 || now.Size() != int64(len(data)) || !stillHere(dir) {
		return ErrCorrupt
	}
	if err := unix.Renameat2(fd, tmp, fd, name, unix.RENAME_NOREPLACE); err != nil {
		return err
	}
	installed = true
	return dir.Sync()
}
