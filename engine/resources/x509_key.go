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
	"crypto/elliptic"
	"crypto/rand"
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
}

// Default returns the resource defaults.
func (obj *X509KeyRes) Default() engine.Res {
	return &X509KeyRes{}
}

// Validate checks the declared credential paths.
func (obj *X509KeyRes) Validate() error {
	if !x509FilePath(obj.Name()) {
		return fmt.Errorf("resource name must be an absolute file path")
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

// Watch monitors the private key.
func (obj *X509KeyRes) Watch(ctx context.Context) error {
	return x509Watch(ctx, obj.init, obj.Name())
}

// CheckApply ensures the key exists, keeping any previously generated valid key.
// Exclusive publication also preserves a concurrent creator's key.
func (obj *X509KeyRes) CheckApply(ctx context.Context, apply bool) (bool, error) {
	_, err := x509ReadPrivateKey(obj.Name())
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if !apply {
		return false, nil
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return false, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return false, err
	}
	data := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	err = x509WriteFile(obj.Name(), data, 0600, true)
	if errors.Is(err, os.ErrExist) {
		_, err = x509ReadPrivateKey(obj.Name())
	}
	return false, err
}

// Cmp compares two declarations.
func (obj *X509KeyRes) Cmp(other engine.Res) error {
	if _, ok := other.(*X509KeyRes); !ok {
		return fmt.Errorf("resource is not an x509:key")
	}
	return nil
}
