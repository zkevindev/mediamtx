package defs

// APIPathDiagnostics summarizes two observations of a single live path.
type APIPathDiagnostics struct {
	Name               string   `json:"name"`
	Status             string   `json:"status"`
	Issues             []string `json:"issues"`
	Online             bool     `json:"online"`
	Source             string   `json:"source"`
	Transport          string   `json:"transport,omitempty"`
	Codecs             []string `json:"codecs"`
	SampleSeconds      float64  `json:"sampleSeconds"`
	Readers            uint64   `json:"readers"`
	Bitrate            float64  `json:"bitrate"`
	OutboundBitrate    float64  `json:"outboundBitrate"`
	FPS                *float64 `json:"fps,omitempty"`
	FrameErrors        uint64   `json:"frameErrors"`
	Packets            *uint64  `json:"packets,omitempty"`
	Lost               uint64   `json:"lost"`
	PacketLossRate     *float64 `json:"packetLossRate,omitempty"`
	Reordered          uint64   `json:"reordered"`
	Late               uint64   `json:"late"`
	QueueDrops         uint64   `json:"queueDrops"`
	DecodeErrors       uint64   `json:"decodeErrors"`
	InvalidPackets     uint64   `json:"invalidPackets"`
	WaitingKeyFrame    bool     `json:"waitingKeyFrame"`
	JitterMS           *float64 `json:"jitterMs,omitempty"`
	GOPDuration        *float64 `json:"gopDuration,omitempty"`
	AudioVideoOffsetMS *float64 `json:"audioVideoOffsetMs,omitempty"`
	TimestampRepairs   uint64   `json:"timestampRepairs"`
}
