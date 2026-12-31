package unit

import (
	"encoding/binary"
	"fmt"
	"slices"
	"sync"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
)

type sharedAVCC struct {
	once   sync.Once
	source bool
	data   []byte
	err    error
}

// SetSingleAVCC attaches an immutable length-prefixed view before publication.
// Remuxing may still replace or prepend NALUs, so check identity on use.
func (u *Unit) SetSingleAVCC(data []byte) {
	if len(data) > 4 && int(binary.BigEndian.Uint32(data)) == len(data)-4 {
		u.SetSourceAVCC(data)
	}
}

// SetSourceAVCC attaches the original, immutable AVCC sample. Remuxing
// may filter or replace NALUs before delivery, so validate it on use.
func (u *Unit) SetSourceAVCC(data []byte) {
	if len(data) > 4 {
		u.avcc = &sharedAVCC{source: true, data: slices.Clip(data)}
	}
}

func (u *Unit) videoAU() (h264.AVCC, bool) {
	switch v := u.Payload.(type) {
	case PayloadH264:
		return h264.AVCC(v), true
	case PayloadH265:
		return h264.AVCC(v), true
	}
	return nil, false
}

// HasSingleAVCC reports whether the view still covers the entire payload.
func (u *Unit) HasSingleAVCC() bool {
	au, _ := u.videoAU()
	return len(au) == 1 && u.HasSourceAVCC()
}

// HasSourceAVCC reports whether the original sample still covers the whole AU.
func (u *Unit) HasSourceAVCC() bool {
	if u.avcc == nil || !u.avcc.source {
		return false
	}
	au, _ := u.videoAU()
	return u.avcc.matches(au)
}

func (c *sharedAVCC) matches(au h264.AVCC) bool {
	data := c.data
	for _, nalu := range au {
		if len(nalu) == 0 || len(data) < 4+len(nalu) ||
			&data[4] != &nalu[0] || int(binary.BigEndian.Uint32(data)) != len(nalu) {
			return false
		}
		data = data[4+len(nalu):]
	}
	return len(data) == 0
}

// ShareAVCC prepares a live fan-out copy before publishing it to readers.
// Timeline copies share the pointer, but the GOP history never retains it.
func (u *Unit) ShareAVCC() {
	u.avcc = &sharedAVCC{}
}

// AVCC returns a read-only length-prefixed H264 or H265 access unit.
// HTTP outputs put leading parameter sets in a separate configuration record.
func (u *Unit) AVCC(skip int) ([]byte, error) {
	au, ok := u.videoAU()
	if !ok {
		return nil, fmt.Errorf("invalid AVCC payload %T", u.Payload)
	}
	if skip < 0 || skip > len(au) {
		return nil, fmt.Errorf("invalid AVCC prefix length: %d", skip)
	}
	c := u.avcc
	if c == nil || (c.source && !c.matches(au)) {
		return au[skip:].Marshal()
	}
	if !c.source {
		c.once.Do(func() {
			c.data, c.err = au.Marshal()
		})
	}
	if c.err != nil {
		return nil, c.err
	}
	offset := 0
	for _, nalu := range au[:skip] {
		offset += 4 + len(nalu)
	}
	return c.data[offset:], nil
}
