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
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/purpleidea/mgmt/engine"
)

func TestX509FingerprintSourceFormats(t *testing.T) {
	f := newCertificateFixture(t)
	spki, err := x509.MarshalPKIXPublicKey(&f.key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	privateKey, err := x509.MarshalPKCS8PrivateKey(f.key)
	if err != nil {
		t.Fatal(err)
	}
	sec1, err := x509.MarshalECPrivateKey(f.key)
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("%x\n", sha256.Sum256(spki))
	for name, material := range map[string][]byte{
		"PKCS8":             pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privateKey}),
		"SEC1":              pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: sec1}),
		"SPKI":              pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: spki}),
		"CSR":               f.request,
		"certificate chain": append(f.issue(t, f.leaf(), &f.key.PublicKey), readX509TestFile(t, f.resource.IssuerCA)...),
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			resource, err := engine.NewNamedResource("x509:fingerprint", filepath.Join(dir, "fingerprint"))
			if err != nil {
				t.Fatal(err)
			}
			obj := resource.(*X509FingerprintRes)
			obj.Source = filepath.Join(dir, "source.pem")
			writeCertFixture(t, obj.Source, material)
			if err := obj.Validate(); err != nil {
				t.Fatal(err)
			}
			checkX509Resource(t, obj, false, false)
			if _, err := os.Stat(obj.Name()); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("check-only produced a fingerprint: %v", err)
			}
			checkX509Resource(t, obj, true, false)
			if got := string(readX509TestFile(t, obj.Name())); got != want {
				t.Fatalf("fingerprint = %q, want %q", got, want)
			}
			checkX509Resource(t, obj, true, true)
			if name == "PKCS8" || name == "SEC1" {
				if err := os.Chmod(obj.Source, 0644); err != nil {
					t.Fatal(err)
				}
				if _, err := obj.CheckApply(t.Context(), true); err == nil {
					t.Fatal("accepted a group-readable private key source")
				}
			}
		})
	}
}

func TestX509FingerprintReconcilesAndPreservesOutput(t *testing.T) {
	f := newCertificateFixture(t)
	obj := &X509FingerprintRes{Source: f.resource.Request}
	obj.SetName(filepath.Join(filepath.Dir(obj.Source), "fingerprint"))
	checkX509Resource(t, obj, true, false)
	original := readX509TestFile(t, obj.Name())
	badDER := bytes.Clone(f.csr.Raw)
	badDER[len(badDER)-1] ^= 1
	for _, material := range [][]byte{
		[]byte("malformed source"),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: badDER}),
	} {
		writeCertFixture(t, obj.Source, material)
		if _, err := obj.CheckApply(t.Context(), true); err == nil {
			t.Fatal("accepted malformed input or a CSR with a modified signature")
		}
		if !bytes.Equal(readX509TestFile(t, obj.Name()), original) {
			t.Fatal("replaced fingerprint after reading an invalid source")
		}
	}
	writeCertFixture(t, obj.Source, readX509TestFile(t, f.resource.IssuerCA))
	want := fmt.Sprintf("%x\n", sha256.Sum256(f.issuer.RawSubjectPublicKeyInfo))
	checkX509Resource(t, obj, false, false)
	if !bytes.Equal(readX509TestFile(t, obj.Name()), original) {
		t.Fatal("check-only replaced the prior fingerprint")
	}
	checkX509Resource(t, obj, true, false)
	if got := string(readX509TestFile(t, obj.Name())); got != want {
		t.Fatalf("rotated source fingerprint = %q, want %q", got, want)
	}
}

func TestX509FingerprintProtectsAliasedSource(t *testing.T) {
	f := newCertificateFixture(t)
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(filepath.Dir(f.resource.Request), alias); err != nil {
		t.Fatal(err)
	}
	obj := &X509FingerprintRes{Source: f.resource.Request}
	obj.SetName(filepath.Join(alias, filepath.Base(obj.Source)))
	if _, err := obj.CheckApply(t.Context(), true); err == nil {
		t.Fatal("accepted an output aliasing the source through its parent directory")
	}
	if !bytes.Equal(readX509TestFile(t, obj.Source), f.request) {
		t.Fatal("overwrote the aliased source")
	}
}
