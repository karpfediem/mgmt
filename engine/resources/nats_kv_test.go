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
	"os/exec"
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

// Run the watch before the broker starts, retry an unchanged value, and change
// the key externally. Every write and check goes through a real JetStream store.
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
	obj := &NATSKVRes{URL: url, Bucket: "OBS", Value: "v1"}
	obj.SetName("host.profile")
	events := make(chan struct{}, 10)
	if err := obj.Init(&engine.Init{Event: func(context.Context) error { events <- struct{}{}; return nil }}); err != nil {
		t.Fatal(err)
	}
	watchCtx, stopWatch := context.WithCancel(t.Context())
	watchDone := make(chan error, 1)
	go func() { watchDone <- obj.Watch(watchCtx) }()
	t.Cleanup(func() {
		stopWatch()
		if err := <-watchDone; err != nil {
			t.Error(err)
		}
		obj.Cleanup()
	})
	if ok, err := obj.CheckApply(t.Context(), true); ok || !errors.Is(err, nats.ErrDisconnected) {
		t.Fatalf("check with broker offline = %v, %v", ok, err)
	}

	cmd := exec.CommandContext(t.Context(), server, "-a", addr.IP.String(), "-p", fmt.Sprint(addr.Port), "-js", "-sd", t.TempDir())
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
	admin, err := nats.Connect(url)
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
