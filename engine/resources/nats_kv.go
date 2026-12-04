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
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/purpleidea/mgmt/engine"
	"github.com/purpleidea/mgmt/engine/traits"
)

func init() {
	engine.RegisterResource("nats:kv", func() engine.Res { return &NATSKVRes{} })
}

var (
	natsBucketName = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
	natsKeyName    = regexp.MustCompile(`^[-/_=a-zA-Z0-9]+(\.[-/_=a-zA-Z0-9]+)*$`)
)

// NATSKVRes maintains one string value in an existing JetStream KV bucket.
// The resource name is the key. An empty value is a present, zero-byte entry.
// Removing the resource from the graph leaves the last value in the bucket.
type NATSKVRes struct {
	traits.Base
	traits.Recvable

	// URL selects one NATS endpoint using nats:// or tls://.
	URL string `lang:"url" yaml:"url"`
	// Bucket is a pre-provisioned KV bucket.
	Bucket string `lang:"bucket" yaml:"bucket"`
	// Value is the desired content and can receive a send/recv edge.
	Value string `lang:"value" yaml:"value"`
	// CA is an optional PEM trust bundle. By default TLS uses system roots.
	CA string `lang:"ca" yaml:"ca"`
	// Cert and Key optionally supply a local client identity for mutual TLS.
	Cert string `lang:"cert" yaml:"cert"`
	Key  string `lang:"key" yaml:"key"`
	// TLSHandshakeFirst selects brokers that require TLS before NATS INFO.
	TLSHandshakeFirst bool `lang:"tls_handshake_first" yaml:"tls_handshake_first"`
	// InboxPrefix scopes the client's request/reply subjects when required by ACLs.
	InboxPrefix string `lang:"inbox_prefix" yaml:"inbox_prefix"`

	init     *engine.Init
	connect  func() (*nats.Conn, error)
	conn     *nats.Conn
	changed  chan struct{}
	asyncErr chan error

	restoreSubscriptions bool // owned by Watch
}

// Default retries failed operations with a delay while other vertices continue.
// Once converged the resource waits for NATS events.
func (obj *NATSKVRes) Default() engine.Res {
	res := &NATSKVRes{}
	res.MetaParams().Retry = -1
	res.MetaParams().Delay = 5000
	return res
}

// Validate checks the declared identifiers and transport. Credential files may
// be provisioned locally after the graph starts.
func (obj *NATSKVRes) Validate() error {
	u, err := url.Parse(obj.URL)
	if err != nil || (u.Scheme != "nats" && u.Scheme != "tls") || u.Hostname() == "" || u.User != nil ||
		u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("url must be a nats:// or tls:// server address")
	}
	if !natsBucketName.MatchString(obj.Bucket) || !natsKeyName.MatchString(obj.Name()) {
		return fmt.Errorf("invalid JetStream bucket or key")
	}
	if obj.InboxPrefix != "" && !natsKeyName.MatchString(obj.InboxPrefix) {
		return fmt.Errorf("invalid NATS inbox prefix")
	}
	if (obj.Cert == "") != (obj.Key == "") {
		return fmt.Errorf("cert and key must be supplied together")
	}
	for _, path := range []string{obj.CA, obj.Cert, obj.Key} {
		if path != "" && !filepath.IsAbs(path) {
			return fmt.Errorf("TLS credential paths must be absolute")
		}
	}
	if u.Scheme != "tls" && (obj.CA != "" || obj.Cert != "" || obj.TLSHandshakeFirst) {
		return fmt.Errorf("TLS parameters require a tls:// endpoint")
	}
	return nil
}

// Init prepares a lazy connection. The first Watch or CheckApply opens it,
// keeping network I/O off the graph initialization path.
func (obj *NATSKVRes) Init(init *engine.Init) error {
	obj.init = init
	for field := range obj.Recv() {
		if field != "value" {
			return fmt.Errorf("only value can receive a send/recv edge")
		}
	}
	obj.changed = make(chan struct{}, 1)
	obj.asyncErr = make(chan error, 1)
	obj.restoreSubscriptions = false
	opts := nats.GetDefaultOptions()
	opts.Url = obj.URL
	opts.RetryOnFailedConnect = true
	opts.MaxReconnect = -1
	opts.IgnoreAuthErrorAbort = true
	opts.ReconnectBufSize = -1 // A replacement graph may have a newer value.
	opts.NoEcho = true
	if obj.InboxPrefix != "" {
		opts.InboxPrefix = obj.InboxPrefix
	}
	opts.ReconnectedCB = func(*nats.Conn) { obj.wake() }
	opts.ConnectedCB = opts.ReconnectedCB
	opts.AsyncErrorCB = func(_ *nats.Conn, _ *nats.Subscription, err error) {
		select {
		case obj.asyncErr <- err:
		default:
		}
	}
	if strings.HasPrefix(obj.URL, "tls://") {
		opts.Secure = true
		opts.TLSHandshakeFirst = obj.TLSHandshakeFirst
		opts.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		// Read files on each handshake so enrollment and renewal work without
		// reconstructing the graph or moving private material into MCL.
		if obj.Cert != "" {
			opts.TLSCertCB = func() (tls.Certificate, error) {
				return tls.LoadX509KeyPair(obj.Cert, obj.Key)
			}
		}
		if obj.CA != "" {
			opts.RootCAsCB = func() (*x509.CertPool, error) {
				data, err := os.ReadFile(obj.CA)
				if err != nil {
					return nil, err
				}
				pool := x509.NewCertPool()
				if !pool.AppendCertsFromPEM(data) {
					return nil, fmt.Errorf("no certificates in NATS trust bundle")
				}
				return pool, nil
			}
		}
	}
	obj.connect = sync.OnceValues(func() (*nats.Conn, error) {
		conn, err := opts.Connect()
		obj.conn = conn
		return conn, err
	})
	return nil
}

// Cleanup closes the connection after Watch and CheckApply have stopped.
func (obj *NATSKVRes) Cleanup() error {
	if obj.conn != nil {
		obj.conn.Close()
	}
	return nil
}

func (obj *NATSKVRes) wake() {
	select {
	case obj.changed <- struct{}{}:
	default:
	}
}

// Watch subscribes to changes of this individual key. Every reconnect prompts
// a fresh KV read, recovering changes missed by the live subscription.
func (obj *NATSKVRes) Watch(ctx context.Context) error {
	conn, err := obj.connect()
	if err != nil {
		return err
	}
	if obj.restoreSubscriptions {
		// nats.go shares one reply subscription across requests. If the
		// broker denied it, an ACL reload alone does not recreate it.
		// Rebind on the engine's next Watch attempt, after its retry delay.
		if err := conn.ForceReconnect(); err != nil {
			return err
		}
		obj.restoreSubscriptions = false
	}
	sub, err := conn.Subscribe("$KV."+obj.Bucket+"."+obj.Name(), func(*nats.Msg) { obj.wake() })
	if err != nil {
		return err
	}
	defer sub.Unsubscribe()
	obj.wake()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-obj.asyncErr:
			obj.restoreSubscriptions = errors.Is(err, nats.ErrPermissionViolation)
			return err
		case <-obj.changed:
			if conn.IsConnected() {
				if err := obj.init.Event(ctx); err != nil {
					return err
				}
			}
		}
	}
}

// CheckApply compares the latest stored value and only writes the revision it
// inspected. A concurrent change or an unacknowledged write is re-read on retry.
func (obj *NATSKVRes) CheckApply(ctx context.Context, apply bool) (bool, error) {
	conn, err := obj.connect()
	if err != nil {
		return false, err
	}
	if !conn.IsConnected() {
		return false, nats.ErrDisconnected
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	js, err := jetstream.New(conn)
	if err != nil {
		return false, err
	}
	store, err := js.KeyValue(ctx, obj.Bucket)
	if err != nil {
		return false, err
	}
	key := obj.Name()
	entry, err := store.Get(ctx, key)
	if err != nil && !errors.Is(err, jetstream.ErrKeyNotFound) {
		return false, err
	}
	value := []byte(obj.Value)
	if entry != nil && bytes.Equal(entry.Value(), value) {
		return true, nil
	}
	if !apply {
		return false, nil
	}
	if entry == nil {
		_, err = store.Create(ctx, key, value)
	} else {
		_, err = store.Update(ctx, key, value, entry.Revision())
	}
	return false, err
}

// Cmp compares desired values and connection configuration.
func (obj *NATSKVRes) Cmp(r engine.Res) error {
	res, ok := r.(*NATSKVRes)
	if !ok {
		return fmt.Errorf("not a %s", obj.Kind())
	}
	if obj.URL != res.URL || obj.Bucket != res.Bucket || obj.Value != res.Value ||
		obj.CA != res.CA || obj.Cert != res.Cert || obj.Key != res.Key ||
		obj.TLSHandshakeFirst != res.TLSHandshakeFirst || obj.InboxPrefix != res.InboxPrefix {
		return fmt.Errorf("NATS KV resource configuration differs")
	}
	return nil
}
