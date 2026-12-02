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
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/purpleidea/mgmt/engine"
	"github.com/purpleidea/mgmt/engine/traits"
)

func init() {
	engine.RegisterResource("x509:csr", func() engine.Res { return &X509CSRRes{} })
}

// X509CSRRes manages a PEM-encoded PKCS#10 request at the resource name. Its
// identity is the subject, requested SANs, and signing key. An already matching
// signature is retained across runs.
type X509CSRRes struct {
	traits.Base
	init *engine.Init

	// Key is the absolute path of an ECDSA P-256 PKCS#8 private key.
	Key string `lang:"key" yaml:"key"`
	// CommonName is an optional subject common name. For an empty subject,
	// the subjectAltName extension is marked critical.
	CommonName string `lang:"common_name" yaml:"common_name"`
	// DNSNames are the DNS subject alternative names to request.
	DNSNames []string `lang:"dns_names" yaml:"dns_names"`
	// URIs are the absolute URI subject alternative names to request.
	URIs []string `lang:"uris" yaml:"uris"`
}

// Default returns the resource defaults.
func (obj *X509CSRRes) Default() engine.Res { return &X509CSRRes{} }

// Validate checks the input key, output path and SAN encodings.
func (obj *X509CSRRes) Validate() error {
	if !x509FilePath(obj.Name()) || !x509FilePath(obj.Key) || obj.Name() == obj.Key {
		return fmt.Errorf("resource name and key must be distinct absolute file paths")
	}
	for _, name := range obj.sanNames() {
		if len(name.Bytes) == 0 || strings.IndexFunc(string(name.Bytes), func(r rune) bool { return r < '!' || r > '~' }) >= 0 {
			return fmt.Errorf("subject alternative names must contain printable ASCII")
		}
	}
	for _, uri := range obj.URIs {
		u, err := url.Parse(uri)
		if err != nil || !u.IsAbs() {
			return fmt.Errorf("invalid absolute URI %q", uri)
		}
	}
	return nil
}

// Init initializes the resource.
func (obj *X509CSRRes) Init(init *engine.Init) error {
	obj.init = init
	return nil
}

// Cleanup releases resource state.
func (obj *X509CSRRes) Cleanup() error { return nil }

// Watch monitors the request and its signing key.
func (obj *X509CSRRes) Watch(ctx context.Context) error {
	return x509Watch(ctx, obj.init, obj.Name(), obj.Key)
}

var x509SAN = asn1.ObjectIdentifier{2, 5, 29, 17}

func (obj *X509CSRRes) sanNames() []asn1.RawValue {
	var names []asn1.RawValue
	for _, name := range obj.DNSNames {
		names = append(names, asn1.RawValue{Class: asn1.ClassContextSpecific, Tag: 2, Bytes: []byte(name)})
	}
	for _, uri := range obj.URIs {
		names = append(names, asn1.RawValue{Class: asn1.ClassContextSpecific, Tag: 6, Bytes: []byte(uri)})
	}
	return names
}

// x509CSRAttributesMatch excludes attributes that the Go parser otherwise
// skips, such as a challenge password or extra values in an extension request.
func x509CSRAttributesMatch(req *x509.CertificateRequest) bool {
	var info struct {
		Version       int
		Subject, SPKI asn1.RawValue
		Attributes    []asn1.RawValue `asn1:"tag:0"`
	}
	if rest, err := asn1.Unmarshal(req.RawTBSCertificateRequest, &info); err != nil || len(rest) != 0 || info.Version != 0 {
		return false
	}
	if len(req.Extensions) == 0 {
		return len(info.Attributes) == 0
	}
	if len(info.Attributes) != 1 {
		return false
	}
	var attr struct {
		ID     asn1.ObjectIdentifier
		Values []asn1.RawValue `asn1:"set"`
	}
	rest, err := asn1.Unmarshal(info.Attributes[0].FullBytes, &attr)
	return err == nil && len(rest) == 0 && attr.ID.Equal(asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 9, 14}) && len(attr.Values) == 1
}

func (obj *X509CSRRes) matches(data []byte, key *ecdsa.PrivateKey) bool {
	der, err := x509DecodePEM(data, "CERTIFICATE REQUEST")
	if err != nil {
		return false
	}
	csr, err := x509.ParseCertificateRequest(der)
	if err != nil || csr.SignatureAlgorithm != x509.ECDSAWithSHA256 || csr.CheckSignature() != nil {
		return false
	}
	public, ok := csr.PublicKey.(*ecdsa.PublicKey)
	if !ok || !key.PublicKey.Equal(public) || !x509CSRAttributesMatch(csr) {
		return false
	}
	if obj.CommonName == "" {
		if len(csr.Subject.Names) != 0 {
			return false
		}
	} else if csr.Subject.CommonName != obj.CommonName || len(csr.Subject.Names) != 1 {
		return false
	}
	want := obj.sanNames()
	if len(want) == 0 {
		return len(csr.Extensions) == 0
	}
	if len(csr.Extensions) != 1 || !csr.Extensions[0].Id.Equal(x509SAN) || csr.Extensions[0].Critical != (obj.CommonName == "") {
		return false
	}
	var got []asn1.RawValue
	if rest, err := asn1.Unmarshal(csr.Extensions[0].Value, &got); err != nil || len(rest) != 0 || len(got) != len(want) {
		return false
	}
	// GeneralName ordering is immaterial. Include type and multiplicity so
	// that extra IP, email, URI or DNS names cannot match a smaller request.
	type generalName struct {
		tag   int
		value string
	}
	counts := make(map[generalName]int)
	for _, name := range want {
		counts[generalName{name.Tag, string(name.Bytes)}]++
	}
	for _, name := range got {
		id := generalName{name.Tag, string(name.Bytes)}
		if name.Class != asn1.ClassContextSpecific || name.IsCompound || counts[id] == 0 {
			return false
		}
		counts[id]--
	}
	return true
}

// CheckApply verifies the signature and the complete requested identity before
// deciding whether to create a fresh CSR. Check-only runs never sign.
func (obj *X509CSRRes) CheckApply(ctx context.Context, apply bool) (bool, error) {
	if err := x509DistinctDestination(obj.Name(), obj.Key); err != nil {
		return false, err
	}
	key, err := x509ReadPrivateKey(obj.Key)
	if err != nil {
		return false, err
	}
	data, _, err := x509ReadFile(obj.Name())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if err == nil && obj.matches(data, key) {
		return true, nil
	}
	if !apply {
		return false, nil
	}

	template := &x509.CertificateRequest{Subject: pkix.Name{CommonName: obj.CommonName}}
	if names := obj.sanNames(); len(names) != 0 {
		der, err := asn1.Marshal(names)
		if err != nil {
			return false, err
		}
		template.ExtraExtensions = []pkix.Extension{{Id: x509SAN, Critical: obj.CommonName == "", Value: der}}
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, template, key)
	if err != nil {
		return false, err
	}
	data = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})
	return false, x509WriteFile(obj.Name(), data, 0644, false, obj.Key)
}

// Cmp compares two declarations.
func (obj *X509CSRRes) Cmp(other engine.Res) error {
	res, ok := other.(*X509CSRRes)
	if !ok || obj.Key != res.Key || obj.CommonName != res.CommonName || !slices.Equal(obj.DNSNames, res.DNSNames) || !slices.Equal(obj.URIs, res.URIs) {
		return fmt.Errorf("certificate request declarations differ")
	}
	return nil
}
