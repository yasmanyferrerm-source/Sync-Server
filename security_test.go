package main

import (
	"bytes"
	"net/http"
	"strings"
	"sync"
	"testing"
)

// raw sends a request with a chosen Host header and returns the status and body.
func (x *tsrv) raw(method, path, host string, body []byte, hdr map[string]string) (int, http.Header, string) {
	x.t.Helper()
	req, _ := http.NewRequest(method, x.srv.URL+path, bytes.NewReader(body))
	if host != "" {
		req.Host = host
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		x.t.Fatal(err)
	}
	defer resp.Body.Close()
	var b bytes.Buffer
	_, _ = b.ReadFrom(resp.Body)
	return resp.StatusCode, resp.Header, b.String()
}

func TestPairingCodeOnlyOnServerPC(t *testing.T) {
	x := newTest(t, false)
	_, _, body := x.raw("GET", "/status.json", "", nil, nil)
	if !strings.Contains(body, `"code":"`+testCode+`"`) {
		t.Fatalf("server PC should see the code: %s", body)
	}
	// a web page whose own name points at 127.0.0.1 (DNS rebinding)
	_, _, body = x.raw("GET", "/status.json", "evil.example:8787", nil, nil)
	if strings.Contains(body, testCode) {
		t.Fatalf("another site's page got the pairing code: %s", body)
	}
	c, _, _ := x.raw("GET", "/api/owner/companies", "evil.example:8787", nil, map[string]string{"X-Sync-Code": testCode})
	if c != 403 {
		t.Fatalf("owner tools answered another site's page: %d", c)
	}
}

func TestStopAndTestPrintOnlyOnServerPC(t *testing.T) {
	x := newTest(t, false)
	tunnel := map[string]string{"Cf-Connecting-Ip": "203.0.113.9"}
	if c, _, _ := x.raw("POST", "/api/shutdown", "", nil, tunnel); c != 403 {
		t.Fatalf("shutdown through the tunnel: %d", c)
	}
	if c, _, _ := x.raw("GET", "/api/shutdown", "", nil, nil); c != 403 {
		t.Fatalf("shutdown by GET: %d", c)
	}
	if c, _, _ := x.raw("POST", "/api/shutdown", "evil.example", nil, nil); c != 403 {
		t.Fatalf("shutdown from another site's page: %d", c)
	}
	if c, _, _ := x.raw("POST", "/api/print-test?printer=X", "", nil, tunnel); c != 403 {
		t.Fatalf("print test through the tunnel: %d", c)
	}
	if c, _, _ := x.raw("GET", "/api/scanners", "", nil, map[string]string{"X-Sync-Code": testCode, "X-Forwarded-For": "203.0.113.9"}); c != 403 {
		t.Fatalf("scanner through a proxy: %d", c)
	}
}

func TestPairingCodeLockout(t *testing.T) {
	x := newTest(t, false)
	var wg sync.WaitGroup
	for i := 0; i < codeFailPerIP; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			x.raw("GET", "/api/state", "", nil, map[string]string{"X-Sync-Code": "000000"})
		}()
	}
	wg.Wait()
	c, _, _ := x.raw("GET", "/api/state", "", nil, map[string]string{"X-Sync-Code": testCode})
	if c != http.StatusTooManyRequests {
		t.Fatalf("after %d wrong codes the right one still worked: %d", codeFailPerIP, c)
	}
	// someone else on the network is not locked out
	c, _, _ = x.raw("GET", "/api/state", "", nil, map[string]string{"X-Sync-Code": testCode, "Cf-Connecting-Ip": "198.51.100.7"})
	if c != 200 {
		t.Fatalf("another caller was locked out too: %d", c)
	}
}

func TestWarehouseCannotWriteOrReadTop(t *testing.T) {
	x := newTest(t, false)
	tokA, _ := x.setup()
	pushItems(x, tokA, map[string]any{"sku": "S1", "cost": 7.5}, map[string]any{"sku": "S2", "cost": 3})
	c, m := x.call("POST", "/api/push", map[string]any{"top": map[string]any{"vendorInvoices": []any{map[string]any{"id": "VI-9", "total": 5}}}}, opt{code: true, token: tokA})
	x.must(c, 200, m, "admin top push")
	c, m = x.call("POST", "/api/users", map[string]any{"username": "floor@a.com", "email": "floor@a.com", "role": "warehouse", "password": "password-w1"}, opt{code: true, token: tokA})
	x.must(c, 200, m, "add warehouse user")
	c, m = x.login("floor@a.com", "password-w1", opt{code: true})
	x.must(c, 200, m, "warehouse sign-in")
	tokW := m["token"].(string)

	c, m = x.call("GET", "/api/changes?since=1", nil, opt{code: true, token: tokW})
	x.must(c, 200, m, "warehouse changes")
	if js := mustJSON(m); strings.Contains(js, "VI-9") {
		t.Fatalf("warehouse read finance data through top: %s", js)
	}
	c, m = x.call("POST", "/api/push", map[string]any{"top": map[string]any{
		"expenses": []any{map[string]any{"id": 1, "note": "wiped"}},
		"items":    []any{map[string]any{"sku": "S1", "cost": 0.01}},
	}}, opt{code: true, token: tokW})
	x.must(c, 200, m, "warehouse top push")
	c, m = x.call("GET", "/api/state", nil, opt{code: true, token: tokA})
	js := mustJSON(m)
	if strings.Contains(js, "wiped") || !strings.Contains(js, `"S2"`) || !strings.Contains(js, `"cost":7.5`) {
		t.Fatalf("warehouse top push changed data: %s", js)
	}
	c, m = x.call("POST", "/api/push", map[string]any{"seed": true, "db": map[string]any{}}, opt{code: true, token: tokW})
	if c != 403 {
		t.Fatalf("warehouse seed: %d %v", c, m)
	}
}

func TestPushDropsValuesThatRunCode(t *testing.T) {
	x := newTest(t, false)
	c, m := x.call("POST", "/api/push", map[string]any{
		"settings": map[string]any{"logo": `x" onerror="alert(1)`, "company": "Buckeye"},
		"changes": map[string]any{"shipments": map[string]any{"up": []any{
			map[string]any{"id": "<img src=x onerror=alert(1)>", "status": "DRAFT"},
			map[string]any{"id": "SH-000001", "status": "DRAFT"},
		}}, "pos": map[string]any{"up": []any{
			map[string]any{"id": "O'Neil 44", "status": "OPEN"},
		}}},
	}, opt{code: true})
	x.must(c, 200, m, "push")
	c, m = x.call("GET", "/api/state", nil, opt{code: true})
	js := mustJSON(m)
	if strings.Contains(js, "onerror") || !strings.Contains(js, "SH-000001") || !strings.Contains(js, "O'Neil 44") || !strings.Contains(js, "Buckeye") {
		t.Fatalf("unsafe values kept or safe ones lost: %s", js)
	}
	ok := "data:image/png;base64,iVBORw0KGgo="
	x.call("POST", "/api/push", map[string]any{"settings": map[string]any{"logo": ok}}, opt{code: true})
	_, m = x.call("GET", "/api/state", nil, opt{code: true})
	if !strings.Contains(mustJSON(m), ok) {
		t.Fatal("a real image logo was dropped")
	}
}

func TestAttachmentsAreDownloadsNotPrograms(t *testing.T) {
	x := newTest(t, false)
	code := map[string]string{"X-Sync-Code": testCode}
	for _, p := range []string{"A1__Invoice.pdf.bat", "A1__x.HTML", "A1__x.exe.", "A1__run.lnk"} {
		if c, _, _ := x.raw("PUT", "/api/file?path=attachments/receipt/"+p, "", []byte("x"), code); c != 400 {
			t.Fatalf("%s was accepted: %d", p, c)
		}
	}
	if c, _, _ := x.raw("PUT", "/api/file?path=attachments/receipt/A1__Invoice.pdf", "", []byte("%PDF-1.4"), code); c != 200 {
		t.Fatalf("pdf upload: %d", c)
	}
	c, h, _ := x.raw("GET", "/api/file?path=attachments/receipt/A1__Invoice.pdf", "", nil, code)
	if c != 200 || h.Get("Content-Disposition") != "attachment" || h.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("pdf download headers: %d %v", c, h)
	}
}

func TestDashboardCannotBeFramed(t *testing.T) {
	x := newTest(t, false)
	_, h, _ := x.raw("GET", "/status", "", nil, nil)
	if h.Get("X-Frame-Options") != "DENY" {
		t.Fatalf("dashboard headers: %v", h)
	}
}
