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
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/purpleidea/mgmt/engine"
)

func TestNATSKVValidate(t *testing.T) {
	newResource := func() *NATSKVRes {
		obj := &NATSKVRes{URL: "tls://broker:4222", Bucket: "OBS"}
		obj.SetName("host.work.profile")
		return obj
	}
	if err := newResource().Validate(); err != nil {
		t.Fatal(err)
	}
	for name, modify := range map[string]func(*NATSKVRes){
		"wildcard":              func(res *NATSKVRes) { res.SetName("other.>") },
		"empty token":           func(res *NATSKVRes) { res.SetName("device..output") },
		"invalid bucket":        func(res *NATSKVRes) { res.Bucket = "other.bucket" },
		"credentials in URL":    func(res *NATSKVRes) { res.URL = "tls://u:p@localhost" },
		"unpaired cert":         func(res *NATSKVRes) { res.Cert = "/public.pem" },
		"plaintext credentials": func(res *NATSKVRes) { res.URL = "nats://localhost"; res.CA = "/ca" },
		"inbox wildcard":        func(res *NATSKVRes) { res.InboxPrefix = "_INBOX.>" },
	} {
		t.Run(name, func(t *testing.T) {
			obj := newResource()
			modify(obj)
			if err := obj.Validate(); err == nil {
				t.Fatal("accepted invalid configuration")
			}
		})
	}
}

// Start offline, authorize the running resource by reloading broker ACLs,
// and reconcile external drift. Every read and write uses a real KV bucket.
func TestNATSKVReconcile(t *testing.T) {
	server, err := exec.LookPath("nats-server")
	if err != nil {
		t.Skip("requires nats-server")
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().(*net.TCPAddr)
	listener.Close()

	url := "nats://" + addr.String()
	obj := &NATSKVRes{URL: url, Bucket: "OBS", Value: "v1", InboxPrefix: "_INBOX.tenant.host"}
	obj.SetName("host.profile")
	events := make(chan struct{}, 10)
	if err := obj.Init(&engine.Init{Event: func(context.Context) error { events <- struct{}{}; return nil }}); err != nil {
		t.Fatal(err)
	}
	watchCtx, stopWatch := context.WithCancel(t.Context())
	var watchDone chan error
	startWatch := func() {
		done := make(chan error, 1)
		watchDone = done
		go func() { done <- obj.Watch(watchCtx) }()
	}
	startWatch()
	t.Cleanup(func() {
		stopWatch()
		if watchDone != nil {
			if err := <-watchDone; err != nil {
				t.Error(err)
			}
		}
		obj.Cleanup()
	})
	if ok, err := obj.CheckApply(t.Context(), true); ok || !errors.Is(err, nats.ErrDisconnected) {
		t.Fatalf("check with broker offline = %v, %v", ok, err)
	}

	dir := t.TempDir()
	config := filepath.Join(dir, "server.conf")
	// The initial account may observe the key and request KV information,
	// but the broker denies the private inbox needed to receive the answer.
	writeConfig := func(inboxGranted bool) {
		t.Helper()
		subscribe := `"$KV.OBS.host.profile"`
		if inboxGranted {
			subscribe += `, "_INBOX.tenant.host.>"`
		}
		body := fmt.Sprintf(`host: "127.0.0.1"
port: %d
jetstream: {store_dir: %q}
no_auth_user: device
authorization: {users: [
  {user: admin, password: secret}
  {user: device, permissions: {
    publish: ["$JS.API.STREAM.INFO.KV_OBS", "$JS.API.DIRECT.GET.KV_OBS.$KV.OBS.host.profile", "$KV.OBS.host.profile"]
    subscribe: [%s]
  }}
]}
`, addr.Port, filepath.Join(dir, "data"), subscribe)
		if err := os.WriteFile(config, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeConfig(false)
	cmd := exec.CommandContext(t.Context(), server, "-c", config)
	cmd.Stderr = t.Output()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	awaitEvent := func() {
		t.Helper()
		select {
		case <-events:
		case <-time.After(12 * time.Second):
			t.Fatal("watch did not wake the engine")
		}
	}
	awaitEvent()
	admin, err := nats.Connect(url, nats.UserInfo("admin", "secret"))
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	js, err := jetstream.New(admin)
	if err != nil {
		t.Fatal(err)
	}
	store, err := js.CreateKeyValue(t.Context(), jetstream.KeyValueConfig{Bucket: "OBS"})
	if err != nil {
		t.Fatal(err)
	}
	// This request installs the client library's reply multiplexer while
	// that exact inbox is denied. A successful operation after the grant
	// must be possible with the same resource and its existing client.
	denied, cancel := context.WithTimeout(t.Context(), time.Second)
	_, err = obj.CheckApply(denied, false)
	cancel()
	if err == nil {
		t.Fatal("received a reply on the denied inbox")
	}
	select {
	case err := <-watchDone:
		watchDone = nil
		if !errors.Is(err, nats.ErrPermissionViolation) {
			t.Fatalf("watch failed unexpectedly: %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("permission denial did not reach Watch")
	}
	writeConfig(true)
	if err := cmd.Process.Signal(syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	// A fresh client requesting the same subject proves the new ACL is
	// active before the engine's Watch retry starts.
	fresh, err := nats.Connect(url, nats.CustomInboxPrefix(obj.InboxPrefix), nats.UseOldRequestStyle())
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	grantCtx, grantCancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer grantCancel()
	for {
		if _, err := fresh.Request("$JS.API.STREAM.INFO.KV_OBS", nil, 250*time.Millisecond); err == nil {
			break
		}
		if grantCtx.Err() != nil {
			t.Fatal("broker did not grant the new reply subscription")
		}
	}
	startWatch()
	recovered, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	for {
		_, err := obj.CheckApply(recovered, false)
		if err == nil {
			break
		}
		select {
		case <-recovered.Done():
			t.Fatalf("original resource could not read after permission grant: %v", err)
		case <-time.After(100 * time.Millisecond):
		}
	}
	check := func(apply, want bool) {
		t.Helper()
		if ok, err := obj.CheckApply(t.Context(), apply); err != nil || ok != want {
			t.Fatalf("check apply=%v = %v, %v", apply, ok, err)
		}
	}
	check(false, false)
	if _, err := store.Get(t.Context(), obj.Name()); !errors.Is(err, jetstream.ErrKeyNotFound) {
		t.Fatalf("unexpected key after noop: %v", err)
	}
	check(true, false)
	check(true, true)
	first, err := store.Get(t.Context(), obj.Name())
	if err != nil || first.Revision() != 1 || string(first.Value()) != "v1" {
		t.Fatalf("initial entry = %v, %v", first, err)
	}
	// Drain any remaining initial connection event before testing remote drift.
	for len(events) > 0 {
		<-events
	}
	if _, err := store.PutString(t.Context(), obj.Name(), "different"); err != nil {
		t.Fatal(err)
	}
	awaitEvent()
	check(true, false)
	check(true, true)
	entry, err := store.Get(t.Context(), obj.Name())
	if err != nil || entry.Revision() != 3 || string(entry.Value()) != "v1" {
		t.Fatalf("repaired entry = %v, %v", entry, err)
	}
}
