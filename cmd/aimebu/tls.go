package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/appconfig"
	"github.com/hrubymar10/aimebu/v2/internal/configroot"
)

type serverTLSConfig struct {
	certificate tls.Certificate
	port        int
	generated   bool
	certPath    string
}

func resolveServerTLSConfig(httpPort int) (*serverTLSConfig, error) {
	return resolveServerTLSConfigMode(httpPort, true)
}

func resolveServerTLSConfigMode(httpPort int, create bool) (*serverTLSConfig, error) {
	certPath, keyPath := appconfig.Lookup("AIMEBU_TLS_CERT"), appconfig.Lookup("AIMEBU_TLS_KEY")
	port := 9996
	if raw := appconfig.Lookup("AIMEBU_TLS_PORT"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 65535 {
			return nil, fmt.Errorf("AIMEBU_TLS_PORT must be a TCP port")
		}
		port = parsed
	}
	if port == httpPort {
		return nil, fmt.Errorf("AIMEBU_TLS_PORT must differ from AIMEBU_PORT")
	}
	generated := certPath == "" && keyPath == ""
	if certPath == "" || keyPath == "" {
		if !generated {
			return nil, fmt.Errorf("AIMEBU_TLS_CERT and AIMEBU_TLS_KEY must be set together")
		}
	}
	if generated {
		root, err := configroot.FromEnv()
		if err != nil {
			return nil, err
		}
		certPath, keyPath = filepath.Join(root, "server", "tls", "cert.pem"), filepath.Join(root, "server", "tls", "key.pem")
		if !create {
			if _, err := os.Stat(certPath); os.IsNotExist(err) {
				return nil, nil
			}
		} else if err := ensureGeneratedCertificate(certPath, keyPath); err != nil {
			return nil, fmt.Errorf("generate TLS certificate: %w", err)
		}
	}
	for _, item := range []struct{ name, path string }{{"AIMEBU_TLS_CERT", certPath}, {"AIMEBU_TLS_KEY", keyPath}} {
		info, err := os.Stat(item.path)
		if err != nil {
			return nil, fmt.Errorf("%s=%q: %w", item.name, item.path, err)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("%s=%q must be a regular file", item.name, item.path)
		}
		file, err := os.Open(item.path)
		if err != nil {
			return nil, fmt.Errorf("%s=%q is not readable: %w", item.name, item.path, err)
		}
		file.Close()
	}
	certificate, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return nil, fmt.Errorf("AIMEBU_TLS_CERT/AIMEBU_TLS_KEY are not a usable certificate pair: %w", err)
	}
	return &serverTLSConfig{certificate: certificate, port: port, generated: generated, certPath: certPath}, nil
}

// ensureGeneratedCertificate keeps the identity stable until renewal or a change to
// the machine's names and addresses requires a different certificate.
func ensureGeneratedCertificate(certPath, keyPath string) error {
	names, ips, err := certificateSANs()
	if err != nil {
		return err
	}
	if pair, err := tls.LoadX509KeyPair(certPath, keyPath); err == nil && pair.Leaf != nil {
		leaf := pair.Leaf
		if time.Until(leaf.NotAfter) > 30*24*time.Hour && time.Now().After(leaf.NotBefore) &&
			slices.Equal(leaf.DNSNames, names) && sameIPs(leaf.IPAddresses, ips) {
			if err := os.Chmod(keyPath, 0o600); err != nil {
				return err
			}
			return nil
		}
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return err
	}
	now := time.Now()
	template := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: names[0]},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(397 * 24 * time.Hour), DNSNames: names, IPAddresses: ips,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return err
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(certPath), 0o700); err != nil {
		return err
	}
	// The certificate is replaced last, after its matching key has been written.
	if err := writeTLSFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private}), 0o600); err != nil {
		return err
	}
	return writeTLSFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644)
}

func writeTLSFile(path string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tls-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := f.Chmod(mode); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func certificateSANs() ([]string, []net.IP, error) {
	host, err := os.Hostname()
	if err != nil {
		return nil, nil, err
	}
	names := []string{"localhost"}
	if host != "" && host != "localhost" {
		names = append(names, host)
		local := host + ".local"
		if !strings.HasSuffix(host, ".local") {
			names = append(names, local)
		}
	}
	slices.Sort(names)
	names = slices.Compact(names)
	addresses := []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")}
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, nil, err
	}
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			return nil, nil, err
		}
		for _, addr := range addrs {
			prefix, err := netip.ParsePrefix(addr.String())
			if err != nil || !prefix.Addr().IsValid() || prefix.Addr().IsLoopback() {
				continue
			}
			addresses = append(addresses, net.IP(prefix.Addr().AsSlice()))
		}
	}
	slices.SortFunc(addresses, func(a, b net.IP) int { return strings.Compare(a.String(), b.String()) })
	addresses = slices.CompactFunc(addresses, net.IP.Equal)
	return names, addresses, nil
}

func sameIPs(a, b []net.IP) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !a[i].Equal(b[i]) {
			return false
		}
	}
	return true
}

// tlsKeyWarning is what the server says when the private key file named by AIMEBU_TLS_KEY can be read by any user of the machine
// (the "other" read bit). Group access is allowed, so a key shared with a group (a service account's, or a certificate manager's) is
// not warned about, and nothing is refused: the server starts as before. It returns "" when there is nothing to say.
func tlsKeyWarning(keyPath string) string {
	info, err := os.Stat(keyPath)
	if err != nil || info.Mode().Perm()&0o004 == 0 {
		return ""
	}
	return fmt.Sprintf("warning: AIMEBU_TLS_KEY %s is readable by other users (mode %04o); restrict it, for example with chmod 600 or 640", keyPath, info.Mode().Perm())
}

func listenTLS(bind string, config *serverTLSConfig) (net.Listener, error) {
	listener, err := listenTCP(net.JoinHostPort(bind, strconv.Itoa(config.port)))
	if err != nil {
		return nil, err
	}
	// h2 is offered so a browser fetches the page's ~240 modules over one multiplexed connection: over HTTP/1.1 it opens six and waits for each
	// round trip, which makes a cold load of the app several seconds on a link with any latency. net/http serves h2 on its own once the
	// handshake negotiates it; without NextProtos here the handshake never does.
	return tls.NewListener(listener, &tls.Config{Certificates: []tls.Certificate{config.certificate}, MinVersion: tls.VersionTLS12, NextProtos: []string{"h2", "http/1.1"}}), nil
}
