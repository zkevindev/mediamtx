package defs

import (
	"context"
	"errors"
	"time"
)

// ErrGB28181Conflict indicates a stream or socket is already in use.
var ErrGB28181Conflict = errors.New("GB28181 session conflict")

// ErrGB28181SessionNotFound indicates no matching GB28181 session exists.
var ErrGB28181SessionNotFound = errors.New("GB28181 session not found")

// APIGB28181SendState is the state of a temporary GB28181 PS/RTP sender session.
type APIGB28181SendState string

// GB28181 sender states.
const (
	APIGB28181SendStateWaiting   APIGB28181SendState = "waiting"
	APIGB28181SendStateStreaming APIGB28181SendState = "streaming"
	APIGB28181SendStateError     APIGB28181SendState = "error"
)

// APIGB28181Open describes a temporary media receiver.
type APIGB28181Open struct {
	// Path name used for playback, for example gb/cam01.
	Stream string `json:"stream"`
	// Local IP for listeners. Defaults to 0.0.0.0.
	IP string `json:"ip"`
	// Listening port. Zero selects an available port.
	Port uint16 `json:"port"`
	// Nonzero uint32 as a decimal string. Empty generates a live SSRC.
	SSRC string `json:"ssrc"`
	// Expected RTP payload type, from 96 to 127. Defaults to 96.
	PayloadType uint8 `json:"payloadType"`
	// Publish the original PS/90000 RTP packets without demultiplexing. Incompatible with recording.
	Passthrough bool `json:"passthrough"`
	// udp (default), tcp-passive (alias tcp) or tcp-active.
	Transport string `json:"transport"`
	// Required peer IP:port for tcp-active only.
	RemoteAddr string `json:"remoteAddr"`
	// Share a listener by SSRC. Only for UDP and passive TCP.
	Multiplex bool `json:"multiplex"`
	// Enable recording for this receiver. False inherits the path default.
	Record bool `json:"record"`
	// Seconds without matching RTP or a keepalive before removal. Zero disables idle expiry.
	Timeout uint32 `json:"timeout"`
}

// APIGB28181KeepAlive refreshes one specific receiver.
type APIGB28181KeepAlive struct {
	Stream string `json:"stream"`
	// Required session ID returned by open.
	ID string `json:"id"`
}

// APIGB28181Close can target a specific generation of a stream.
type APIGB28181Close struct {
	Stream string `json:"stream"`
	// Optional ID from open. Refuses to close a newer session with the same name.
	ID string `json:"id"`
}

// APIGB28181Session describes a bound listener or an established outgoing TCP connection.
type APIGB28181Session struct {
	ID          string    `json:"id"`
	Stream      string    `json:"stream"`
	Created     time.Time `json:"created"`
	LocalAddr   string    `json:"localAddr"`
	RemoteAddr  string    `json:"remoteAddr"`
	Port        uint16    `json:"port"`
	SSRC        string    `json:"ssrc"`
	PayloadType uint8     `json:"payloadType"`
	Passthrough bool      `json:"passthrough"`
	Transport   string    `json:"transport"`
	Multiplex   bool      `json:"multiplex"`
	Timeout     uint32    `json:"timeout"`
	// Matching RTP packets received, excluding receiver keepalives.
	InboundRTPPackets uint64 `json:"inboundRTPPackets"`
	// Effective recording configuration, independent of media availability.
	Record bool `json:"record"`
	// True for bound listeners and false for outgoing TCP.
	Listening bool `json:"listening"`
	// True when the media stream is online.
	Online bool `json:"online"`
	// True while waiting for a random access frame at startup or after video damage or a codec change.
	WaitingKeyFrame bool `json:"waitingKeyFrame,omitempty"`
	// Predictive video frames withheld while waiting for a random access frame.
	SkippedVideoFrames uint64 `json:"skippedVideoFrames"`
}

// APIGB28181SendOpen describes a temporary PS/RTP sender for GB28181 cascade.
type APIGB28181SendOpen struct {
	// Source path name to read from, for example gb/cam01.
	Stream string `json:"stream"`
	// udp (default), tcp-active (alias tcp) or tcp-passive.
	Transport string `json:"transport"`
	// Peer IP:port. Required for udp and tcp-active; omitted for tcp-passive.
	RemoteAddr string `json:"remoteAddr"`
	// Local IP to bind. Defaults to 0.0.0.0.
	LocalIP string `json:"localIP"`
	// Local port to bind. Zero selects an available port.
	LocalPort uint16 `json:"localPort"`
	// Share one local UDP socket across multiple senders with the same localIP and requested localPort.
	Multiplex bool `json:"multiplex"`
	// Required nonzero uint32 SSRC as a decimal string.
	SSRC string `json:"ssrc"`
	// RTP payload type, from 96 to 127. Defaults to 96.
	PayloadType uint8 `json:"payloadType"`
	// Skip audio tracks when sending. Unavailable for PS passthrough.
	OnlyVideo bool `json:"onlyVideo"`
	// Skip video tracks and send audio only. Unavailable for PS passthrough.
	OnlyAudio bool `json:"onlyAudio"`
	// Seconds to wait for a tcp-passive peer connection before closing. Defaults to 30.
	Timeout uint32 `json:"timeout"`
}

// APIGB28181SendClose stops one or more temporary sender sessions.
type APIGB28181SendClose struct {
	// Session ID returned by open. When empty, Stream (and optional SSRC) is used.
	ID string `json:"id"`
	// Source path name to close senders for when ID is omitted.
	Stream string `json:"stream"`
	// Optional SSRC filter when closing by Stream.
	SSRC string `json:"ssrc"`
}

// APIGB28181SendSession describes an active GB28181 PS/RTP sender session.
type APIGB28181SendSession struct {
	// Selected tracks for the unified statistics snapshot.
	Codecs             []string            `json:"-"`
	ID                 string              `json:"id"`
	Stream             string              `json:"stream"`
	Created            time.Time           `json:"created"`
	State              APIGB28181SendState `json:"state"`
	Transport          string              `json:"transport"`
	LocalAddr          string              `json:"localAddr"`
	LocalPort          uint16              `json:"localPort"`
	Multiplex          bool                `json:"multiplex"`
	RemoteAddr         string              `json:"remoteAddr"`
	SSRC               string              `json:"ssrc"`
	PayloadType        uint8               `json:"payloadType"`
	Passthrough        bool                `json:"passthrough"`
	OnlyVideo          bool                `json:"onlyVideo"`
	OnlyAudio          bool                `json:"onlyAudio"`
	Timeout            uint32              `json:"timeout"`
	OutboundBytes      uint64              `json:"outboundBytes"`
	OutboundRTPPackets uint64              `json:"outboundRTPPackets"`
	// Additional packets emitted by splitting PS over UDP, included in outboundRTPPackets.
	ExtraRTPPackets uint64 `json:"extraRTPPackets"`
	// PS packets that could not fit the UDP limit even after splitting.
	OversizedRTPPacketsDropped uint64 `json:"oversizedRTPPacketsDropped"`
	OutboundFramesDiscarded    uint64 `json:"outboundFramesDiscarded"`
	LastError                  string `json:"lastError"`
}

// APIGB28181SendSessionList is a paginated list of GB28181 sender sessions.
type APIGB28181SendSessionList struct {
	ItemCount int                     `json:"itemCount"`
	PageCount int                     `json:"pageCount"`
	Items     []APIGB28181SendSession `json:"items"`
}

// APIGB28181Manager controls temporary sessions independently of configuration files.
type APIGB28181Manager interface {
	GB28181Open(context.Context, APIGB28181Open) (*APIGB28181Session, error)
	GB28181KeepAlive(context.Context, APIGB28181KeepAlive) error
	GB28181Close(context.Context, APIGB28181Close) error
	GB28181List(context.Context, string) ([]APIGB28181Session, error)
	GB28181SendOpen(context.Context, APIGB28181SendOpen) (*APIGB28181SendSession, error)
	GB28181SendClose(context.Context, APIGB28181SendClose) error
	GB28181SendList(context.Context, string) ([]APIGB28181SendSession, error)
	GB28181SendGet(context.Context, string) (*APIGB28181SendSession, error)
}
