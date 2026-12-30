package terminal

// maxBuffer is how much recent output a terminal keeps for browsers that connect
// again. It lives in memory only.
const maxBuffer = 2 << 20

// buffer is the end of an endless stream of output. Offsets count from its start.
type buffer struct {
	data  []byte
	start uint64 // offset of data[0]
}

func (b *buffer) end() uint64 { return b.start + uint64(len(b.data)) }

func (b *buffer) write(p []byte) {
	b.data = append(b.data, p...)
	// Let it grow to twice the size, so most writes copy nothing.
	if drop := len(b.data) - maxBuffer; len(b.data) > 2*maxBuffer {
		b.data = append(make([]byte, 0, 2*maxBuffer+64<<10), b.data[drop:]...)
		b.start += uint64(drop)
	}
}

// read returns a copy of at most limit bytes from offset. ok is false when that part
// is gone or was never written.
func (b *buffer) read(offset uint64, limit int) (p []byte, ok bool) {
	if offset < b.start || offset > b.end() {
		return nil, false
	}
	rest := b.data[offset-b.start:]
	return append([]byte(nil), rest[:min(limit, len(rest))]...), true
}
