package test

import (
	"github.com/bluenviron/mediamtx/internal/defs"
	"github.com/bluenviron/mediamtx/internal/logger"
	"github.com/bluenviron/mediamtx/internal/stream"
	"github.com/bluenviron/mediamtx/internal/unit"
)

// StaticSourceParent is a dummy static source parent.
type StaticSourceParent struct {
	stream *stream.Stream
	reader *stream.Reader
	Unit   chan *unit.Unit
	// Wait for the first complete access unit when testing fragmented RTP.
	SkipEmpty bool
}

// Log implements logger.Writer.
func (*StaticSourceParent) Log(logger.Level, string, ...any) {}

// Initialize initializes StaticSourceParent.
func (p *StaticSourceParent) Initialize() {
	p.Unit = make(chan *unit.Unit)
}

// Close closes StaticSourceParent.
func (p *StaticSourceParent) Close() {
	if p.stream != nil {
		p.stream.RemoveReader(p.reader)
		p.stream.Close()
	}
}

// SetReady implements parent.
func (p *StaticSourceParent) SetReady(req defs.PathSourceStaticSetReadyReq) defs.PathSourceStaticSetReadyRes {
	p.stream = &stream.Stream{
		OrigDesc:          req.Desc,
		WriteQueueSize:    512,
		UDPMaxPayloadSize: 1462,
		ReplaceNTP:        req.ReplaceNTP,
		Parent:            p,
	}
	err := p.stream.Initialize()
	if err != nil {
		panic(err)
	}

	subStream := &stream.SubStream{
		Stream:        p.stream,
		UseRTPPackets: req.UseRTPPackets,
	}
	err = subStream.Initialize()
	if err != nil {
		panic("should not happen")
	}

	p.reader = &stream.Reader{Parent: NilLogger}

	p.reader.OnData(
		req.Desc.Medias[0],
		req.Desc.Medias[0].Formats[0],
		func(u *unit.Unit) error {
			if p.SkipEmpty && u.NilPayload() {
				return nil
			}
			p.Unit <- u
			close(p.Unit)
			return nil
		})

	p.stream.AddReader(p.reader)

	return defs.PathSourceStaticSetReadyRes{SubStream: subStream}
}
