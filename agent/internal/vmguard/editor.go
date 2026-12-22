package vmguard

import (
	"encoding/xml"
	"strings"
	"time"
)

// NamedCPU is shared by registration, the inventory projection and the
// host comparison command. A custom tag alone cannot establish a fixed
// model. A recognized name still needs a separate compatibility test.
func NamedCPU(name string) bool {
	switch strings.ToLower(name) {
	case "host", "host-model", "host-passthrough", "max", "unknown", "default", "native":
		return false
	}
	return model.MatchString(name)
}

// ReadEditMarker consumes only the metadata MOS writes when its XML editor
// saves a domain. The caller verifies the parent, uniqueness and the absence
// of attributes on metadata. Never copy arbitrary namespaced XML into a
// registration or peer request. The timestamp is local to this definition.
func ReadEditMarker(d *xml.Decoder) (string, bool) {
	const stamp = "2006-01-02T15:04:05.000Z"
	const ns = "mos:1"
	remaining := 32
	next := func() xml.Token {
		for remaining > 0 {
			remaining--
			tok, err := d.Token()
			if err != nil {
				return nil
			}
			if text, ok := tok.(xml.CharData); ok && whitespace(string(text)) {
				continue
			}
			return tok
		}
		return nil
	}
	config, ok := next().(xml.StartElement)
	if !ok || config.Name != (xml.Name{Space: ns, Local: "config"}) || len(config.Attr) != 1 ||
		config.Attr[0] != (xml.Attr{Name: xml.Name{Space: "xmlns", Local: "mos"}, Value: ns}) {
		return "", false
	}

	// Token character data lasts only until the next decoder call.
	value := func(local string) string {
		name := xml.Name{Space: ns, Local: local}
		start, ok := next().(xml.StartElement)
		if !ok || start.Name != name || len(start.Attr) != 0 {
			return ""
		}
		text, ok := next().(xml.CharData)
		if !ok || len(text) > len(stamp) {
			return ""
		}
		result := string(text)
		if next() != (xml.EndElement{Name: name}) {
			return ""
		}
		return result
	}
	if value("xmlEdited") != "true" {
		return "", false
	}
	date := value("editedAt")
	parsed, err := time.Parse(stamp, date)
	if err != nil || parsed.Year() == 0 || parsed.Format(stamp) != date ||
		next() != (xml.EndElement{Name: config.Name}) || next() != (xml.EndElement{Name: xml.Name{Local: "metadata"}}) {
		return "", false
	}
	return date, true
}
