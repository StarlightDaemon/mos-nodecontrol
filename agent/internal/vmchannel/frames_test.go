package vmchannel

import (
	"bytes"
	"encoding/binary"
	"io"
	"testing"
)

func TestLiveFramesBoundsAndTermination(t *testing.T) {
	ok := func() error { return nil }
	deny := func() error { return errChannel }
	payload := bytes.Repeat([]byte{9}, blockSize+3)
	limit := uint64(len(payload))
	var wire, got bytes.Buffer
	if sendFrames(&wire, bytes.NewReader(payload), limit, true, ok) != nil || receiveFrames(&got, bytes.NewReader(wire.Bytes()), limit, true, ok) != nil || !bytes.Equal(got.Bytes(), payload) {
		t.Fatal("lost bytes at record boundary")
	}
	for _, n := range []int{0, 1, 3, 4, 5, blockSize + 4, wire.Len() - 4, wire.Len() - 1} {
		if receiveFrames(io.Discard, bytes.NewReader(wire.Bytes()[:n]), limit, true, ok) == nil {
			t.Fatal("truncated payload", n)
		}
	}
	for _, n := range []uint32{0, blockSize + 1, ^uint32(0)} {
		bad := binary.BigEndian.AppendUint32(nil, n)
		got.Reset()
		if receiveFrames(&got, bytes.NewReader(bad), limit, true, ok) == nil || got.Len() != 0 {
			t.Fatal("invalid first record")
		}
	}
	if sendFrames(io.Discard, bytes.NewReader(payload), limit-1, true, ok) == nil ||
		receiveFrames(io.Discard, bytes.NewReader(wire.Bytes()), limit-1, true, ok) == nil {
		t.Fatal("exceeded budget across records")
	}
	got.Reset()
	if sendFrames(&got, bytes.NewReader(payload), limit, true, deny) == nil || got.Len() != 0 ||
		receiveFrames(&got, bytes.NewReader(wire.Bytes()), limit, true, deny) == nil || got.Len() != 0 {
		t.Fatal("passed data after revocation")
	}
	wire.Reset()
	if sendFrames(&wire, bytes.NewReader(nil), limit, true, ok) == nil || wire.Len() != 0 ||
		sendFrames(&wire, bytes.NewReader(nil), limit, false, ok) != nil || receiveFrames(io.Discard, &wire, limit, false, ok) != nil {
		t.Fatal("incorrect empty direction")
	}
}
