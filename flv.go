package main

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
)

// flvHeader announces a video-only stream; printer cameras have no microphone.
var flvHeader = []byte{'F', 'L', 'V', 1, 1, 0, 0, 0, 9, 0, 0, 0, 0}

const (
	tagVideo  = 9
	tagScript = 18
	maxTag    = 8 << 20
)

type flvTag struct {
	kind byte
	ts   uint32
	data []byte
}

func (t *flvTag) keyframe() bool { return t.kind == tagVideo && len(t.data) > 0 && t.data[0]>>4 == 1 }

// config reports whether the tag carries decoder parameters (SPS/PPS), not a picture.
func (t *flvTag) config() bool {
	return t.kind == tagVideo && len(t.data) > 1 && (t.data[0]&15 == 7 || t.data[0]&15 == 12) && t.data[1] == 0
}

func (t *flvTag) encode(ts uint32) []byte {
	n := len(t.data)
	b := make([]byte, 11+n+4)
	b[0] = t.kind
	b[1], b[2], b[3] = byte(n>>16), byte(n>>8), byte(n)
	b[4], b[5], b[6], b[7] = byte(ts>>16), byte(ts>>8), byte(ts), byte(ts>>24)
	copy(b[11:], t.data)
	binary.BigEndian.PutUint32(b[11+n:], uint32(11+n))
	return b
}

type flvReader struct{ r *bufio.Reader }

func newFLVReader(r io.Reader) (*flvReader, error) {
	br := bufio.NewReaderSize(r, 64<<10)
	h := make([]byte, 9)
	if _, err := io.ReadFull(br, h); err != nil {
		return nil, err
	}
	if string(h[:3]) != "FLV" {
		return nil, say("to nie jest strumień FLV", "this is not an FLV stream")
	}
	skip := int64(binary.BigEndian.Uint32(h[5:])) - 9 + 4
	if skip < 4 || skip > 1024 {
		return nil, say("uszkodzony nagłówek FLV", "damaged FLV header")
	}
	if _, err := io.CopyN(io.Discard, br, skip); err != nil {
		return nil, err
	}
	return &flvReader{br}, nil
}

func (f *flvReader) next() (*flvTag, error) {
	var h [11]byte
	if _, err := io.ReadFull(f.r, h[:]); err != nil {
		return nil, err
	}
	n := int(h[1])<<16 | int(h[2])<<8 | int(h[3])
	if k := h[0]; (k != 8 && k != tagVideo && k != tagScript) || n > maxTag {
		return nil, say(fmt.Sprintf("uszkodzony strumień FLV (znacznik %d)", h[0]), fmt.Sprintf("damaged FLV stream (tag %d)", h[0]))
	}
	b := make([]byte, n+4)
	if _, err := io.ReadFull(f.r, b); err != nil {
		return nil, err
	}
	ts := uint32(h[7])<<24 | uint32(h[4])<<16 | uint32(h[5])<<8 | uint32(h[6])
	return &flvTag{h[0], ts, b[:n:n]}, nil
}
