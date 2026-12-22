package vmchannel

import (
	"encoding/binary"
	"io"
)

// Bound each buffered record, even if a peer sends an impossible length.
// A zero length ends that direction. EOF alone is never a completion.
const blockSize = 64 << 10

func sendFrames(w io.Writer, local io.Reader, budget uint64, required bool, check func() error) error {
	var frame [4 + blockSize]byte
	sent := false
	for {
		n, err := local.Read(frame[4:])
		if err != nil && err != io.EOF || n == 0 && err == nil || uint64(n) > budget {
			return errChannel
		}
		if n != 0 {
			binary.BigEndian.PutUint32(frame[:4], uint32(n))
			if check() != nil || writeAll(w, frame[:4+n]) != nil {
				return errChannel
			}
			budget -= uint64(n)
			sent = true
		}
		if err == io.EOF {
			if required && !sent || check() != nil {
				return errChannel
			}
			return writeAll(w, []byte{0, 0, 0, 0})
		}
	}
}

func receiveFrames(w io.Writer, remote io.Reader, budget uint64, required bool, check func() error) error {
	var header [4]byte
	var block [blockSize]byte
	received := false
	for {
		if _, err := io.ReadFull(remote, header[:]); err != nil {
			return errChannel
		}
		n := binary.BigEndian.Uint32(header[:])
		if n > blockSize || uint64(n) > budget {
			return errChannel
		}
		if n == 0 {
			if required && !received || check() != nil {
				return errChannel
			}
			return nil
		}
		if _, err := io.ReadFull(remote, block[:n]); err != nil || check() != nil || writeAll(w, block[:n]) != nil {
			return errChannel
		}
		budget -= uint64(n)
		received = true
	}
}

func writeAll(w io.Writer, p []byte) error {
	if n, err := w.Write(p); err != nil || n != len(p) {
		return errChannel
	}
	return nil
}
