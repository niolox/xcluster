package upnp

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const desc = `<?xml version="1.0"?>
<root xmlns="urn:schemas-upnp-org:device-1-0">
 <device>
  <deviceType>urn:schemas-upnp-org:device:InternetGatewayDevice:1</deviceType>
  <deviceList><device>
   <deviceType>urn:schemas-upnp-org:device:WANDevice:1</deviceType>
   <deviceList><device>
    <deviceType>urn:schemas-upnp-org:device:WANConnectionDevice:1</deviceType>
    <serviceList><service>
     <serviceType>urn:schemas-upnp-org:service:WANIPConnection:1</serviceType>
     <controlURL>/ctl/IPConn</controlURL>
    </service></serviceList>
   </device></deviceList>
  </device></deviceList>
 </device>
</root>`

type fakeRouter struct {
	wanIP    string
	mappings map[string]string
	actions  []string
	refuse   bool
}

func (f *fakeRouter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/desc.xml":
		io.WriteString(w, desc)
	case "/ctl/IPConn":
		action := r.Header.Get("SOAPAction")
		f.actions = append(f.actions, action)
		b, _ := io.ReadAll(r.Body)
		body := string(b)
		if f.refuse {
			w.WriteHeader(500)
			io.WriteString(w, `<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><s:Fault><detail><UPnPError xmlns="urn:schemas-upnp-org:control-1-0"><errorCode>606</errorCode><errorDescription>Action not authorized</errorDescription></UPnPError></detail></s:Fault></s:Body></s:Envelope>`)
			return
		}
		switch {
		case strings.HasSuffix(action, `#GetExternalIPAddress"`):
			io.WriteString(w, `<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><u:GetExternalIPAddressResponse xmlns:u="urn:schemas-upnp-org:service:WANIPConnection:1"><NewExternalIPAddress>`+f.wanIP+`</NewExternalIPAddress></u:GetExternalIPAddressResponse></s:Body></s:Envelope>`)
		case strings.HasSuffix(action, `#AddPortMapping"`):
			f.mappings[between(body, "<NewExternalPort>", "<")] = between(body, "<NewInternalClient>", "<") + ":" + between(body, "<NewInternalPort>", "<")
			io.WriteString(w, `<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body/></s:Envelope>`)
		case strings.HasSuffix(action, `#DeletePortMapping"`):
			delete(f.mappings, between(body, "<NewExternalPort>", "<"))
			io.WriteString(w, `<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body/></s:Envelope>`)
		}
	default:
		http.NotFound(w, r)
	}
}

func between(s, a, b string) string {
	i := strings.Index(s, a)
	if i < 0 {
		return ""
	}
	s = s[i+len(a):]
	j := strings.Index(s, b)
	if j < 0 {
		return s
	}
	return s[:j]
}

func TestGateway(t *testing.T) {
	f := &fakeRouter{wanIP: "100.72.1.9", mappings: map[string]string{}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	ctx := context.Background()
	g, err := Load(ctx, srv.URL+"/desc.xml", srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	if g.ControlURL != srv.URL+"/ctl/IPConn" || !strings.Contains(g.ServiceType, "WANIPConnection") || g.LocalIP == "" {
		t.Fatalf("gateway %+v", g)
	}
	ip, err := g.ExternalIP(ctx)
	if err != nil || ip != "100.72.1.9" {
		t.Fatalf("ip %q err %v", ip, err)
	}
	if err := g.AddPortMapping(ctx, "tcp", 443, 8443, "metaflare", time.Hour); err != nil {
		t.Fatal(err)
	}
	if f.mappings["443"] != g.LocalIP+":8443" {
		t.Fatalf("mappings %v", f.mappings)
	}
	if err := g.DeletePortMapping(ctx, "tcp", 443); err != nil || len(f.mappings) != 0 {
		t.Fatalf("delete: %v %v", err, f.mappings)
	}
	f.refuse = true
	if err := g.AddPortMapping(ctx, "tcp", 80, 80, "x", 0); err == nil || !strings.Contains(err.Error(), "606") {
		t.Fatalf("refusal: %v", err)
	}
}

func TestParseLocation(t *testing.T) {
	resp := "HTTP/1.1 200 OK\r\nCACHE-CONTROL: max-age=120\r\nST: urn:schemas-upnp-org:device:InternetGatewayDevice:1\r\nLOCATION: http://192.168.178.1:49000/igddesc.xml\r\n\r\n"
	if got := parseLocation([]byte(resp)); got != "http://192.168.178.1:49000/igddesc.xml" {
		t.Fatalf("got %q", got)
	}
	other := "HTTP/1.1 200 OK\r\nST: urn:schemas-upnp-org:device:MediaRenderer:1\r\nLOCATION: http://x/\r\n\r\n"
	if parseLocation([]byte(other)) != "" {
		t.Fatal("non-gateway accepted")
	}
}
