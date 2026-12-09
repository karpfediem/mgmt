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

package ssh

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"encoding/pem"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/purpleidea/mgmt/engine"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func TestExplicitSSHIdentityCertificate(t *testing.T) {
	newKey := func() (ed25519.PrivateKey, ssh.Signer) {
		t.Helper()
		_, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		signer, err := ssh.NewSignerFromKey(key)
		if err != nil {
			t.Fatal(err)
		}
		return key, signer
	}
	privateKey, signer := newKey()
	_, authority := newKey()
	block, err := ssh.MarshalPrivateKey(privateKey, "test identity")
	if err != nil {
		t.Fatal(err)
	}
	privateData := pem.EncodeToMemory(block)
	certificate := func(key ssh.PublicKey, certType uint32) []byte {
		t.Helper()
		cert := &ssh.Certificate{
			Key:         key,
			CertType:    certType,
			ValidBefore: ssh.CertTimeInfinity,
		}
		if err := cert.SignCert(rand.Reader, authority); err != nil {
			t.Fatal(err)
		}
		return ssh.MarshalAuthorizedKey(cert)
	}
	userCert := certificate(signer.PublicKey(), ssh.UserCert)
	for _, tt := range []struct {
		name     string
		certData []byte
		dangling bool
		wantKey  []byte
		wantErr  string
	}{
		{name: "valid", certData: userCert, wantKey: userCert},
		{name: "missing", wantKey: ssh.MarshalAuthorizedKey(signer.PublicKey())},
		{name: "mismatched", certData: certificate(authority.PublicKey(), ssh.UserCert), wantErr: "different public key"},
		{name: "malformed", certData: []byte("not a certificate"), wantErr: "parsing SSH certificate"},
		{name: "host certificate", certData: certificate(signer.PublicKey(), ssh.HostCert), wantErr: "not a user certificate"},
		{name: "dangling symlink", dangling: true, wantErr: "SSH certificate file"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			world := &World{init: &engine.WorldInit{Logf: t.Logf}}
			identityPath := filepath.Join(t.TempDir(), "identity")
			if err := os.WriteFile(identityPath, privateData, 0600); err != nil {
				t.Fatal(err)
			}
			certPath := identityPath + "-cert.pub"
			if tt.certData != nil {
				if err := os.WriteFile(certPath, tt.certData, 0600); err != nil {
					t.Fatal(err)
				}
			} else if tt.dangling {
				if err := os.Symlink("missing", certPath); err != nil {
					t.Fatal(err)
				}
			}
			got, err := world.identitySigner(identityPath)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) || !strings.Contains(err.Error(), certPath) {
					t.Fatalf("wanted %q error identifying certificate %q, got %v", tt.wantErr, certPath, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(ssh.MarshalAuthorizedKey(got.PublicKey()), tt.wantKey) {
				t.Fatalf("identity offered the wrong SSH public key type %s", got.PublicKey().Type())
			}
		})
	}
}

func TestSelectedKnownHostsFile(t *testing.T) {
	publicKey := func() ssh.PublicKey {
		t.Helper()
		pub, _, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		key, err := ssh.NewPublicKey(pub)
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	pin, listed := publicKey(), publicKey()
	file := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(file, []byte(knownhosts.Line([]string{"gateway.example"}, listed)+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	world := &World{KnownHostsFile: file, init: &engine.WorldInit{Logf: t.Logf}}
	addr := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 22}
	verify := world.hostKeyCallback(pin)
	if err := verify("gateway.example:22", addr, listed); err != nil {
		t.Fatalf("configured known_hosts key: %v", err)
	}
	world.KnownHostsFile = os.DevNull
	if err := verify("gateway.example:22", addr, listed); err == nil {
		t.Fatal("accepted a different key with an empty known_hosts file")
	}
	if err := verify("gateway.example:22", addr, pin); err != nil {
		t.Fatalf("explicit host key: %v", err)
	}
}

func TestTLSRejectsPlaintextBeforeSSH(t *testing.T) {
	for _, seeds := range [][]string{
		nil,
		{"http://127.0.0.1:2379"},
		{"https://127.0.0.1:2379", "http://127.0.0.1:2380"},
	} {
		world := &World{Seeds: seeds, TLS: &tls.Config{MinVersion: tls.VersionTLS12}}
		// No SSH identity, host, or WorldInit is supplied: TLS endpoint
		// validation must run before any SSH configuration or connection.
		err := world.Connect(context.Background(), nil)
		if err == nil || !strings.Contains(err.Error(), "etcd TLS configuration") {
			t.Fatalf("seeds %v: expected TLS configuration rejection, got %v", seeds, err)
		}
	}
}
