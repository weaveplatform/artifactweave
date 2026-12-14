package sandbox

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"
)

func FuzzReadFrame(f *testing.F) {
	var all bytes.Buffer
	for _, m := range sampleMessages() {
		start := all.Len()
		if err := WriteFrame(&all, m); err != nil {
			f.Fatal(err)
		}
		f.Add(slices.Clone(all.Bytes()[start:]))
	}
	f.Add(all.Bytes())
	malformed := malformedFrames()
	for _, name := range slices.Sorted(maps.Keys(malformed)) {
		f.Add(malformed[name])
	}
	f.Add(binary.BigEndian.AppendUint32(nil, MaxFrame+1))
	f.Add(frame(`{"type":"run","data":` + strings.Repeat("[", 10000) + "0" + strings.Repeat("]", 10000) + "}"))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 64<<10 {
			return
		}
		r := bytes.NewReader(data)
		for {
			before := r.Len()
			tail := data[len(data)-before:]
			m, err := ReadFrame(r)
			if len(tail) >= frameHeader && binary.BigEndian.Uint32(tail) > MaxFrame {
				if !errors.Is(err, ErrProtocol) || before-r.Len() != frameHeader {
					t.Fatal("oversized length was not refused after exactly four bytes")
				}
			}
			if err != nil {
				eof, protocol := errors.Is(err, io.EOF), errors.Is(err, ErrProtocol)
				if eof == protocol || eof != (before == 0) {
					t.Fatal("end of stream and protocol refusals must be distinguishable at the frame boundary")
				}
				return
			}
			if before-r.Len() < frameHeader {
				t.Fatal("successful read did not consume a frame prefix")
			}
			checkFrameRoundTrip(t, m)
		}
	})
}

func checkFrameRoundTrip(t *testing.T, m Message) {
	t.Helper()
	var first, second bytes.Buffer
	if err := WriteFrame(&first, m); err != nil {
		if !errors.Is(err, ErrProtocol) {
			t.Fatal("unexpected error re-encoding a parsed frame")
		}
		return
	}
	r := bytes.NewReader(first.Bytes())
	again, err := ReadFrame(r)
	if err != nil || r.Len() != 0 {
		t.Fatal("re-encoded message did not read back as one frame")
	}
	if err := WriteFrame(&second, again); err != nil || !bytes.Equal(first.Bytes(), second.Bytes()) {
		t.Fatal("frame encoding changed after round trip")
	}
}
