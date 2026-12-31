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
	// Reply to sender reports on the dedicated RTP/UDP socket.
	RTCPMux bool `json:"rtcpMux,omitempty"`
	// UDP gap wait in milliseconds. Zero selects 80 ms.
	ReorderDelayMS uint16 `json:"reorderDelayMs,omitempty"`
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

// APIGB28181Update corrects a temporary receiver before its first packet.
type APIGB28181Update struct {
	Stream string `json:"stream"`
	ID     string `json:"id"`
	SSRC   string `json:"ssrc"`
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
	// Reply to sender reports on the dedicated RTP/UDP socket.
	RTCPMux bool `json:"rtcpMux,omitempty"`
	// UDP gap wait in milliseconds. Zero selects 80 ms.
	ReorderDelayMS uint16    `json:"reorderDelayMs,omitempty"`
	ID             string    `json:"id"`
	Stream         string    `json:"stream"`
	Created        time.Time `json:"created"`
	LocalAddr      string    `json:"localAddr"`
	RemoteAddr     string    `json:"remoteAddr"`
	Port           uint16    `json:"port"`
	SSRC           string    `json:"ssrc"`
	PayloadType    uint8     `json:"payloadType"`
	Passthrough    bool      `json:"passthrough"`
	Transport      string    `json:"transport"`
	Multiplex      bool      `json:"multiplex"`
	Timeout        uint32    `json:"timeout"`
	ReaderCount    int64     `json:"readerCount"`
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
	// Raw G.711 RTP (PCMA or PCMU) instead of PS.
	AudioRTP string `json:"audioRTP,omitempty"`
	// Send RTCP sender reports on the dedicated UDP socket.
	RTCPMux bool `json:"rtcpMux,omitempty"`
	// Seconds without a matching receiver report before closing. Zero disables expiry.
	RTCPTimeout uint32 `json:"rtcpTimeout,omitempty"`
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
	RTCPSenderReports   uint64   `json:"rtcpSenderReports,omitempty"`
	RTCPReceiverReports uint64   `json:"rtcpReceiverReports,omitempty"`
	RTCPFractionLost    *float64 `json:"rtcpFractionLost,omitempty"`
	RTCPJitterMS        *float64 `json:"rtcpJitterMs,omitempty"`
	RTCPRoundTripMS     *float64 `json:"rtcpRoundTripMs,omitempty"`
	// Raw G.711 RTP (PCMA or PCMU) instead of PS.
	AudioRTP string `json:"audioRTP,omitempty"`
	// Send RTCP sender reports on the dedicated UDP socket.
	RTCPMux bool `json:"rtcpMux,omitempty"`
	// Seconds without a matching receiver report before closing. Zero disables expiry.
	RTCPTimeout uint32 `json:"rtcpTimeout,omitempty"`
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

// APIGB28181Recording describes media written for a receiver.
type APIGB28181Recording struct {
	ID               string  `json:"id"`
	Stream           string  `json:"stream"`
	RecordedDuration float64 `json:"recordedDuration"`
	RecordedBytes    int64   `json:"recordedBytes"`
	SegmentCount     int     `json:"segmentCount"`
	LastSegment      string  `json:"lastSegment,omitempty"`
	Finalized        bool    `json:"finalized"`
}

// APIGB28181Manager controls temporary sessions independently of configuration files.
type APIGB28181Manager interface {
	GB28181Open(context.Context, APIGB28181Open) (*APIGB28181Session, error)
	GB28181Recording(context.Context, string) (APIGB28181Recording, error)
	GB28181Update(context.Context, APIGB28181Update) error
	GB28181KeepAlive(context.Context, APIGB28181KeepAlive) error
	GB28181Close(context.Context, APIGB28181Close) error
	GB28181List(context.Context, string) ([]APIGB28181Session, error)
	GB28181SendOpen(context.Context, APIGB28181SendOpen) (*APIGB28181SendSession, error)
	GB28181SendClose(context.Context, APIGB28181SendClose) error
	GB28181SendList(context.Context, string) ([]APIGB28181SendSession, error)
	GB28181SendGet(context.Context, string) (*APIGB28181SendSession, error)
}
