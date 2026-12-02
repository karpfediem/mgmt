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
	"crypto"
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"fmt"
	"os"

	"github.com/purpleidea/mgmt/engine"
	"github.com/purpleidea/mgmt/engine/traits"
)

func init() {
	engine.RegisterResource("x509:fingerprint", func() engine.Res { return &X509FingerprintRes{} })
}

// X509FingerprintRes writes the SHA-256 digest of a public key's DER
// SubjectPublicKeyInfo as lowercase hexadecimal followed by a newline. The
// resource name is the absolute output path. Private material stays local.
type X509FingerprintRes struct {
	traits.Base
	init *engine.Init

	// Source is the absolute path of a PEM public key, unencrypted private key,
	// signed PKCS#10 request or leaf-first certificate chain. Private keys
	// must be inaccessible to group and other users.
	Source string `lang:"source" yaml:"source"`
}

// Default returns the resource defaults.
func (obj *X509FingerprintRes) Default() engine.Res { return &X509FingerprintRes{} }

// Validate checks the source and output paths.
func (obj *X509FingerprintRes) Validate() error {
	if !x509FilePath(obj.Name()) || !x509FilePath(obj.Source) || obj.Name() == obj.Source {
		return errors.New("resource name and source must be distinct absolute file paths")
	}
	return nil
}

// Init initializes the resource.
func (obj *X509FingerprintRes) Init(init *engine.Init) error {
	obj.init = init
	return nil
}

// Cleanup releases resource state.
func (obj *X509FingerprintRes) Cleanup() error { return nil }

// Watch monitors the source material and derived digest.
func (obj *X509FingerprintRes) Watch(ctx context.Context) error {
	return x509Watch(ctx, obj.init, obj.Name(), obj.Source)
}

func x509FingerprintPublicKey(data []byte, mode os.FileMode) (crypto.PublicKey, error) {
	if bytes.HasPrefix(bytes.TrimSpace(data), []byte("-----BEGIN CERTIFICATE-----")) {
		certs, err := x509CertificatePEMs(data)
		if err != nil {
			return nil, err
		}
		for i := 1; i < len(certs); i++ {
			if err := certs[i-1].CheckSignatureFrom(certs[i]); err != nil {
				return nil, fmt.Errorf("invalid leaf-first certificate chain: %w", err)
			}
		}
		return certs[0].PublicKey, nil
	}
	block, err := x509SinglePEM(data)
	if err != nil {
		return nil, err
	}
	switch block.Type {
	case "PUBLIC KEY":
		return x509.ParsePKIXPublicKey(block.Bytes)
	case "RSA PUBLIC KEY":
		return x509.ParsePKCS1PublicKey(block.Bytes)
	case "CERTIFICATE REQUEST":
		csr, err := x509ParseSignedCSR(block.Bytes)
		if err != nil {
			return nil, err
		}
		return csr.PublicKey, nil
	case "PRIVATE KEY", "RSA PRIVATE KEY", "EC PRIVATE KEY":
		if mode.Perm()&0077 != 0 {
			return nil, errors.New("private key source permits group or other access")
		}
		var key any
		switch block.Type {
		case "PRIVATE KEY":
			key, err = x509.ParsePKCS8PrivateKey(block.Bytes)
		case "RSA PRIVATE KEY":
			key, err = x509.ParsePKCS1PrivateKey(block.Bytes)
		case "EC PRIVATE KEY":
			key, err = x509.ParseECPrivateKey(block.Bytes)
		}
		if err != nil {
			return nil, errors.New("invalid private key source")
		}
		public, ok := key.(interface{ Public() crypto.PublicKey })
		if !ok {
			return nil, errors.New("unsupported private key source")
		}
		return public.Public(), nil
	default:
		return nil, errors.New("expected a PEM key, certificate request or certificate")
	}
}

// CheckApply validates the source and reconciles the derived digest.
func (obj *X509FingerprintRes) CheckApply(ctx context.Context, apply bool) (bool, error) {
	if err := x509DistinctDestination(obj.Name(), obj.Source); err != nil {
		return false, err
	}
	data, mode, err := x509ReadFile(obj.Source)
	if err != nil {
		return false, err
	}
	key, err := x509FingerprintPublicKey(data, mode)
	if err != nil {
		return false, err
	}
	spki, err := x509.MarshalPKIXPublicKey(key)
	if err != nil {
		return false, err
	}
	want := fmt.Appendf(nil, "%x\n", sha256.Sum256(spki))
	got, _, err := x509ReadFile(obj.Name())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if bytes.Equal(got, want) {
		return true, nil
	}
	if !apply {
		return false, nil
	}
	return false, x509WriteFile(obj.Name(), want, 0644, false, obj.Source)
}

// Cmp compares fingerprint declarations.
func (obj *X509FingerprintRes) Cmp(other engine.Res) error {
	res, ok := other.(*X509FingerprintRes)
	if !ok || obj.Source != res.Source {
		return errors.New("fingerprint declarations differ")
	}
	return nil
}
