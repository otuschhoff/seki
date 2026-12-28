package helperxml

import (
	"context"
	"encoding/xml"
	"strings"
	"testing"
)

func FuzzHandleXMLAndFraming(f *testing.F) {
	f.Add([]byte(`<HelperCommand Command="ReadClients"/>`))
	f.Add([]byte(`<?xml version="1.0" encoding="iso-8859-1"?><HelperCommand Command="WriteOrderDirect" Client="EXAMPLE" Stream="STREAM01"><Order Command="DateTimeWrite" GID="0" DID="0"/></HelperCommand>`))
	f.Add([]byte("\xef\xbb\xbf" + `<HelperCommand Command="SendDataRecord" Client="EXAMPLE" Stream="STREAM01" GID="0" DID="0">@@ &gt;9</HelperCommand>`))
	f.Add([]byte(`<HelperCommand Command="Unknown">`))
	f.Add([]byte(`<HelperCommand Command="ReadClients"/><Trailing/>`))

	h := NewHandler(nil, nil, nil)
	f.Fuzz(func(t *testing.T, raw []byte) {
		// Framing check must never panic on arbitrary bytes.
		_ = isCompleteHelperFrame(raw)

		resp := h.HandleXML(context.Background(), string(raw))
		if resp == "" {
			t.Fatal("HandleXML returned empty response")
		}
		// Outbound TCP :3001 responses must be strictly single-line (no embedded CR/LF).
		if strings.ContainsAny(resp, "\r\n") {
			t.Fatalf("HandleXML emitted multi-line response: %q", resp)
		}
		// Every response must be valid XML containing <HelperAnswer>.
		if !strings.Contains(resp, "<HelperAnswer") {
			t.Fatalf("HandleXML response missing <HelperAnswer>: %q", resp)
		}
		var ans Answer
		dec := xml.NewDecoder(strings.NewReader(resp))
		dec.CharsetReader = passthroughCharsetReader
		if err := dec.Decode(&ans); err != nil {
			t.Fatalf("HandleXML emitted invalid XML %q: %v", resp, err)
		}
	})
}
