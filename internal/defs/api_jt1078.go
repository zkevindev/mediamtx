package defs

import (
	"context"
	"errors"
)

// ErrJT1078Conflict indicates a reserved route, socket or stale session.
var ErrJT1078Conflict = errors.New("JT1078 session conflict")

// APIJT1078Open creates a temporary JT/T 1078 receiver.
type APIJT1078Open struct {
	Stream string `json:"stream"`
	// Decimal SIM. Up to 12 digits uses six BCD bytes, 13..20 uses ten.
	SIM     string `json:"sim"`
	Channel uint8  `json:"channel"`
	// Local listener IP. Defaults to 127.0.0.1.
	IP string `json:"ip"`
	// Zero allocates a dedicated port. Fixed ports can be shared by SIM and channel.
	Port uint16 `json:"port"`
	// tcp (passive, default) or udp.
	Transport string `json:"transport"`
	// Packet numbering. shared (default) for audio and video, separate per track, or all including transparent data.
	SequenceMode string `json:"sequenceMode"`
	// Seconds without matching media or keepalive. Zero disables idle expiry.
	Timeout uint32 `json:"timeout"`
	Record  bool   `json:"record"`
}

// APIJT1078Target identifies a specific generation of a temporary receiver.
type APIJT1078Target struct {
	Stream string `json:"stream"`
	ID     string `json:"id"`
}

// APIJT1078Audio sends one G.711 frame to the current media peer. Set exactly one codec.
type APIJT1078Audio struct {
	Stream string `json:"stream"`
	ID     string `json:"id"`
	// Base64-encoded raw mono A-law, 8 kHz, 1..950 samples.
	PCMA string `json:"pcma,omitempty"`
	// Base64-encoded raw mono mu-law, 8 kHz, 1..950 samples.
	PCMU string `json:"pcmu,omitempty"`
}

// APIJT1078Listener counts traffic for the lifetime of a media socket.
type APIJT1078Listener struct {
	Routes int `json:"routes"`
	// Complete packets and their bytes, including unmatched and filtered traffic.
	Packets uint64 `json:"packets"`
	Bytes   uint64 `json:"bytes"`
	// Packets whose SIM and channel do not match a subscribed route.
	UnknownRoutes uint64 `json:"unknownRoutes"`
	// Transparent data, conflicting senders or route changes on a TCP connection.
	FilteredPackets uint64 `json:"filteredPackets"`
	InvalidPackets  uint64 `json:"invalidPackets"`
	QueueDrops      uint64 `json:"queueDrops"`
}

// APIJT1078Source reports wire counters for one SIM and logical channel.
type APIJT1078Source struct {
	// Effective packet numbering mode (shared, separate or all).
	SequenceMode   string `json:"sequenceMode"`
	LocalAddr      string `json:"localAddr"`
	RemoteAddr     string `json:"remoteAddr"`
	Transport      string `json:"transport"`
	SIM            string `json:"sim"`
	Channel        uint8  `json:"channel"`
	InboundPackets uint64 `json:"inboundPackets"`
	InboundBytes   uint64 `json:"inboundBytes"`
	// Skipped media sequence numbers on TCP or after UDP reordering.
	MissingPackets uint64 `json:"missingPackets"`
	// Buffered UDP packets recovered in order.
	ReorderedPackets uint64 `json:"reorderedPackets"`
	// Late or duplicate UDP packets and filtered TCP duplicates.
	LatePackets uint64 `json:"latePackets"`
	// Video is waiting for a random access frame. Audio may still be online.
	WaitingKeyFrame bool `json:"waitingKeyFrame"`
	// Predictive frames withheld while waiting, excluding incomplete or malformed frames.
	SkippedVideoFrames uint64 `json:"skippedVideoFrames"`
	DecodeErrors       uint64 `json:"decodeErrors"`
	QueueDrops         uint64 `json:"queueDrops"`
	OutboundPackets    uint64 `json:"outboundPackets"`
	OutboundBytes      uint64 `json:"outboundBytes"`
	// Shared by all routes on this transport and local address. Do not sum across paths.
	Listener APIJT1078Listener `json:"listener"`
}

func (*APIJT1078Source) apiStaticSourceTypeSpecific() {}

// APIJT1078Session describes an API-created media receiver.
type APIJT1078Session struct {
	ID      string           `json:"id"`
	Stream  string           `json:"stream"`
	Port    uint16           `json:"port"`
	Timeout uint32           `json:"timeout"`
	Record  bool             `json:"record"`
	Online  bool             `json:"online"`
	Source  *APIJT1078Source `json:"source"`
}

// APIJT1078Manager manages media only. Device signaling stays in the controller.
type APIJT1078Manager interface {
	JT1078Open(context.Context, APIJT1078Open) (*APIJT1078Session, error)
	JT1078Close(context.Context, APIJT1078Target) error
	JT1078KeepAlive(context.Context, APIJT1078Target) error
	JT1078Audio(context.Context, APIJT1078Target, byte, []byte) error
	JT1078List(context.Context, string) ([]APIJT1078Session, error)
}
