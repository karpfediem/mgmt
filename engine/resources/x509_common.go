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
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/purpleidea/mgmt/engine"
	"github.com/purpleidea/mgmt/util/recwatch"
)

// x509FilePath requires unambiguous file names, including for dependency watches.
func x509FilePath(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && path != "/"
}

func x509ReadFile(path string) ([]byte, os.FileMode, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, 0, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, 0, err
	}
	if !info.Mode().IsRegular() {
		return nil, 0, fmt.Errorf("%s must be a regular file", path)
	}
	const limit = 1 << 20 // applies to individual credentials and PEM bundles
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if len(data) > limit {
		return nil, 0, fmt.Errorf("%s exceeds %d bytes", path, limit)
	}
	return data, info.Mode(), err
}

// x509DistinctDestination checks the live filesystem, including hard links,
// symlinked parents and CA bundles whose final component is a symlink.
func x509DistinctDestination(path string, inputs ...string) error {
	dest, err := os.Stat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, input := range inputs {
		if input == "" {
			continue
		}
		source, err := os.Stat(input)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if path == input || (dest != nil && source != nil && os.SameFile(dest, source)) {
			return fmt.Errorf("credential destination %q aliases %q", path, input)
		}
	}
	return nil
}

// x509WriteFile publishes only complete credentials. Exclusive creation ensures
// that another resource invocation cannot replace an established identity.
func x509WriteFile(path string, data []byte, mode os.FileMode, exclusive bool, inputs ...string) error {
	// Use one resolved directory for staging, alias checks and publication.
	// Rotating a symlink in the original path must not redirect the rename.
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return err
	}
	path = filepath.Join(parent, filepath.Base(path))
	dir, err := os.Open(parent)
	if err != nil {
		return err
	}
	defer dir.Close()
	tmp, err := os.CreateTemp(dir.Name(), ".mgmt-x509-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	// A trust or directory link may have changed during issuance or staging.
	if err := x509DistinctDestination(path, inputs...); err != nil {
		return err
	}
	if exclusive {
		if err := os.Link(tmp.Name(), path); err != nil {
			return err
		}
		if err := os.Remove(tmp.Name()); err != nil {
			return err
		}
	} else if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	return dir.Sync()
}

func x509SinglePEM(data []byte) (*pem.Block, error) {
	data = bytes.TrimSpace(data)
	block, rest := pem.Decode(data)
	if block == nil || !bytes.HasPrefix(data, []byte("-----BEGIN "+block.Type+"-----")) || len(block.Headers) != 0 || len(bytes.TrimSpace(rest)) != 0 || bytes.Count(data, []byte("-----BEGIN ")) != 1 {
		return nil, errors.New("expected a single unencrypted PEM block")
	}
	return block, nil
}

func x509DecodePEM(data []byte, kind string) ([]byte, error) {
	block, err := x509SinglePEM(data)
	if err != nil || block.Type != kind {
		return nil, fmt.Errorf("expected a single %s PEM block", kind)
	}
	return block.Bytes, nil
}

func x509ParsePrivateKey(data []byte) (*ecdsa.PrivateKey, error) {
	der, err := x509DecodePEM(data, "PRIVATE KEY")
	if err != nil {
		return nil, err
	}
	value, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, fmt.Errorf("invalid PKCS#8 private key")
	}
	key, ok := value.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, fmt.Errorf("expected an ECDSA P-256 private key")
	}
	return key, nil
}

func x509ParseSignedCSR(der []byte) (*x509.CertificateRequest, error) {
	csr, err := x509.ParseCertificateRequest(der)
	if err != nil {
		return nil, err
	}
	if err := csr.CheckSignature(); err != nil {
		return nil, fmt.Errorf("invalid request signature: %w", err)
	}
	return csr, nil
}

func x509ReadPrivateKey(path string) (*ecdsa.PrivateKey, error) {
	data, mode, err := x509ReadFile(path)
	if err != nil {
		return nil, err
	}
	if mode.Perm()&0077 != 0 {
		return nil, fmt.Errorf("%s permits group or other access to a private key", path)
	}
	return x509ParsePrivateKey(data)
}

func x509Watch(ctx context.Context, init *engine.Init, paths ...string) error {
	return x509WatchUntil(ctx, init, nil, paths...)
}

// x509WatchedNames includes symlinks in path components and their targets.
// A dangling link remains observable when its target is created later.
func x509WatchedNames(paths []string) map[string]bool {
	names := make(map[string]bool)
	for _, path := range paths {
		for depth := 0; path != "" && depth < 40; depth++ {
			if names[path] {
				break
			}
			names[path] = true
			components := strings.Split(strings.TrimPrefix(path, "/"), "/")
			current := "/"
			path = ""
			for i, component := range components {
				current = filepath.Join(current, component)
				target, err := os.Readlink(current)
				if err != nil {
					continue
				}
				names[current] = true
				if !filepath.IsAbs(target) {
					target = filepath.Join(filepath.Dir(current), target)
				}
				path = filepath.Join(target, filepath.Join(components[i+1:]...))
				break
			}
		}
	}
	return names
}

// x509WatchUntil wakes the engine on filesystem changes and at an optional
// absolute deadline. An elapsed deadline emits once until the files change.
func x509WatchUntil(ctx context.Context, init *engine.Init, deadline func() time.Time, paths ...string) error {
	for ctx.Err() == nil {
		if err := x509WatchCredentialDirs(ctx, init, deadline, paths); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// Watch parents so atomic replacements and symlink retargeting are visible.
// After a relevant change, rebuild watches and then recheck the credentials.
func x509WatchCredentialDirs(ctx context.Context, init *engine.Init, deadline func() time.Time, paths []string) error {
	names := x509WatchedNames(paths)
	dirs := make(map[string]bool)
	var channels []<-chan *recwatch.Event
	for name := range names {
		dir := filepath.Dir(name)
		if dirs[dir] {
			continue
		}
		dirs[dir] = true
		watch, err := recwatch.NewRecWatcher(ctx, dir+"/", false)
		if err != nil {
			return err
		}
		defer watch.Cleanup()
		channels = append(channels, watch.Events())
	}
	watchCtx, cancel := context.WithCancel(ctx)
	defer cancel() // unblock event forwarding before closing watchers
	events := recwatch.MergeChannels(watchCtx, channels...)

	// Catch a link change between initial resolution and installing watches.
	if !maps.Equal(names, x509WatchedNames(paths)) {
		return nil
	}
	var alarm <-chan time.Time
	if deadline != nil {
		if at := deadline(); !at.IsZero() {
			timer := time.NewTimer(time.Until(at))
			defer timer.Stop()
			alarm = timer.C
		}
	}
	if err := init.Event(ctx); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-alarm:
			alarm = nil
			if err := init.Event(ctx); err != nil {
				return err
			}
		case event, open := <-events:
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !open || event == nil {
				return fmt.Errorf("credential file watcher closed unexpectedly")
			}
			if event.Error != nil {
				return event.Error
			}
			for name := range names {
				if name == event.Body.Name || strings.HasPrefix(name, event.Body.Name+"/") {
					return nil
				}
			}
		}
	}
}
