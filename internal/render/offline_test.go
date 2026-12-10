package render

// Chrome must not use the network while it renders (S4). These tests run
// the real browser, so they skip where there is none.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/imp1sh/invoice-generator-containerized/internal/config"
)

func TestChromeAllowNetwork(t *testing.T) {
	for value, want := range map[string]bool{"": false, "0": false, "no": false, "1": true, "true": true, "yes": true} {
		if got := chromeAllowNetwork(value); got != want {
			t.Errorf("chromeAllowNetwork(%q) = %v, want %v", value, got, want)
		}
	}
}

// renderAgainstProbe renders a custom template that loads an image from a
// server on this host and returns how many requests the server got.
func renderAgainstProbe(t *testing.T) (requests int32, pdf []byte) {
	t.Helper()
	if FindChrome() == "" {
		t.Skip("Chrome is not available")
	}
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "image/gif")
		// a 1x1 GIF
		_, _ = w.Write([]byte("GIF89a\x01\x00\x01\x00\x80\x00\x00\x00\x00\x00\xff\xff\xff!\xf9\x04\x01\x00\x00\x00\x00,\x00\x00\x00\x00\x01\x00\x01\x00\x00\x02\x02D\x01\x00;"))
	}))
	t.Cleanup(server.Close)

	dir := t.TempDir()
	tmpl := filepath.Join(dir, "probe.html")
	page := fmt.Sprintf(`<html><body>%s <img src="%s/probe.gif"></body></html>`, "{{.CompanyName}}", server.URL)
	if err := os.WriteFile(tmpl, []byte(page), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := sampleConfig()
	out := filepath.Join(dir, "out.pdf")
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if err := FromTemplate(ctx, cfg, resolveLoc(cfg), config.DocInvoice, out, tmpl, dir); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return hits.Load(), data
}

func TestChromeRendersOffline(t *testing.T) {
	t.Setenv("INVOICE_CHROME_ALLOW_NETWORK", "")
	hits, pdf := renderAgainstProbe(t)
	if hits != 0 {
		t.Errorf("Chrome made %d request(s) to a server while rendering: it must stay offline", hits)
	}
	if len(pdf) == 0 {
		t.Error("an offline render must still produce the PDF")
	}
}

// The probe works: with the opt-in the same page does reach the server, so
// the offline result above is not a test that could never fail.
func TestChromeCanBeAllowedTheNetwork(t *testing.T) {
	t.Setenv("INVOICE_CHROME_ALLOW_NETWORK", "1")
	if hits, _ := renderAgainstProbe(t); hits == 0 {
		t.Error("with INVOICE_CHROME_ALLOW_NETWORK=1 the page's image was never requested: the probe proves nothing")
	}
}
