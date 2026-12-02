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
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"time"

	"github.com/purpleidea/mgmt/engine"
	"github.com/purpleidea/mgmt/engine/traits"
)

func init() {
	engine.RegisterResource("x509:certificate", func() engine.Res { return &X509CertificateRes{} })
}

// X509CertificateRes obtains and renews a TLS client certificate from an HTTPS
// endpoint that accepts a PEM-encoded PKCS#10 request and returns a leaf-first
// PEM certificate chain. The resource name is the absolute output file path.
type X509CertificateRes struct {
	traits.Base
	init *engine.Init

	// Request is the absolute path to the signed PKCS#10 request.
	Request string `lang:"request" yaml:"request"`
	// URL is the HTTPS enrollment endpoint.
	URL string `lang:"url" yaml:"url"`
	// TLSCA is the absolute path to the PEM trust anchors for the HTTPS server.
	TLSCA string `lang:"tls_ca" yaml:"tls_ca"`
	// IssuerCA is the absolute path to the PEM trust anchors for the issued certificate.
	IssuerCA string `lang:"issuer_ca" yaml:"issuer_ca"`
	// IssuerSubjectOIDs lists additional subject attributes the issuer may supply
	// when absent from the request. Each entry is a dotted decimal object identifier.
	IssuerSubjectOIDs []string `lang:"issuer_subject_oids" yaml:"issuer_subject_oids"`
	// RenewBefore is the number of seconds before expiry to request renewal. The
	// window is limited to one quarter of the verified chain's validity period.
	RenewBefore uint32 `lang:"renew_before" yaml:"renew_before"`
}

// Default returns the default renewal window.
func (obj *X509CertificateRes) Default() engine.Res {
	return &X509CertificateRes{RenewBefore: 240}
}

// Validate checks the enrollment endpoint and the input and output paths.
func (obj *X509CertificateRes) Validate() error {
	for _, path := range []string{obj.Name(), obj.Request, obj.TLSCA, obj.IssuerCA} {
		if !x509FilePath(path) {
			return fmt.Errorf("expected a clean absolute file path, got %q", path)
		}
	}
	if obj.Name() == obj.Request || obj.Name() == obj.TLSCA || obj.Name() == obj.IssuerCA {
		return errors.New("certificate destination must differ from its inputs")
	}
	endpoint, err := url.Parse(obj.URL)
	if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.Fragment != "" {
		return errors.New("expected an absolute HTTPS enrollment URL without credentials or fragment")
	}
	for _, oid := range obj.IssuerSubjectOIDs {
		if _, err := x509.ParseOID(oid); err != nil {
			return fmt.Errorf("invalid issuer subject OID %q: %w", oid, err)
		}
	}
	return nil
}

// Init initializes the resource.
func (obj *X509CertificateRes) Init(init *engine.Init) error {
	obj.init = init
	return nil
}

// Cleanup releases resource state.
func (obj *X509CertificateRes) Cleanup() error {
	return nil
}

// Watch observes trust, request, and certificate changes, and emits an event at renewal time.
func (obj *X509CertificateRes) Watch(ctx context.Context) error {
	deadline := func() time.Time {
		chain, _, err := x509ReadFile(obj.Name())
		if err != nil {
			return time.Time{}
		}
		certs, err := x509CertificatePEMs(chain)
		if err != nil {
			return time.Time{}
		}
		roots, err := x509CertificateRoots(obj.IssuerCA)
		if err != nil {
			return time.Time{}
		}
		at, _ := obj.renewalTime(certs, roots, time.Now()) // the initial event handles invalid chains
		return at
	}
	return x509WatchUntil(ctx, obj.init, deadline, obj.Request, obj.TLSCA, obj.IssuerCA, obj.Name())
}

func x509CertificatePEMs(data []byte) ([]*x509.Certificate, error) {
	var certs []*x509.Certificate
	for len(bytes.TrimSpace(data)) > 0 {
		// Isolate each block before decoding so pem.Decode cannot skip malformed
		// input to find a later certificate. Reject unrelated blocks and text.
		const end = "-----END CERTIFICATE-----"
		i := bytes.Index(data, []byte(end))
		if i < 0 {
			return nil, errors.New("expected a certificate PEM block")
		}
		i += len(end)
		der, err := x509DecodePEM(data[:i], "CERTIFICATE")
		if err != nil {
			return nil, err
		}
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			return nil, err
		}
		certs = append(certs, cert)
		data = bytes.TrimSpace(data[i:])
	}
	if len(certs) == 0 {
		return nil, errors.New("empty certificate PEM")
	}
	return certs, nil
}

func x509CertificateRoots(path string) (*x509.CertPool, error) {
	// Public, administrator-configured trust bundles may be symlinks, e.g.
	// from /etc to an immutable package store.
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	data, _, err := x509ReadFile(target)
	if err != nil {
		return nil, err
	}
	// System CA bundles commonly put a descriptive label before each PEM
	// block. Allow those labels on this trusted input only.
	expected := bytes.Count(data, []byte("-----BEGIN "))
	roots := x509.NewCertPool()
	count := 0
	for {
		block, rest := pem.Decode(data)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" || len(block.Headers) != 0 {
			return nil, fmt.Errorf("unexpected PEM block in trust bundle %s", path)
		}
		root, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("parse trust bundle %s: %w", path, err)
		}
		if !root.IsCA {
			return nil, fmt.Errorf("trust bundle %s contains a non-CA certificate", path)
		}
		roots.AddCert(root)
		count++
		data = rest
	}
	if count == 0 || count != expected {
		return nil, fmt.Errorf("invalid trust bundle %s", path)
	}
	return roots, nil
}

func x509CertificateRequest(data []byte) (*x509.CertificateRequest, error) {
	der, err := x509DecodePEM(data, "CERTIFICATE REQUEST")
	if err != nil {
		return nil, err
	}
	if len(data) > 16*1024 {
		return nil, errors.New("expected one PKCS#10 request of at most 16 KiB")
	}
	csr, err := x509.ParseCertificateRequest(der)
	if err != nil {
		return nil, err
	}
	if err := csr.CheckSignature(); err != nil {
		return nil, fmt.Errorf("invalid request signature: %w", err)
	}
	return csr, nil
}

// Compare signed GeneralName values instead of just the DNS, IP, email, and
// URI fields exposed by crypto/x509. Unknown name types also carry identities.
func x509CertificateSANs(exts []pkix.Extension) ([]string, error) {
	for _, ext := range exts {
		if !ext.Id.Equal(x509SAN) {
			continue
		}
		var names []asn1.RawValue
		if rest, err := asn1.Unmarshal(ext.Value, &names); err != nil || len(rest) != 0 || len(names) == 0 {
			return nil, errors.New("invalid subject alternative name")
		}
		encoded := make([]string, len(names))
		for i, name := range names {
			encoded[i] = string(name.FullBytes)
		}
		slices.Sort(encoded)
		return encoded, nil
	}
	return nil, nil
}

func (obj *X509CertificateRes) matchesSubject(csr *x509.CertificateRequest, leaf *x509.Certificate) bool {
	if bytes.Equal(csr.RawSubject, leaf.RawSubject) {
		return true
	}
	var requested, issued pkix.RDNSequence
	if rest, err := asn1.Unmarshal(csr.RawSubject, &requested); err != nil || len(rest) != 0 {
		return false
	}
	if rest, err := asn1.Unmarshal(leaf.RawSubject, &issued); err != nil || len(rest) != 0 {
		return false
	}
	// Preserve grouped RDNs and any attributes explicitly present in the CSR.
	for i := range issued {
		issued[i] = slices.DeleteFunc(issued[i], func(attr pkix.AttributeTypeAndValue) bool {
			return slices.Contains(obj.IssuerSubjectOIDs, attr.Type.String()) &&
				!slices.ContainsFunc(csr.Subject.Names, func(want pkix.AttributeTypeAndValue) bool {
					return want.Type.Equal(attr.Type)
				})
		})
	}
	issued = slices.DeleteFunc(issued, func(rdn pkix.RelativeDistinguishedNameSET) bool { return len(rdn) == 0 })
	return slices.EqualFunc(issued, requested, func(a, b pkix.RelativeDistinguishedNameSET) bool {
		return reflect.DeepEqual(a, b)
	})
}

func (obj *X509CertificateRes) verify(data []byte, csr *x509.CertificateRequest, roots *x509.CertPool, now time.Time) error {
	certs, err := x509CertificatePEMs(data)
	if err != nil {
		return err
	}
	leaf := certs[0]
	if !bytes.Equal(leaf.RawSubjectPublicKeyInfo, csr.RawSubjectPublicKeyInfo) ||
		!obj.matchesSubject(csr, leaf) {
		return errors.New("issued certificate key or subject differs from request")
	}
	want, err := x509CertificateSANs(csr.Extensions)
	if err != nil {
		return err
	}
	got, err := x509CertificateSANs(leaf.Extensions)
	if err != nil {
		return err
	}
	if !slices.Equal(want, got) {
		return errors.New("issued certificate alternative names differ from request")
	}
	if leaf.IsCA || leaf.KeyUsage&(x509.KeyUsageCertSign|x509.KeyUsageCRLSign) != 0 ||
		!slices.Contains(leaf.ExtKeyUsage, x509.ExtKeyUsageClientAuth) {
		return errors.New("expected a TLS client certificate without CA privileges")
	}
	// Certificate.Verify checks extended key usages but ignores the leaf's
	// keyUsage bits. If the issuer supplied keyUsage it must permit TLS signing.
	if leaf.KeyUsage&x509.KeyUsageDigitalSignature == 0 && slices.ContainsFunc(leaf.Extensions, func(ext pkix.Extension) bool {
		return ext.Id.Equal(asn1.ObjectIdentifier{2, 5, 29, 15})
	}) {
		return errors.New("issued certificate key usage excludes digital signatures")
	}
	deadline, err := obj.renewalTime(certs, roots, now)
	if err != nil {
		return err
	}
	if !now.Before(deadline) {
		return errors.New("certificate is due for renewal")
	}
	return nil
}

// renewalTime uses the validity shared by the leaf, intermediates, and trust
// anchor. Any one verified path suffices when a bundle contains alternate roots.
func (obj *X509CertificateRes) renewalTime(certs []*x509.Certificate, roots *x509.CertPool, now time.Time) (time.Time, error) {
	intermediates := x509.NewCertPool()
	for i := 1; i < len(certs); i++ {
		if err := certs[i-1].CheckSignatureFrom(certs[i]); err != nil {
			return time.Time{}, fmt.Errorf("invalid leaf-first chain: %w", err)
		}
		intermediates.AddCert(certs[i])
	}
	paths, err := certs[0].Verify(x509.VerifyOptions{
		Roots: roots, Intermediates: intermediates, CurrentTime: now,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	})
	if err != nil {
		return time.Time{}, fmt.Errorf("verify issued certificate: %w", err)
	}
	var latest time.Time
	for _, path := range paths {
		start, end := path[0].NotBefore, path[0].NotAfter
		for _, issuer := range path[1:] {
			if issuer.NotBefore.After(start) {
				start = issuer.NotBefore
			}
			if issuer.NotAfter.Before(end) {
				end = issuer.NotAfter
			}
		}
		window := min(time.Duration(obj.RenewBefore)*time.Second, end.Sub(start)/4)
		if at := end.Add(-window); at.After(latest) {
			latest = at
		}
	}
	return latest, nil
}

func (obj *X509CertificateRes) submit(ctx context.Context, data []byte) ([]byte, error) {
	roots, err := x509CertificateRoots(obj.TLSCA)
	if err != nil {
		return nil, err
	}
	transport := &http.Transport{
		TLSClientConfig:        &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		MaxResponseHeaderBytes: 16 * 1024,
		DisableCompression:     true,
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport:     transport,
		Timeout:       10 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, obj.URL, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/pkcs10")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("enrollment endpoint returned HTTP %d", resp.StatusCode)
	}
	const limit = 32 * 1024
	chain, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if len(chain) > limit {
		return nil, fmt.Errorf("certificate response exceeds %d bytes", limit)
	}
	return chain, nil
}

// CheckApply validates the installed certificate offline. Only apply can issue a
// request, and the previous chain is replaced only after validating the response.
func (obj *X509CertificateRes) CheckApply(ctx context.Context, apply bool) (bool, error) {
	if err := x509DistinctDestination(obj.Name(), obj.Request, obj.TLSCA, obj.IssuerCA); err != nil {
		return false, err
	}
	request, _, err := x509ReadFile(obj.Request)
	if err != nil {
		return false, err
	}
	csr, err := x509CertificateRequest(request)
	if err != nil {
		return false, err
	}
	roots, err := x509CertificateRoots(obj.IssuerCA)
	if err != nil {
		return false, err
	}
	current, _, err := x509ReadFile(obj.Name())
	if err == nil && obj.verify(current, csr, roots, time.Now()) == nil {
		return true, nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if !apply {
		return false, nil
	}
	chain, err := obj.submit(ctx, request)
	if err != nil {
		return false, err
	}
	if err := obj.verify(chain, csr, roots, time.Now()); err != nil {
		return false, err
	}
	return false, x509WriteFile(obj.Name(), chain, 0600, false, obj.Request, obj.TLSCA, obj.IssuerCA)
}

// Cmp compares enrollment resource inputs.
func (obj *X509CertificateRes) Cmp(r engine.Res) error {
	other, ok := r.(*X509CertificateRes)
	if !ok || obj.Request != other.Request || obj.URL != other.URL || obj.TLSCA != other.TLSCA ||
		obj.IssuerCA != other.IssuerCA || obj.RenewBefore != other.RenewBefore ||
		!slices.Equal(obj.IssuerSubjectOIDs, other.IssuerSubjectOIDs) {
		return errors.New("certificate enrollment settings differ")
	}
	return nil
}

// UnmarshalYAML applies defaults before loading fields.
func (obj *X509CertificateRes) UnmarshalYAML(unmarshal func(interface{}) error) error {
	type raw X509CertificateRes
	def := obj.Default().(*X509CertificateRes)
	if err := unmarshal((*raw)(def)); err != nil {
		return err
	}
	*obj = *def
	return nil
}
