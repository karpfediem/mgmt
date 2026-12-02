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
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/purpleidea/mgmt/engine"
)

func newX509TestKey(t *testing.T) *X509KeyRes {
	t.Helper()
	res, err := engine.NewNamedResource("x509:key", filepath.Join(t.TempDir(), "key.pem"))
	if err != nil {
		t.Fatal(err)
	}
	obj := res.(*X509KeyRes)
	obj.FingerprintFile = obj.Name() + ".sha256"
	if !obj.Create {
		t.Fatal("expected creation to be enabled by default")
	}
	return obj
}

func checkX509Resource(t *testing.T, res engine.Res, apply, want bool) {
	t.Helper()
	ok, err := res.CheckApply(context.Background(), apply)
	if err != nil || ok != want {
		t.Fatalf("%s CheckApply(%t) = %t, %v; want %t", res, apply, ok, err, want)
	}
}

func readX509TestFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestX509KeyIdentityPin(t *testing.T) {
	obj := newX509TestKey(t)
	checkX509Resource(t, obj, false, false)
	_, err := os.Stat(obj.Name())
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("check-only created the key: %v", err)
	}
	checkX509Resource(t, obj, true, false)
	first := readX509TestFile(t, obj.Name())
	key, err := x509ReadPrivateKey(obj.Name())
	if err != nil {
		t.Fatal(err)
	}
	spki, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	pin := readX509TestFile(t, obj.FingerprintFile)
	if string(pin) != fmt.Sprintf("%x\n", sha256.Sum256(spki)) {
		t.Fatalf("unexpected fingerprint %q", pin)
	}
	obj.Create = false
	checkX509Resource(t, obj, true, true)
	if err := os.Remove(obj.FingerprintFile); err != nil {
		t.Fatal(err)
	}
	checkX509Resource(t, obj, false, false)
	checkX509Resource(t, obj, true, false)
	if !bytes.Equal(first, readX509TestFile(t, obj.Name())) || !bytes.Equal(pin, readX509TestFile(t, obj.FingerprintFile)) {
		t.Fatal("recovering a missing fingerprint rotated the identity")
	}

	if err := os.WriteFile(obj.FingerprintFile, []byte("different\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := obj.CheckApply(context.Background(), true); err == nil {
		t.Fatal("accepted a conflicting fingerprint")
	}
	if !bytes.Equal(first, readX509TestFile(t, obj.Name())) || string(readX509TestFile(t, obj.FingerprintFile)) != "different\n" {
		t.Fatal("overwrote a conflicting identity")
	}
	obj.Create = true
	if err := os.Remove(obj.Name()); err != nil {
		t.Fatal(err)
	}
	if _, err := obj.CheckApply(context.Background(), true); err == nil {
		t.Fatal("generated a replacement for a pinned, missing key")
	}
	if err := os.Remove(obj.FingerprintFile); err != nil {
		t.Fatal(err)
	}
	obj.Create = false
	if _, err := obj.CheckApply(context.Background(), true); err == nil {
		t.Fatal("created a missing key with create=false")
	}
}

func TestX509KeyRefusesUnsafeFiles(t *testing.T) {
	obj := newX509TestKey(t)
	if err := os.WriteFile(obj.Name(), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := obj.CheckApply(context.Background(), true); err == nil {
		t.Fatal("overwrote a malformed private key")
	}
	if err := os.Remove(obj.Name()); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(obj.Name()+".missing", obj.Name()); err != nil {
		t.Fatal(err)
	}
	if _, err := obj.CheckApply(context.Background(), true); err == nil {
		t.Fatal("accepted a symlink")
	}
	if err := os.Remove(obj.Name()); err != nil {
		t.Fatal(err)
	}
	checkX509Resource(t, obj, true, false)
	if err := os.Chmod(obj.Name(), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := obj.CheckApply(context.Background(), false); err == nil {
		t.Fatal("accepted group-readable private key")
	}
}

func TestX509KeyConcurrentCreation(t *testing.T) {
	obj := newX509TestKey(t)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, err := obj.CheckApply(context.Background(), true); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	checkX509Resource(t, obj, true, true)
}

func TestX509CSRConvergence(t *testing.T) {
	keyRes := newX509TestKey(t)
	checkX509Resource(t, keyRes, true, false)
	obj := &X509CSRRes{Key: keyRes.Name(), DNSNames: []string{"a.example.org", "b.example.org"}, URIs: []string{"spiffe://example.org/device/test"}}
	obj.SetName(obj.Key + ".csr")
	if err := obj.Validate(); err != nil {
		t.Fatal(err)
	}
	checkX509Resource(t, obj, false, false)
	if _, err := os.Stat(obj.Name()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("check-only created the CSR: %v", err)
	}
	checkX509Resource(t, obj, true, false)
	first := readX509TestFile(t, obj.Name())
	block, _ := pem.Decode(first)
	req, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil || req.CheckSignature() != nil {
		t.Fatalf("invalid generated request: %v", err)
	}
	if len(req.Subject.Names) != 0 || len(req.Extensions) != 1 || !req.Extensions[0].Critical || len(req.URIs) != 1 || req.URIs[0].String() != obj.URIs[0] || len(req.DNSNames) != 2 {
		t.Fatalf("unexpected subject or SANs: %v, %v", req.Subject, req.Extensions)
	}
	// A fresh instance accepts a matching request even when names are reordered.
	res := &X509CSRRes{Key: obj.Key, DNSNames: []string{"b.example.org", "a.example.org"}, URIs: obj.URIs}
	res.SetName(obj.Name())
	checkX509Resource(t, res, true, true)
	if !bytes.Equal(first, readX509TestFile(t, obj.Name())) {
		t.Fatal("rewrote matching CSR")
	}

	obj.CommonName = "service"
	checkX509Resource(t, obj, false, false)
	if !bytes.Equal(first, readX509TestFile(t, obj.Name())) {
		t.Fatal("dry run wrote a changed request")
	}
	checkX509Resource(t, obj, true, false)
	checkX509Resource(t, obj, true, true)
	key, err := x509ReadPrivateKey(obj.Key)
	if err != nil {
		t.Fatal(err)
	}
	uri, err := url.Parse(obj.URIs[0])
	if err != nil {
		t.Fatal(err)
	}
	for name, modify := range map[string]func(*x509.CertificateRequest){
		"organization": func(r *x509.CertificateRequest) { r.Subject.Organization = []string{"additional subject"} },
		"IP SAN":       func(r *x509.CertificateRequest) { r.IPAddresses = []net.IP{net.IPv4(127, 0, 0, 1)} },
		"email SAN":    func(r *x509.CertificateRequest) { r.EmailAddresses = []string{"user@example.org"} },
		"extra attribute": func(r *x509.CertificateRequest) {
			r.Attributes = []pkix.AttributeTypeAndValueSET{{Type: asn1.ObjectIdentifier{1, 2, 3}, Value: [][]pkix.AttributeTypeAndValue{{{Type: asn1.ObjectIdentifier{1, 2, 3, 4}, Value: "extra"}}}}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			template := &x509.CertificateRequest{Subject: pkix.Name{CommonName: obj.CommonName}, DNSNames: obj.DNSNames, URIs: []*url.URL{uri}}
			modify(template)
			der, err := x509.CreateCertificateRequest(rand.Reader, template, key)
			if err != nil {
				t.Fatal(err)
			}
			if obj.matches(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}), key) {
				t.Fatal("accepted CSR with additional attributes")
			}
		})
	}
	current := readX509TestFile(t, obj.Name())
	otherKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if obj.matches(current, otherKey) {
		t.Fatal("accepted signature from a different key")
	}
	block, _ = pem.Decode(current)
	block.Bytes[len(block.Bytes)-1] ^= 1
	if obj.matches(pem.EncodeToMemory(block), key) {
		t.Fatal("accepted damaged signature")
	}
}

func TestX509ResourceValidation(t *testing.T) {
	key := newX509TestKey(t)
	key.FingerprintFile = key.Name()
	if key.Validate() == nil {
		t.Fatal("key path aliases fingerprint")
	}
	csr := &X509CSRRes{Key: key.Name()}
	csr.SetName(key.Name())
	if csr.Validate() == nil {
		t.Fatal("key path aliases CSR")
	}
	csr.SetName(key.Name() + ".csr")
	csr.URIs = []string{"relative"}
	if csr.Validate() == nil {
		t.Fatal("accepted relative SAN URI")
	}
	csr.URIs = nil
	csr.DNSNames = []string{"non-ascii-ä"}
	if csr.Validate() == nil {
		t.Fatal("accepted a non-IA5 DNS SAN")
	}
}

func TestX509KeyAndCSRRejectPathAliases(t *testing.T) {
	key := newX509TestKey(t)
	aliasDir := filepath.Join(t.TempDir(), "alias")
	keyAlias := filepath.Join(aliasDir, filepath.Base(key.Name()))
	key.FingerprintFile = keyAlias
	if err := key.Validate(); err != nil {
		t.Fatalf("declaration with a pending directory: %v", err)
	}
	if err := os.Symlink(filepath.Dir(key.Name()), aliasDir); err != nil {
		t.Fatal(err)
	}
	if _, err := key.CheckApply(context.Background(), true); err == nil {
		t.Fatal("created a key at its fingerprint location")
	}
	if _, err := os.Stat(key.Name()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("key created before alias check: %v", err)
	}

	key.FingerprintFile = ""
	checkX509Resource(t, key, true, false)
	before := readX509TestFile(t, key.Name())
	csr := &X509CSRRes{Key: key.Name()}
	csr.SetName(keyAlias)
	for _, apply := range []bool{false, true} {
		if _, err := csr.CheckApply(context.Background(), apply); err == nil {
			t.Fatalf("accepted CSR at key location with apply=%t", apply)
		}
	}
	if !bytes.Equal(before, readX509TestFile(t, key.Name())) {
		t.Fatal("replaced a private key with a CSR")
	}

	hardLink := filepath.Join(t.TempDir(), "hard-link.pem")
	if err := os.Link(key.Name(), hardLink); err != nil {
		t.Fatal(err)
	}
	csr.SetName(hardLink)
	if _, err := csr.CheckApply(context.Background(), true); err == nil {
		t.Fatal("accepted hard-linked input and output")
	}
	if !bytes.Equal(before, readX509TestFile(t, hardLink)) {
		t.Fatal("replaced a hard-linked key with a CSR")
	}
}
