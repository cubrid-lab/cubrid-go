package cubrid

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"testing"
)

// bytesConn serves a fixed byte stream as a socket; recv only reads.
type bytesConn struct {
	net.Conn
	r *bytes.Reader
}

func (c bytesConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// FuzzRecvFrame feeds arbitrary bytes to the reader of a reply frame
// (DATA_LENGTH, CAS info, body). It must return exactly the announced bytes, or
// fail because the stream ended early or the length is over the limit.
func FuzzRecvFrame(f *testing.F) {
	frame := func(announced uint32, rest int) []byte {
		return append(binary.BigEndian.AppendUint32(nil, announced), make([]byte, rest)...)
	}
	f.Add(frame(0, SizeCASInfo))
	f.Add(frame(8, SizeCASInfo+8))
	f.Add(frame(8, SizeCASInfo+3))                         // truncated body
	f.Add(frame(recvChunk, SizeCASInfo+recvChunk))         // read in more than one step
	f.Add(frame(uint32(maxResponseLength), SizeCASInfo))   // large announced length, no data
	f.Add(frame(uint32(maxResponseLength)+1, SizeCASInfo)) // over the limit
	f.Add(frame(0xFFFFFFFF, SizeCASInfo))                  // negative as a signed length
	f.Add([]byte{0, 0})                                    // truncated length
	f.Fuzz(func(t *testing.T, stream []byte) {
		c := &conn{socket: bytesConn{r: bytes.NewReader(stream)}}
		data, err := c.recv()
		// A frame is complete when the stream holds everything it announces
		// and the length is within the limit; only then may recv succeed.
		complete := false
		if len(stream) >= SizeDataLength {
			announced := int64(binary.BigEndian.Uint32(stream))
			complete = announced <= maxResponseLength &&
				int64(len(stream)-SizeDataLength) >= announced+SizeCASInfo
		}
		if err != nil {
			if complete {
				t.Fatalf("complete frame refused: %v", err)
			}
			if !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, errMalformedReply) {
				t.Fatalf("unexpected error %T: %v", err, err)
			}
			return
		}
		if !complete {
			t.Fatalf("returned %d bytes for an incomplete or oversized frame", len(data))
		}
		want := int(binary.BigEndian.Uint32(stream)) + SizeCASInfo
		if len(data) != want || !bytes.Equal(data, stream[SizeDataLength:SizeDataLength+want]) {
			t.Fatalf("returned %d bytes, announced %d", len(data), want)
		}
	})
}
