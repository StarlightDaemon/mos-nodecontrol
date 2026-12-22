package vmcheck

import (
	"context"
	"encoding/xml"
	"fmt"
	"time"
)

// RuntimeMatches requires exactly one DAC model and an unambiguous KVM
// base label for the independently identified local account. These values
// must never be sent in the public host capabilities or a peer request.
func (p Probe) RuntimeMatches(ctx context.Context, uid, gid uint32) bool {
	if uid == 0 || gid == 0 || uid >= 65534 || gid >= 65534 {
		return false
	}
	if kvm, socket := p.platform(); !kvm || !socket {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	raw, err := p.read(ctx, "capabilities")
	var data struct {
		XMLName xml.Name `xml:"capabilities"`
		Hosts   []struct {
			Models []struct {
				Names  []string `xml:"model"`
				Labels []struct {
					Kind string `xml:"type,attr"`
					Text string `xml:",innerxml"`
				} `xml:"baselabel"`
			} `xml:"secmodel"`
		} `xml:"host"`
	}
	if err != nil || !decodeXML(raw, &data) || len(data.Hosts) != 1 {
		return false
	}
	var models, labels int
	for _, sys := range data.Hosts[0].Models {
		if len(sys.Names) != 1 {
			return false
		}
		if sys.Names[0] != "dac" {
			continue
		}
		models++
		for _, label := range sys.Labels {
			if label.Kind != "kvm" {
				continue
			}
			if label.Text != fmt.Sprintf("+%d:+%d", uid, gid) {
				return false
			}
			labels++
		}
	}
	return models == 1 && labels == 1 && ctx.Err() == nil
}
