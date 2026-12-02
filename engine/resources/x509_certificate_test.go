// Mgmt
// Copyright (C) James Shubin and the project contributors
// Written by James Shubin <james@shubin.ca> and the project contributors
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.
//
// You should have received a copy of the GNU General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.
//
// Additional permission under GNU GPL version 3 section 7
//
// If you modify this program, or any covered work, by linking or combining it
// with embedded mcl code and modules (and that the embedded mcl code and
// modules which link with this program, contain a copy of their source code in
// the authoritative form) containing parts covered by the terms of any other
// license, the licensors of this program grant you additional permission to
// convey the resulting work. Furthermore, the licensors of this program grant
// the original author, James Shubin, additional permission to update this
// additional permission if he deems it necessary to achieve the goals of this
// additional permission.

package resources

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/purpleidea/mgmt/engine"
)

type certificateFixture struct {
	resource *X509CertificateRes
	csr      *x509.CertificateRequest
	request  []byte
	key      *ecdsa.PrivateKey
	issuer   *x509.Certificate
	caKey    *ecdsa.PrivateKey
}

func newCertificateFixture(t *testing.T) *certificateFixture {
	t.Helper()
	dir := t.TempDir()
	f := &certificateFixture{resource: (&X509CertificateRes{}).Default().(*X509CertificateRes)}
	f.resource.SetName(filepath.Join(dir, "client.pem"))
	f.resource.Request = filepath.Join(dir, "request.pem")
	f.resource.TLSCA = filepath.Join(dir, "https-ca.pem")
	f.resource.IssuerCA = filepath.Join(dir, "issuing-ca.pem")
	var err error
	f.key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f.caKey, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	root := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "issuing root"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		BasicConstraintsValid: true, IsCA: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, root, root, &f.caKey.PublicKey, f.caKey)
	if err != nil {
		t.Fatal(err)
	}
	f.issuer, err = x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	writeCertFixture(t, f.resource.IssuerCA, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	uri := &url.URL{Scheme: "spiffe", Host: "example.org", Path: "/client"}
	der, err = x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{URIs: []*url.URL{uri}}, f.key)
	if err != nil {
		t.Fatal(err)
	}
	f.csr, err = x509.ParseCertificateRequest(der)
	if err != nil {
		t.Fatal(err)
	}
	f.request = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})
	writeCertFixture(t, f.resource.Request, f.request)
	return f
}

func writeCertFixture(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func (f *certificateFixture) leaf() *x509.Certificate {
	return &x509.Certificate{
		SerialNumber: big.NewInt(2), URIs: f.csr.URIs,
		NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(20 * time.Minute),
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
}

func (f *certificateFixture) issue(t *testing.T, template *x509.Certificate, public *ecdsa.PublicKey) []byte {
	t.Helper()
	der, err := x509.CreateCertificate(rand.Reader, template, f.issuer, public, f.caKey)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func TestX509CertificateCheckApply(t *testing.T) {
	f := newCertificateFixture(t)
	issued := f.issue(t, f.leaf(), &f.key.PublicKey)
	var requests, redirectRequests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/other" {
			redirectRequests.Add(1)
			return
		}
		requests.Add(1)
		body, err := io.ReadAll(r.Body)
		if err != nil || !bytes.Equal(body, f.request) || r.Method != http.MethodPost ||
			r.Header.Get("Content-Type") != "application/pkcs10" {
			t.Errorf("unexpected enrollment request")
		}
		switch r.URL.Path {
		case "/issue":
			w.Write(issued)
		case "/redirect":
			http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
		case "/oversized":
			w.Write(bytes.Repeat([]byte{'a'}, 32769))
		default:
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		}
	}))
	defer server.Close()
	transportRoot := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	writeCertFixture(t, f.resource.TLSCA, append([]byte("HTTPS transport root\n"), transportRoot...))
	// Public root files may be immutable store paths linked into /etc.
	for _, path := range []*string{&f.resource.TLSCA, &f.resource.IssuerCA} {
		link := *path + ".link"
		if err := os.Symlink(*path, link); err != nil {
			t.Fatal(err)
		}
		*path = link
	}
	f.resource.URL = server.URL + "/issue"
	if err := f.resource.Validate(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if ok, err := f.resource.CheckApply(ctx, false); ok || err != nil || requests.Load() != 0 {
		t.Fatalf("check missing certificate: ok=%v err=%v requests=%d", ok, err, requests.Load())
	}
	if ok, err := f.resource.CheckApply(ctx, true); ok || err != nil || requests.Load() != 1 {
		t.Fatalf("issue: ok=%v err=%v requests=%d", ok, err, requests.Load())
	}
	got, err := os.ReadFile(f.resource.Name())
	if err != nil || !bytes.Equal(got, issued) {
		t.Fatalf("response bytes changed: %v", err)
	}
	for _, apply := range []bool{false, true} {
		if ok, err := f.resource.CheckApply(ctx, apply); !ok || err != nil || requests.Load() != 1 {
			t.Fatalf("converged: ok=%v err=%v requests=%d", ok, err, requests.Load())
		}
	}

	nearExpiry := f.leaf()
	nearExpiry.NotAfter = time.Now().Add(5 * time.Second)
	previous := f.issue(t, nearExpiry, &f.key.PublicKey)
	writeCertFixture(t, f.resource.Name(), previous)
	for _, path := range []string{"/redirect", "/oversized", "/unavailable"} {
		f.resource.URL = server.URL + path
		if ok, err := f.resource.CheckApply(ctx, true); ok || err == nil {
			t.Fatalf("%s: ok=%v err=%v", path, ok, err)
		}
		got, err := os.ReadFile(f.resource.Name())
		if err != nil || !bytes.Equal(got, previous) {
			t.Fatalf("%s replaced prior certificate: %v", path, err)
		}
	}
	if redirectRequests.Load() != 0 {
		t.Fatal("redirect target received the request")
	}
	f.resource.URL = server.URL + "/issue"
	if ok, err := f.resource.CheckApply(ctx, true); ok || err != nil {
		t.Fatalf("renewal retry: ok=%v err=%v", ok, err)
	}
	writeCertFixture(t, f.resource.Name(), previous)
	f.resource.TLSCA = f.resource.IssuerCA // deliberately trust the wrong HTTPS root
	before := requests.Load()
	if ok, err := f.resource.CheckApply(ctx, true); ok || err == nil || requests.Load() != before {
		t.Fatalf("untrusted HTTPS endpoint: ok=%v err=%v requests=%d", ok, err, requests.Load())
	}
}

func TestX509CertificateMutualTLS(t *testing.T) {
	f := newCertificateFixture(t)
	clientKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	clientPEM := f.issue(t, f.leaf(), &clientKey.PublicKey)
	client, _ := pem.Decode(clientPEM)
	keyDER, err := x509.MarshalPKCS8PrivateKey(clientKey)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	issued := f.issue(t, f.leaf(), &f.key.PublicKey)

	var redirectHandshakes atomic.Int32
	redirect := httptest.NewUnstartedServer(http.NotFoundHandler())
	redirect.TLS = &tls.Config{GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
		redirectHandshakes.Add(1)
		return nil, nil
	}}
	redirect.StartTLS()
	defer redirect.Close()

	var requests atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		body, err := io.ReadAll(r.Body)
		if err != nil || !bytes.Equal(body, f.request) || r.Method != http.MethodPost ||
			r.Header.Get("Content-Type") != "application/pkcs10" {
			t.Error("expected the signed request as the entire payload")
		}
		if len(r.TLS.VerifiedChains) == 0 || !bytes.Equal(r.TLS.VerifiedChains[0][0].Raw, client.Bytes) {
			t.Error("unexpected HTTPS client identity")
		}
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, redirect.URL, http.StatusTemporaryRedirect)
			return
		}
		w.Write(issued)
	}))
	server.TLS = &tls.Config{ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: x509.NewCertPool()}
	server.TLS.ClientCAs.AddCert(f.issuer)
	server.StartTLS()
	defer server.Close()
	writeCertFixture(t, f.resource.TLSCA, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
	f.resource.URL = server.URL
	ctx := context.Background()
	if _, err := f.resource.CheckApply(ctx, true); err == nil || requests.Load() != 0 {
		t.Fatal("request accepted without client authentication")
	}
	dir := t.TempDir()
	f.resource.TLSClientCert = filepath.Join(dir, "identity.pem")
	writeCertFixture(t, f.resource.TLSClientCert, clientPEM)
	if err := f.resource.Validate(); err == nil {
		t.Fatal("accepted a TLS client certificate without a key")
	}
	f.resource.TLSClientKey = filepath.Join(dir, "identity.key")
	writeCertFixture(t, f.resource.TLSClientKey, keyPEM)
	if err := f.resource.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(f.resource.TLSClientKey, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := f.resource.CheckApply(ctx, true); err == nil || requests.Load() != 0 {
		t.Fatal("used a TLS client key readable by other users")
	}
	if err := os.Chmod(f.resource.TLSClientKey, 0600); err != nil {
		t.Fatal(err)
	}
	f.resource.URL = server.URL + "/redirect"
	if _, err := f.resource.CheckApply(ctx, true); err == nil || requests.Load() != 1 || redirectHandshakes.Load() != 0 {
		t.Fatal("expected a rejected redirect without a TLS handshake at the redirected origin")
	}
	f.resource.URL = server.URL
	if ok, err := f.resource.CheckApply(ctx, true); ok || err != nil || requests.Load() != 2 {
		t.Fatalf("issue with mTLS: ok=%v err=%v requests=%d", ok, err, requests.Load())
	}
	if !bytes.Equal(readX509TestFile(t, f.resource.Name()), issued) ||
		!bytes.Equal(readX509TestFile(t, f.resource.TLSClientKey), keyPEM) {
		t.Fatal("issued chain or transport key changed")
	}
}

func TestX509CertificateVerify(t *testing.T) {
	f := newCertificateFixture(t)
	roots, err := x509CertificateRoots(f.resource.IssuerCA)
	if err != nil {
		t.Fatal(err)
	}
	registeredID, err := asn1.Marshal([]asn1.RawValue{
		{Class: 2, Tag: 6, Bytes: []byte(f.csr.URIs[0].String())},
		{Class: 2, Tag: 8, Bytes: []byte{0x2a, 0x03}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		mutate func(*x509.Certificate)
	}{
		{"extra common name", func(c *x509.Certificate) { c.Subject.CommonName = "unexpected" }},
		{"additional DNS", func(c *x509.Certificate) { c.DNSNames = []string{"unexpected.example.org"} }},
		{"unparsed SAN", func(c *x509.Certificate) {
			c.ExtraExtensions = []pkix.Extension{{Id: x509SAN, Value: registeredID}}
		}},
		{"CA", func(c *x509.Certificate) { c.IsCA = true }},
		{"CRL signer", func(c *x509.Certificate) { c.KeyUsage |= x509.KeyUsageCRLSign }},
		{"encipherment only", func(c *x509.Certificate) { c.KeyUsage = x509.KeyUsageKeyEncipherment }},
		{"missing clientAuth", func(c *x509.Certificate) { c.ExtKeyUsage = nil }},
		{"not valid yet", func(c *x509.Certificate) { c.NotBefore = time.Now().Add(time.Minute) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			leaf := f.leaf()
			tc.mutate(leaf)
			if err := f.resource.verify(f.issue(t, leaf, &f.key.PublicKey), f.csr, roots, time.Now()); err == nil {
				t.Fatal("accepted invalid leaf")
			}
		})
	}
	leaf := f.leaf()
	leaf.KeyUsage = 0 // An omitted keyUsage extension imposes no usage restriction.
	if err := f.resource.verify(f.issue(t, leaf, &f.key.PublicKey), f.csr, roots, time.Now()); err != nil {
		t.Fatalf("rejected TLS client leaf with omitted keyUsage: %v", err)
	}
	if err := f.resource.verify(f.issue(t, leaf, &f.caKey.PublicKey), f.csr, roots, time.Now()); err == nil {
		t.Fatal("accepted a different public key")
	}
	if err := f.resource.verify(f.issue(t, leaf, &f.key.PublicKey), f.csr, x509.NewCertPool(), time.Now()); err == nil {
		t.Fatal("accepted an untrusted issuer")
	}
	leaf.Subject = pkix.Name{Country: []string{"US"}, Organization: []string{"Issuing authority"}}
	signed := f.issue(t, leaf, &f.key.PublicKey)
	if err := f.resource.verify(signed, f.csr, roots, time.Now()); err == nil {
		t.Fatal("accepted issuer-added subject by default")
	}
	f.resource.IssuerSubjectOIDs = []string{"2.5.4.6", "2.5.4.10"}
	if err := f.resource.verify(signed, f.csr, roots, time.Now()); err != nil {
		t.Fatalf("rejecting configured issuer attributes: %v", err)
	}
	badSignature := bytes.Clone(f.csr.Raw)
	badSignature[len(badSignature)-1] ^= 1
	if _, err := x509CertificateRequest(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: badSignature})); err == nil {
		t.Fatal("accepted a CSR with a modified signature")
	}
}

func TestX509CertificateIntermediateRenewal(t *testing.T) {
	f := newCertificateFixture(t)
	now := time.Now().Truncate(time.Second)
	intermediate := &x509.Certificate{
		SerialNumber: big.NewInt(3), Subject: pkix.Name{CommonName: "intermediate"},
		NotBefore: now, NotAfter: now.Add(12 * time.Minute),
		BasicConstraintsValid: true, IsCA: true, KeyUsage: x509.KeyUsageCertSign,
	}
	issuerKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	issuerPEM := f.issue(t, intermediate, &issuerKey.PublicKey)
	issuers, err := x509CertificatePEMs(issuerPEM)
	if err != nil {
		t.Fatal(err)
	}
	f.issuer, f.caKey = issuers[0], issuerKey
	chain := append(f.issue(t, f.leaf(), &f.key.PublicKey), issuerPEM...)
	roots, err := x509CertificateRoots(f.resource.IssuerCA)
	if err != nil {
		t.Fatal(err)
	}
	at := now.Add(9 * time.Minute) // last quarter of the shared 12-minute lifetime
	if err := f.resource.verify(chain, f.csr, roots, at.Add(-time.Second)); err != nil {
		t.Fatalf("rejected before intermediate renewal time: %v", err)
	}
	if err := f.resource.verify(chain, f.csr, roots, at); err == nil {
		t.Fatal("accepted a chain due for renewal before intermediate expiry")
	}
}

func TestX509CertificateWatchRenewal(t *testing.T) {
	f := newCertificateFixture(t)
	now := time.Now().Truncate(time.Second)
	// The root exists only in the trust bundle and expires before the leaf.
	shortRoot := *f.issuer
	shortRoot.NotBefore = now
	shortRoot.NotAfter = now.Add(3 * time.Second)
	writeCertFixture(t, f.resource.IssuerCA, f.issue(t, &shortRoot, &f.caKey.PublicKey))
	writeCertFixture(t, f.resource.Name(), f.issue(t, f.leaf(), &f.key.PublicKey))
	deadline := shortRoot.NotAfter.Add(-750 * time.Millisecond)
	events := make(chan struct{}, 10)
	if err := f.resource.Init(&engine.Init{Event: func(ctx context.Context) error {
		select {
		case events <- struct{}{}:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	finished := make(chan error, 1)
	go func() { finished <- f.resource.Watch(ctx) }()
	wait := func() {
		t.Helper()
		select {
		case <-events:
		case err := <-finished:
			t.Fatalf("watch exited early: %v", err)
		case <-time.After(5 * time.Second):
			t.Fatal("no watch event")
		}
	}
	wait() // watches ready
	wait() // scheduled renewal with no file mutation
	if time.Now().Before(deadline) {
		t.Fatal("renewal fired early")
	}
	select {
	case <-events:
		t.Fatal("expired timer emitted repeatedly")
	case <-time.After(80 * time.Millisecond):
	}
	writeCertFixture(t, f.resource.TLSCA, []byte("new trust bundle"))
	wait()
	cancel()
	select {
	case err := <-finished:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("watch did not stop")
	}
}

func TestX509CertificateAlternateRootRenewal(t *testing.T) {
	f := newCertificateFixture(t)
	now := time.Now().Truncate(time.Second)
	shortRoot := *f.issuer
	shortRoot.NotBefore = now
	shortRoot.NotAfter = now.Add(4 * time.Minute)
	certs, err := x509CertificatePEMs(f.issue(t, &shortRoot, &f.caKey.PublicKey))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(certs[0])
	leaf := f.issue(t, f.leaf(), &f.key.PublicKey)
	at := now.Add(3 * time.Minute)
	if err := f.resource.verify(leaf, f.csr, roots, at); err == nil {
		t.Fatal("accepted a chain with only a root due for renewal")
	}
	roots.AddCert(f.issuer) // the same issuing key is still trusted via this longer-lived root
	if err := f.resource.verify(leaf, f.csr, roots, at); err != nil {
		t.Fatalf("rejected a chain with an alternate current root: %v", err)
	}
}

func TestX509CertificateWatchLinkedTrustBundle(t *testing.T) {
	f := newCertificateFixture(t)
	first := filepath.Join(t.TempDir(), "first")
	second := filepath.Join(t.TempDir(), "second")
	writeCertFixture(t, first, []byte("first bundle"))
	writeCertFixture(t, second, []byte("second bundle"))
	if err := os.Symlink(first, f.resource.TLSCA); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := make(chan string, 16)
	if err := f.resource.Init(&engine.Init{Event: func(ctx context.Context) error {
		data, err := os.ReadFile(f.resource.TLSCA)
		if err != nil {
			return err
		}
		select {
		case events <- string(data):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}); err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	go func() { finished <- f.resource.Watch(ctx) }()
	wait := func(required string) {
		t.Helper()
		timer := time.NewTimer(3 * time.Second)
		defer timer.Stop()
		for {
			select {
			case got := <-events:
				if got == required {
					return
				}
			case err := <-finished:
				t.Fatalf("watch exited early: %v", err)
			case <-timer.C:
				t.Fatalf("no watch event for %q", required)
			}
		}
	}
	wait("first bundle")
	next := f.resource.TLSCA + ".next"
	if err := os.Symlink(second, next); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, f.resource.TLSCA); err != nil {
		t.Fatal(err)
	}
	wait("second bundle")
	writeCertFixture(t, second, []byte("rotated bundle"))
	wait("rotated bundle")
	cancel()
	if err := <-finished; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
}

func TestX509CertificateRejectsAliasedInputs(t *testing.T) {
	f := newCertificateFixture(t)
	issued := f.issue(t, f.leaf(), &f.key.PublicKey)
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Write(issued)
	}))
	defer server.Close()
	writeCertFixture(t, f.resource.TLSCA, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
	f.resource.URL = server.URL
	aliasDir := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(filepath.Dir(f.resource.Request), aliasDir); err != nil {
		t.Fatal(err)
	}
	f.resource.TLSClientCert = filepath.Join(filepath.Dir(f.resource.Request), "auth.pem")
	f.resource.TLSClientKey = filepath.Join(filepath.Dir(f.resource.Request), "auth.key")
	writeCertFixture(t, f.resource.TLSClientCert, []byte("certificate input"))
	writeCertFixture(t, f.resource.TLSClientKey, []byte("private key input"))
	for _, path := range []string{f.resource.Request, f.resource.IssuerCA, f.resource.TLSCA, f.resource.TLSClientCert, f.resource.TLSClientKey} {
		f.resource.SetName(filepath.Join(aliasDir, filepath.Base(path)))
		before := readX509TestFile(t, path)
		if _, err := f.resource.CheckApply(context.Background(), true); err == nil {
			t.Fatalf("accepted %s as the certificate output", path)
		}
		if requests.Load() != 0 || !bytes.Equal(before, readX509TestFile(t, path)) {
			t.Fatalf("submitted a request or rewrote %s", path)
		}
	}
	trustLink := filepath.Join(t.TempDir(), "linked-issuer.pem")
	if err := os.Symlink(f.resource.IssuerCA, trustLink); err != nil {
		t.Fatal(err)
	}
	f.resource.SetName(f.resource.IssuerCA)
	f.resource.IssuerCA = trustLink
	before := readX509TestFile(t, trustLink)
	if _, err := f.resource.CheckApply(context.Background(), true); err == nil {
		t.Fatal("accepted a certificate output referenced by the issuer CA symlink")
	}
	if requests.Load() != 0 || !bytes.Equal(before, readX509TestFile(t, trustLink)) {
		t.Fatal("submitted a request or replaced the CA symlink target")
	}
}

func TestX509CertificateOutputRetargetedDuringEnrollment(t *testing.T) {
	f := newCertificateFixture(t)
	issued := f.issue(t, f.leaf(), &f.key.PublicKey)
	aliasDir := filepath.Join(t.TempDir(), "output")
	if err := os.Symlink(t.TempDir(), aliasDir); err != nil {
		t.Fatal(err)
	}
	// The output initially has its own directory. While issuance is in flight,
	// retarget that directory to the directory containing the request.
	f.resource.SetName(filepath.Join(aliasDir, filepath.Base(f.resource.Request)))
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		next := aliasDir + ".next"
		if err := os.Symlink(filepath.Dir(f.resource.Request), next); err != nil {
			t.Error(err)
			return
		}
		if err := os.Rename(next, aliasDir); err != nil {
			t.Error(err)
			return
		}
		w.Write(issued)
	}))
	defer server.Close()
	f.resource.URL = server.URL
	writeCertFixture(t, f.resource.TLSCA, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
	if _, err := f.resource.CheckApply(context.Background(), true); err == nil {
		t.Fatal("accepted the changed output location")
	}
	if requests.Load() != 1 || !bytes.Equal(f.request, readX509TestFile(t, f.resource.Request)) {
		t.Fatal("response publication replaced the original request")
	}
}
