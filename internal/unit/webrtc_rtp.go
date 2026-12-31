package unit

import "sync"

// WebRTCRTPPacket is an immutable packetized RTP payload shared across WebRTC readers.
type WebRTCRTPPacket struct {
	Payload []byte
	Marker  bool
}

type sharedWebRTCRTP struct {
	mu             sync.Mutex
	done           bool
	payloadMaxSize int
	packets        []WebRTCRTPPacket
	err            error
}

// ShareWebRTCRTP prepares a live fan-out copy to share WebRTC RTP packetization
// across concurrent readers.
func (u *Unit) ShareWebRTCRTP() {
	u.webrtcRTP = &sharedWebRTCRTP{}
}

// WebRTCRTP returns cached immutable RTP payloads for the requested payloadMaxSize,
// invoking encode at most once per shared unit when payloadMaxSize matches.
func (u *Unit) WebRTCRTP(
	payloadMaxSize int,
	encode func() ([]WebRTCRTPPacket, error),
) ([]WebRTCRTPPacket, error) {
	c := u.webrtcRTP
	if c == nil {
		return encode()
	}

	c.mu.Lock()
	if !c.done {
		c.payloadMaxSize = payloadMaxSize
		c.packets, c.err = encode()
		c.done = true
		packets, err := c.packets, c.err
		c.mu.Unlock()
		return packets, err
	}
	if c.payloadMaxSize == payloadMaxSize {
		packets, err := c.packets, c.err
		c.mu.Unlock()
		return packets, err
	}
	c.mu.Unlock()
	return encode()
}
