package server

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"os"
)

const tlsRedirectKey = "tls_redirect_other_machines"

// LoadTLSRedirect applies a saved owner choice; an absent value follows the
// certificate source so existing configured installations keep redirecting.
func (s *Server) LoadTLSRedirect(ctx context.Context) error {
	value, ok, err := s.Store.GlobalSettingValue(ctx, tlsRedirectKey)
	if err != nil {
		return err
	}
	if !ok {
		s.RedirectToHTTPS.Store(0)
	} else if value == "1" {
		s.RedirectToHTTPS.Store(2)
	} else {
		s.RedirectToHTTPS.Store(1)
	}
	return nil
}

func (s *Server) tlsSettings(w http.ResponseWriter, r *http.Request) {
	if !s.ownerMachine(w, r) {
		return
	}
	if r.Method == http.MethodPut {
		var body struct {
			Redirect *bool `json:"redirect_other_machines"`
		}
		if !readJSON(w, r, &body) {
			return
		}
		if body.Redirect == nil {
			apiError(w, 400, "invalid_request", "redirect_other_machines is required")
			return
		}
		value := "0"
		if *body.Redirect {
			value = "1"
		}
		if err := s.Store.SetGlobalSettingValue(r.Context(), tlsRedirectKey, value); err != nil {
			fail(w, err)
			return
		}
		if *body.Redirect {
			s.RedirectToHTTPS.Store(2)
		} else {
			s.RedirectToHTTPS.Store(1)
		}
	}
	choice := s.RedirectToHTTPS.Load()
	writeJSON(w, 200, map[string]any{"redirect_other_machines": choice == 2 || (choice == 0 && s.TLSCertPath != "" && !s.TLSGenerated),
		"certificate_source": certificateSource(s), "certificate_available": s.TLSCertPath != ""})
}

func certificateSource(s *Server) string {
	if s.TLSCertPath == "" {
		return "unavailable"
	}
	if s.TLSGenerated {
		return "generated"
	}
	return "configured"
}

func (s *Server) tlsCertificate(w http.ResponseWriter, r *http.Request) {
	if !s.ownerMachine(w, r) {
		return
	}
	if s.TLSCertPath == "" {
		apiError(w, 404, "certificate_unavailable", "HTTPS certificate is unavailable")
		return
	}
	data, err := os.ReadFile(s.TLSCertPath)
	if err != nil {
		fail(w, err)
		return
	}
	// The path may change after startup. Send only valid public certificate
	// blocks even if the file is replaced with one containing private material.
	var public []byte
	for len(data) > 0 {
		block, rest := pem.Decode(data)
		if block == nil {
			break
		}
		if block.Type == "CERTIFICATE" {
			if _, err := x509.ParseCertificate(block.Bytes); err != nil {
				apiError(w, 500, "certificate_unavailable", "HTTPS certificate is invalid")
				return
			}
			public = append(public, pem.EncodeToMemory(block)...)
		}
		data = rest
	}
	if len(public) == 0 {
		apiError(w, 500, "certificate_unavailable", "HTTPS certificate is unavailable")
		return
	}
	w.Header().Set("Content-Type", "application/x-pem-file")
	w.Header().Set("Content-Disposition", `attachment; filename="aimebu-cert.pem"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Write(public)
}
