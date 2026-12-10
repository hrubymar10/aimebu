package server

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/goccy/go-json"
)

func TestTLSRedirectDefaultsAndSavedChoice(t *testing.T) {
	f := newFixture(t)
	f.seed()
	f.srv.TLSPort = 9996
	f.srv.TLSCertPath = filepath.Join(t.TempDir(), "cert.pem")
	f.srv.TLSGenerated = true
	if err := f.srv.LoadTLSRedirect(t.Context()); err != nil {
		t.Fatal(err)
	}
	view := func() map[string]any {
		resp := f.request("GET", "/api/tls/settings", nil, false)
		defer resp.Body.Close()
		var result map[string]any
		if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&result) != nil {
			t.Fatalf("TLS settings: %d", resp.StatusCode)
		}
		return result
	}
	if view()["redirect_other_machines"] != false {
		t.Fatal("generated certificate redirects by default")
	}
	f.srv.TLSGenerated = false
	if view()["redirect_other_machines"] != true {
		t.Fatal("configured certificate does not redirect by default")
	}
	resp := f.request("PUT", "/api/tls/settings", map[string]any{"redirect_other_machines": false}, true)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("save: %d", resp.StatusCode)
	}
	if err := f.srv.LoadTLSRedirect(t.Context()); err != nil {
		t.Fatal(err)
	}
	if view()["redirect_other_machines"] != false {
		t.Fatal("saved choice was not reused")
	}
	resp = f.request("PUT", "/api/tls/settings", map[string]any{"redirect_other_machines": true}, true)
	resp.Body.Close()
	if resp.StatusCode != 200 || view()["redirect_other_machines"] != true {
		t.Fatal("saved on choice not applied")
	}
	f.srv.AllowedHosts = []string{"mac.lan"}
	f.srv.Allow = append(f.srv.Allow, netip.MustParsePrefix("203.0.113.0/24"))
	handler := f.srv.RedirectPlainToHTTPS(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }))
	remote := httptest.NewRequest("GET", "http://mac.lan:9997/", nil)
	remote.RemoteAddr = "203.0.113.9:1234"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, remote)
	if rec.Code != 308 {
		t.Fatalf("saved redirect: %d", rec.Code)
	}
}

func TestTLSCertificateDownloadContainsOnlyPublicPEM(t *testing.T) {
	f := newFixture(t)
	f.seed()
	root := t.TempDir()
	path := filepath.Join(root, "cert.pem")
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	public := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	combined := append(append([]byte{}, public...), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("secret")})...)
	if err := os.WriteFile(path, combined, 0o644); err != nil {
		t.Fatal(err)
	}
	f.srv.TLSCertPath = path
	resp := f.request("GET", "/api/tls/certificate", nil, false)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || string(body) != string(public) || resp.Header.Get("Content-Disposition") == "" {
		t.Fatalf("download: %d %q", resp.StatusCode, body)
	}
}
