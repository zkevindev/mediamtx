package main

import (
	"fmt"
	"net/netip"
	"strconv"
	"strings"
)

func profileAttribute(profile, mode string) (string, error) {
	if profile == "" && mode == "" {
		return "", nil
	}
	if profile != "main" && profile != "sub" {
		return "", fmt.Errorf("expected profile=main or sub")
	}
	index := "0"
	if profile == "sub" {
		index = "1"
	}
	switch mode {
	case "", "stream":
		return "stream:" + index, nil
	case "2022":
		return "streamnumber:" + index, nil
	case "dahua":
		return "streamprofile:" + index, nil
	case "tplink":
		return "streamMode:" + strings.ToUpper(profile), nil
	default:
		return "", fmt.Errorf("unsupported profileMode")
	}
}

// For active TCP, dial only the registered peer, never an arbitrary SDP host.
func videoAnswer(body, peer string, active bool) (string, string, error) {
	var ssrc, addr string
	src, err := netip.ParseAddrPort(peer)
	passive := false
	for line := range strings.SplitSeq(body, "\n") {
		line = strings.TrimSpace(line)
		y, hasSSRC := strings.CutPrefix(line, "y=")
		if !hasSSRC {
			y, hasSSRC = strings.CutPrefix(line, "a=y:")
		}
		if hasSSRC {
			v, e := strconv.ParseUint(y, 10, 32)
			normalized := fmt.Sprintf("%010d", v)
			if e != nil || v == 0 || len(y) > 10 || ssrc != "" && ssrc != normalized {
				return "", "", fmt.Errorf("invalid SSRC answer")
			}
			ssrc = normalized
		}
		if !active {
			continue
		}
		switch {
		case strings.HasPrefix(line, "m="):
			f := strings.Fields(line)
			if len(f) < 4 || addr != "" || f[0] != "m=video" || (f[2] != "TCP/RTP/AVP" && f[2] != "RTP/AVP/TCP") || f[3] != "96" {
				return "", "", fmt.Errorf("expected one TCP PS video answer")
			}
			port, e := strconv.ParseUint(f[1], 10, 16)
			if err != nil || e != nil || port == 0 {
				return "", "", fmt.Errorf("invalid TCP peer")
			}
			addr = netip.AddrPortFrom(src.Addr(), uint16(port)).String()
		case strings.HasPrefix(line, "c="):
			if line != "c=IN IP4 "+src.Addr().String() && line != "c=IN IP4 0.0.0.0" {
				return "", "", fmt.Errorf("unexpected media host")
			}
		case strings.HasPrefix(line, "a=setup:"):
			if line != "a=setup:passive" {
				return "", "", fmt.Errorf("expected passive device")
			}
			passive = true
		}
	}
	if active && (!passive || addr == "") {
		return "", "", fmt.Errorf("missing passive TCP answer")
	}
	return ssrc, addr, nil
}
