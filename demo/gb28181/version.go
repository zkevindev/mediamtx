package main

import (
	"fmt"
	"strings"

	"github.com/emiago/sipgo/sip"
	"golang.org/x/text/encoding/simplifiedchinese"
)

// GB/T 28181-2022 Annex I. Do not infer the edition from the vendor,
// transport or codecs. A missing version is common on older equipment.
func registrationVersion(req *sip.Request, fallback string) (string, string) {
	version := ""
	if h := req.GetHeader("X-GB-Ver"); h != nil {
		version = strings.TrimSpace(h.Value())
	}
	switch version {
	case "1.0", "1.1":
		return version, "2011"
	case "2.0":
		return version, "2016"
	case "3.0":
		return version, "2022"
	case "":
		if fallback != "" {
			return "", fallback
		}
	}
	return "", "auto"
}

func (p *platform) xmlBody(deviceID, body string) (string, error) {
	p.mu.Lock()
	edition := ""
	if d := p.devices[deviceID]; d != nil {
		edition = d.Edition
	}
	p.mu.Unlock()

	charset := "UTF-8"
	var err error
	switch edition {
	case "2011", "2016":
		charset = "GB2312"
		body, err = simplifiedchinese.GBK.NewEncoder().String(body)
	case "2022":
		charset = "GB18030"
		body, err = simplifiedchinese.GB18030.NewEncoder().String(body)
	}
	if err != nil {
		return "", fmt.Errorf("encode %s message: %w", charset, err)
	}
	return "<?xml version=\"1.0\" encoding=\"" + charset + "\"?>\r\n" + body + "\r\n", nil
}
