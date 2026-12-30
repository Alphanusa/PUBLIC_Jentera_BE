package terminal

import (
	"bytes"
	"testing"
)

func TestBufferKeepsTheEndUnderItsOffsets(t *testing.T) {
	var b buffer
	var all []byte
	chunk := make([]byte, 100_003)
	for i := range 60 {
		for j := range chunk {
			chunk[j] = byte(i + j)
		}
		b.write(chunk)
		all = append(all, chunk...)
	}
	if b.end() != uint64(len(all)) || len(b.data) < maxBuffer || len(b.data) > 2*maxBuffer {
		t.Fatalf("holds %d bytes up to %d, want %d to %d up to %d", len(b.data), b.end(), maxBuffer, 2*maxBuffer, len(all))
	}
	offset := b.start + 12345
	if got, ok := b.read(offset, 5000); !ok || !bytes.Equal(got, all[offset:offset+5000]) {
		t.Error("read returned other bytes than were written at that offset")
	}
	if got, ok := b.read(b.end(), 10); !ok || len(got) != 0 {
		t.Error("reading at the end must wait for more, not fail")
	}
	for _, offset := range []uint64{b.start - 1, b.end() + 1} {
		if _, ok := b.read(offset, 10); ok {
			t.Errorf("read at %d succeeded, but the buffer is %d to %d", offset, b.start, b.end())
		}
	}
}
