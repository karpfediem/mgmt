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
	"encoding/pem"
	"errors"
	"fmt"
	"os"

	"github.com/purpleidea/mgmt/engine"
	"github.com/purpleidea/mgmt/engine/traits"
)

func init() {
	engine.RegisterResource("x509:key", func() engine.Res { return &X509KeyRes{} })
}

// X509KeyRes maintains an unencrypted PKCS#8 PEM ECDSA P-256 private key at
// the resource name. Its parent directory must exist and be trusted. A key
// that fails validation requires operator intervention to preserve identity.
type X509KeyRes struct {
	traits.Base
	init *engine.Init

	// Create permits generating a missing key. It defaults to true.
	Create bool `lang:"create" yaml:"create"`

	// FingerprintFile stores the lowercase hex SHA-256 digest of the DER
	// SubjectPublicKeyInfo followed by a newline. An existing fingerprint
	// pins the identity, including if the private key subsequently goes missing.
	FingerprintFile string `lang:"fingerprint_file" yaml:"fingerprint_file"`
}

// Default returns the resource defaults.
func (obj *X509KeyRes) Default() engine.Res {
	return &X509KeyRes{Create: true}
}

// Validate checks the declared credential paths.
func (obj *X509KeyRes) Validate() error {
	if !x509FilePath(obj.Name()) {
		return fmt.Errorf("resource name must be an absolute file path")
	}
	if path := obj.FingerprintFile; path != "" && (!x509FilePath(path) || path == obj.Name()) {
		return fmt.Errorf("fingerprint_file must be a distinct absolute file path")
	}
	return nil
}

// Init initializes the resource.
func (obj *X509KeyRes) Init(init *engine.Init) error {
	obj.init = init
	return nil
}

// Cleanup releases resource state.
func (obj *X509KeyRes) Cleanup() error { return nil }

// Watch monitors the private key and its optional identity pin.
func (obj *X509KeyRes) Watch(ctx context.Context) error {
	return x509Watch(ctx, obj.init, obj.Name(), obj.FingerprintFile)
}

// CheckApply validates the existing identity and completes interrupted first-use
// provisioning. Exclusive publication also preserves a concurrent creator's key.
func (obj *X509KeyRes) CheckApply(ctx context.Context, apply bool) (bool, error) {
	if err := x509DistinctDestination(obj.Name(), obj.FingerprintFile); err != nil {
		return false, err
	}
	var pin []byte
	pinned := false
	if obj.FingerprintFile != "" {
		data, _, err := x509ReadFile(obj.FingerprintFile)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
		pin, pinned = data, err == nil
	}
	key, err := x509ReadPrivateKey(obj.Name())
	created := false
	if errors.Is(err, os.ErrNotExist) {
		if pinned || !obj.Create {
			return false, fmt.Errorf("private key missing at %s", obj.Name())
		}
		if !apply {
			return false, nil
		}
		key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return false, err
		}
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			return false, err
		}
		data := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
		if err := x509WriteFile(obj.Name(), data, 0600, true, obj.FingerprintFile); err != nil {
			if !errors.Is(err, os.ErrExist) {
				return false, err
			}
			key, err = x509ReadPrivateKey(obj.Name())
			if err != nil {
				return false, err
			}
		}
		created = true
	} else if err != nil {
		return false, err
	}
	if obj.FingerprintFile == "" {
		return !created, nil
	}

	spki, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return false, err
	}
	want := fmt.Appendf(nil, "%x\n", sha256.Sum256(spki))
	if pinned {
		if !bytes.Equal(pin, want) {
			return false, fmt.Errorf("private key does not match %s", obj.FingerprintFile)
		}
		return !created, nil
	}
	if !apply {
		return false, nil
	}
	if err := x509WriteFile(obj.FingerprintFile, want, 0644, true, obj.Name()); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return false, err
		}
		pin, _, err = x509ReadFile(obj.FingerprintFile)
		if err != nil {
			return false, err
		}
		if !bytes.Equal(pin, want) {
			return false, fmt.Errorf("private key does not match %s", obj.FingerprintFile)
		}
	}
	return false, nil
}

// Cmp compares two declarations.
func (obj *X509KeyRes) Cmp(other engine.Res) error {
	res, ok := other.(*X509KeyRes)
	if !ok || obj.Create != res.Create || obj.FingerprintFile != res.FingerprintFile {
		return fmt.Errorf("key declarations differ")
	}
	return nil
}

// UnmarshalYAML preserves defaults for omitted fields.
func (obj *X509KeyRes) UnmarshalYAML(unmarshal func(interface{}) error) error {
	type rawRes X509KeyRes
	res := rawRes(*obj.Default().(*X509KeyRes))
	if err := unmarshal(&res); err != nil {
		return err
	}
	*obj = X509KeyRes(res)
	return nil
}
