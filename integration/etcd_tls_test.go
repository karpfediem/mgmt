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

//go:build !root

package integration

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.etcd.io/etcd/api/v3/v3rpc/rpctypes"
	"go.etcd.io/etcd/client/pkg/v3/transport"
	clientv3 "go.etcd.io/etcd/client/v3"
	"go.etcd.io/etcd/server/v3/embed"
	"golang.org/x/crypto/ssh"
)

func etcdTestBinary(t *testing.T) string {
	t.Helper()
	binary := os.Getenv("MGMT_TEST_BINARY")
	if binary == "" {
		var err error
		binary, err = BinaryPath()
		if err != nil {
			t.Fatal(err)
		}
	}
	return binary
}

// The fixture provisions its CA, credentials, users and roles before mgmt
// connects. Production mgmt only receives file paths. No sshd, root privileges
// or external PKI tools are needed to run this test.
func TestEtcdClientAuthentication(t *testing.T) {
	binary := etcdTestBinary(t)
	fixture := newEtcdTLSFixture(t, true)
	sshKey := fixture.credential(t, "ssh", nil, true)
	sharedPublisher := fixture.credential(t, "publisher", nil, true)
	sharedFollower := fixture.credential(t, "follower", sharedPublisher.private, true)
	// Both options really select the same pathname for explicit key reuse.
	sharedFollower.key = sharedPublisher.key
	sshURL, sshHostKey := startEtcdSSH(t, fixture.endpoint, sshKey.private, sharedPublisher.private)
	for _, route := range []struct {
		name                string
		sshID               string
		publisher, follower etcdCredential
	}{
		{"direct", "", fixture.publisher, fixture.follower},
		{"ssh-distinct", sshKey.key, fixture.publisher, fixture.follower},
		{"ssh-shared", sharedPublisher.key, sharedPublisher, sharedFollower},
	} {
		t.Run(route.name, func(t *testing.T) {
			common := []string{"--seeds=" + fixture.endpoint}
			if route.sshID != "" {
				common = append(common, "--ssh-url="+sshURL, "--ssh-hostkey="+sshHostKey, "--ssh-id="+route.sshID)
			}
			publisher := append(append([]string{}, common...), route.publisher.args(fixture.caFile)...)
			follower := append(append([]string{}, common...), route.follower.args(fixture.caFile)...)
			testEtcdDeployment(t, binary, fixture, publisher, follower)
		})
	}
	t.Run("ssh-forwarded-server-name", func(t *testing.T) {
		// The forwarded IP is a route to etcd. Only the configured DNS name
		// (and the direct listener IP) is present on the server certificate.
		seed := strings.Replace(fixture.endpoint, "127.0.0.1", "127.0.0.2", 1)
		route := []string{"--seeds=" + seed, "--etcd-server-name=tenant.example.test",
			"--ssh-url=" + sshURL, "--ssh-hostkey=" + sshHostKey, "--ssh-id=" + sshKey.key}
		testEtcdDeployment(t, binary, fixture,
			append(route, fixture.publisher.args(fixture.caFile)...),
			append(route, fixture.follower.args(fixture.caFile)...))
	})
	t.Run("authorization", func(t *testing.T) {
		for _, identity := range []etcdCredential{fixture.publisher, fixture.follower} {
			client := fixture.client(t, identity)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			checks := []struct {
				name string
				call func() error
			}{
				{"user administration", func() error { _, err := client.UserAdd(ctx, "forbidden", "password"); return err }},
				{"role administration", func() error { _, err := client.RoleAdd(ctx, "forbidden"); return err }},
				{"membership administration", func() error { _, err := client.MemberAdd(ctx, []string{"http://127.0.0.1:1"}); return err }},
			}
			for _, check := range checks {
				if err := check.call(); err != rpctypes.ErrPermissionDenied {
					t.Errorf("%s: %s: got %v, want permission denied", identity.name, check.name, err)
				}
			}
		}
		client := fixture.client(t, fixture.follower)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := client.Put(ctx, "/_mgmt/deploy/forbidden", "mutation"); err != rpctypes.ErrPermissionDenied {
			t.Fatalf("follower deployment mutation: got %v, want permission denied", err)
		}
	})
	t.Run("configuration-and-peer-failures", func(t *testing.T) {
		other := newEtcdTestCA(t)
		untrustedClient := other.credential(t, "publisher", nil, false)
		wrongHost := strings.Replace(fixture.endpoint, "127.0.0.1", "localhost", 1)
		for _, route := range []struct {
			name string
			args []string
		}{
			{"direct", nil},
			{"ssh", []string{"--ssh-url=" + sshURL, "--ssh-hostkey=" + sshHostKey, "--ssh-id=" + sshKey.key}},
		} {
			for _, failure := range []struct {
				name, endpoint string
				credentials    []string
				want           string
			}{
				{"missing-key", fixture.endpoint, []string{"--etcd-cert=" + fixture.publisher.cert}, "TLS configuration"},
				{"missing-cert", fixture.endpoint, []string{"--etcd-key=" + fixture.publisher.key}, "TLS configuration"},
				{"changed-etcd-key", fixture.endpoint, []string{"--etcd-cert=" + fixture.publisher.cert, "--etcd-key=" + sshKey.key}, "TLS configuration"},
				{"untrusted-server", fixture.endpoint, fixture.publisher.args(other.caFile), "certificate"},
				{"untrusted-client", fixture.endpoint, untrustedClient.args(fixture.caFile), "certificate"},
				{"wrong-server-identity", wrongHost, fixture.publisher.args(fixture.caFile), "certificate"},
				{"wrong-configured-server-name", fixture.endpoint, append(fixture.publisher.args(fixture.caFile), "--etcd-server-name=other.example.test"), "certificate"},
				{"plaintext-with-only-server-name", strings.Replace(fixture.endpoint, "https:", "http:", 1), []string{"--etcd-server-name=tenant.example.test"}, "TLS configuration"},
				{"plaintext-endpoint", strings.Replace(fixture.endpoint, "https:", "http:", 1), fixture.publisher.args(fixture.caFile), "TLS configuration"},
			} {
				t.Run(route.name+"/"+failure.name, func(t *testing.T) {
					args := []string{"deploy", "--no-git", "--seeds=" + failure.endpoint}
					args = append(args, route.args...)
					args = append(args, failure.credentials...)
					output, err := etcdCommand(t, binary, append(args, "empty")...)
					if err == nil || !strings.Contains(output, failure.want) {
						t.Fatalf("got error %v, want failure containing %q:\n%s", err, failure.want, output)
					}
				})
			}
		}
		// Changing only the SSH credential must fail at SSH authentication.
		rejectedSSH := fixture.credential(t, "rejected-ssh", nil, true)
		args := []string{"deploy", "--no-git", "--seeds=" + fixture.endpoint, "--ssh-url=" + sshURL, "--ssh-hostkey=" + sshHostKey, "--ssh-id=" + rejectedSSH.key}
		args = append(args, fixture.publisher.args(fixture.caFile)...)
		output, err := etcdCommand(t, binary, append(args, "empty")...)
		if err == nil || !strings.Contains(output, "ssh") || !strings.Contains(output, "authenticate") {
			t.Fatalf("changed SSH key should fail SSH authentication: %v\n%s", err, output)
		}
		// A trusted etcd certificate cannot substitute for the SSH host key.
		wrongHostKey, err := ssh.NewPublicKey(rejectedSSH.private.Public())
		if err != nil {
			t.Fatal(err)
		}
		args = []string{"deploy", "--no-git", "--seeds=" + fixture.endpoint, "--ssh-url=" + sshURL,
			"--ssh-hostkey=" + base64.StdEncoding.EncodeToString(wrongHostKey.Marshal()), "--ssh-id=" + sshKey.key}
		args = append(args, fixture.publisher.args(fixture.caFile)...)
		output, err = etcdCommand(t, binary, append(args, "empty")...)
		if err == nil || !strings.Contains(output, "ssh") || !strings.Contains(output, "did not match known key") {
			t.Fatalf("changed SSH host key should fail SSH verification: %v\n%s", err, output)
		}
	})
	t.Run("legacy-plaintext", func(t *testing.T) {
		legacy := newEtcdTLSFixture(t, false)
		sshURL, hostKey := startEtcdSSH(t, legacy.endpoint, sshKey.private)
		for _, route := range []struct {
			name string
			args []string
		}{
			{"direct", nil},
			{"ssh", []string{"--ssh-url=" + sshURL, "--ssh-id=" + sshKey.key, "--ssh-hostkey=" + hostKey}},
		} {
			t.Run(route.name, func(t *testing.T) {
				args := append([]string{"deploy", "--no-git", "--seeds=" + legacy.endpoint}, route.args...)
				output, err := etcdCommand(t, binary, append(args, "empty")...)
				if err != nil {
					t.Fatalf("legacy deployment: %v\n%s", err, output)
				}
			})
		}
	})
}

// Exercise the real append-only deployment store with existing unkeyed
// publications and concurrent clients. Settled retries must be read-only.
func TestEtcdFixedDeploy(t *testing.T) {
	binary := etcdTestBinary(t)
	f := newEtcdTLSFixture(t, true)
	command := func(t *testing.T, wantError string, flags ...string) {
		t.Helper()
		args := append([]string{"deploy", "--seeds=" + f.endpoint}, f.publisher.args(f.caFile)...)
		args = append(args, flags...)
		log, err := etcdCommand(t, binary, append(args, "empty")...)
		if wantError == "" && err != nil {
			t.Fatalf("deploy %v: %v\n%s", flags, err, log)
		}
		if wantError != "" && (err == nil || !strings.Contains(log, wantError)) {
			t.Fatalf("deploy %v: want %q; got %v\n%s", flags, wantError, err, log)
		}
	}
	for _, invalid := range [][]string{
		{"--no-git", "--deploy-id=1"}, {"--no-git", "--deploy-hash=one"},
		{"--no-git", "--deploy-id=0", "--deploy-hash=one"},
		{"--deploy-id=1", "--deploy-hash=one"},
		{"--no-git", "--force", "--deploy-id=1", "--deploy-hash=one"},
	} {
		command(t, "fixed deployment requires", invalid...)
	}
	command(t, "", "--no-git")
	command(t, "already occupied", "--no-git", "--deploy-id=1", "--deploy-hash=first")
	command(t, "must be created sequentially", "--no-git", "--deploy-id=3", "--deploy-hash=third")
	second := []string{"--no-git", "--deploy-id=2", "--deploy-hash=second"}
	t.Run("concurrent", func(t *testing.T) {
		for i := 0; i < 2; i++ {
			t.Run(strconv.Itoa(i), func(t *testing.T) {
				t.Parallel()
				command(t, "", second...)
			})
		}
	})
	command(t, "", "--no-git", "--deploy-id=3", "--deploy-hash=third")
	history := func() int64 {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		resp, err := f.admin.Get(ctx, "/_mgmt/deploy/", clientv3.WithPrefix())
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.Kvs) != 5 { // three payloads and two caller-supplied hashes
			t.Fatalf("unexpected deployment history: %v", resp.Kvs)
		}
		return resp.Header.Revision
	}
	before := history()
	command(t, "", second...) // A delayed retry after id 3 is already active.
	command(t, "already occupied", "--no-git", "--deploy-id=2", "--deploy-hash=different")
	if got := history(); got != before {
		t.Fatalf("retry changed etcd revision from %d to %d", before, got)
	}
}

// Publish real graph files, follow deployment and runtime World changes, then
// exercise runtime writes with the same connection configuration and roles.
func testEtcdDeployment(t *testing.T, binary string, fixture *etcdTLSFixture, publisher, follower []string) {
	t.Helper()
	root := t.TempDir()
	output := filepath.Join(root, "result")
	graph := filepath.Join(root, "graph")
	if err := os.MkdirAll(filepath.Join(graph, "files"), 0700); err != nil {
		t.Fatal(err)
	}
	writeEtcdTestFile(t, filepath.Join(graph, "metadata.yaml"), []byte("main: main.mcl\n"))
	writeEtcdTestFile(t, filepath.Join(graph, "main.mcl"), []byte(fmt.Sprintf(`import "deploy"
import "world"
$value = world.getval("auth-test")
file %q {
    state => $const.res.file.state.exists,
    content => deploy.readfile("/files/message") + $value->value,
}
`, output)))
	put := func(key, value string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := fixture.admin.Put(ctx, key, value); err != nil {
			t.Fatal(err)
		}
	}
	publish := func(path string) {
		t.Helper()
		args := append([]string{"deploy", "--no-git"}, publisher...)
		args = append(args, "lang", path)
		log, err := etcdCommand(t, binary, args...)
		if err != nil {
			t.Fatalf("publish: %v\n%s", err, log)
		}
	}
	put("/_mgmt/strings/auth-test", "one")
	writeEtcdTestFile(t, filepath.Join(graph, "files/message"), []byte("first:"))
	publish(graph + "/")
	// The follower must load shipped files, even when the source path is gone.
	if err := os.Rename(graph, graph+".unavailable"); err != nil {
		t.Fatal(err)
	}
	process := startEtcdFollower(t, binary, follower)
	waitEtcdCondition(t, process, func() bool { data, _ := os.ReadFile(output); return string(data) == "first:one" })
	put("/_mgmt/strings/auth-test", "two")
	waitEtcdCondition(t, process, func() bool { data, _ := os.ReadFile(output); return string(data) == "first:two" })
	if err := os.Rename(graph+".unavailable", graph); err != nil {
		t.Fatal(err)
	}
	writeEtcdTestFile(t, filepath.Join(graph, "files/message"), []byte("second:"))
	publish(graph + "/")
	if err := os.Rename(graph, graph+".unavailable"); err != nil {
		t.Fatal(err)
	}
	waitEtcdCondition(t, process, func() bool { data, _ := os.ReadFile(output); return string(data) == "second:two" })
	args := append([]string{"deploy", "--no-git"}, follower...)
	log, err := etcdCommand(t, binary, append(args, "empty")...)
	if err == nil || !strings.Contains(log, "permission denied") {
		t.Fatalf("read-only publication: %v\n%s", err, log)
	}
	writeGraph := filepath.Join(root, "write.mcl")
	writeEtcdTestFile(t, writeGraph, []byte(`kv "auth-write" {
    key => "auth-write",
    value => "publisher-write",
}
`))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	if _, err := fixture.admin.Delete(ctx, "/_mgmt/strings/auth-write"); err != nil {
		cancel()
		t.Fatal(err)
	}
	cancel()
	logOffset := len(process.output())
	publish(writeGraph)
	waitEtcdCondition(t, process, func() bool {
		for _, line := range strings.Split(process.output()[logOffset:], "\n") {
			if strings.Contains(line, "kv[auth-write]") && strings.Contains(line, "permission denied") {
				return true
			}
		}
		return false
	})
	ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
	response, err := fixture.admin.Get(ctx, "/_mgmt/strings/auth-write")
	cancel()
	if err != nil || len(response.Kvs) != 0 {
		t.Fatalf("read-only runtime write changed data: %v, %v", response, err)
	}
	process.stop()
	writer := startEtcdFollower(t, binary, publisher)
	waitEtcdCondition(t, writer, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		response, err := fixture.admin.Get(ctx, "/_mgmt/strings/auth-write")
		return err == nil && len(response.Kvs) == 1 && string(response.Kvs[0].Value) == "publisher-write"
	})
	writer.stop()
	// Neither credential paths nor private keys belong in published data.
	ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	response, err = fixture.admin.Get(ctx, "\x00", clientv3.WithFromKey())
	if err != nil {
		t.Fatal(err)
	}
	payloads := 0
	for _, kv := range response.Kvs {
		value := kv.Value
		if strings.HasPrefix(string(kv.Key), "/_mgmt/deploy/") && strings.HasSuffix(string(kv.Key), "/payload") {
			value, err = base64.StdEncoding.DecodeString(string(value))
			if err != nil {
				t.Fatalf("decode deployment at %q: %v", kv.Key, err)
			}
			payloads++
		}
		if bytes.Contains(value, []byte(fixture.dir)) || bytes.Contains(value, []byte("PRIVATE KEY")) {
			t.Fatalf("credential material found in store key %q", kv.Key)
		}
	}
	if payloads == 0 {
		t.Fatal("no deployment payloads found to inspect")
	}
}

type etcdCredential struct {
	name, key, cert string
	private         ed25519.PrivateKey
}

func (obj etcdCredential) args(ca string) []string {
	return []string{"--etcd-key=" + obj.key, "--etcd-cert=" + obj.cert, "--etcd-ca=" + ca}
}

type etcdTLSFixture struct {
	dir, endpoint, caFile string
	ca                    *x509.Certificate
	caKey                 ed25519.PrivateKey
	publisher, follower   etcdCredential
	admin                 *clientv3.Client
}

func newEtcdTestCA(t *testing.T) *etcdTLSFixture {
	t.Helper()
	f := &etcdTLSFixture{dir: t.TempDir()}
	var err error
	_, f.caKey, err = ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f.ca = &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, f.ca, f.ca, f.caKey.Public(), f.caKey)
	if err != nil {
		t.Fatal(err)
	}
	f.caFile = filepath.Join(f.dir, "ca.pem")
	writeEtcdTestFile(t, f.caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	return f
}

func (obj *etcdTLSFixture) credential(t *testing.T, name string, private ed25519.PrivateKey, openSSH bool) etcdCredential {
	t.Helper()
	if private == nil {
		var err error
		_, private, err = ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
	}
	dir, err := os.MkdirTemp(obj.dir, name+"-")
	if err != nil {
		t.Fatal(err)
	}
	c := etcdCredential{name: name, key: filepath.Join(dir, "key"), cert: filepath.Join(dir, "cert.pem"), private: private}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	if name == "server" {
		leaf.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		leaf.IPAddresses = []net.IP{net.ParseIP("127.0.0.1")}
		leaf.DNSNames = []string{"tenant.example.test"}
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, obj.ca, private.Public(), obj.caKey)
	if err != nil {
		t.Fatal(err)
	}
	writeEtcdTestFile(t, c.cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	var block *pem.Block
	if openSSH {
		block, err = ssh.MarshalPrivateKey(private, "integration fixture")
	} else {
		var der []byte
		der, err = x509.MarshalPKCS8PrivateKey(private)
		block = &pem.Block{Type: "PRIVATE KEY", Bytes: der}
	}
	if err != nil {
		t.Fatal(err)
	}
	writeEtcdTestFile(t, c.key, pem.EncodeToMemory(block))
	return c
}

func newEtcdTLSFixture(t *testing.T, secure bool) *etcdTLSFixture {
	t.Helper()
	f := newEtcdTestCA(t)
	cfg := embed.NewConfig()
	cfg.Dir = filepath.Join(f.dir, "data")
	cfg.Logger, cfg.LogLevel, cfg.LogOutputs = "zap", "error", []string{"stderr"}
	cfg.ListenPeerUrls = []url.URL{etcdTestURL(t, "http")}
	cfg.AdvertisePeerUrls = cfg.ListenPeerUrls
	scheme := "http"
	if secure {
		scheme = "https"
		server := f.credential(t, "server", nil, false)
		cfg.ClientTLSInfo = transport.TLSInfo{CertFile: server.cert, KeyFile: server.key, TrustedCAFile: f.caFile, ClientCertAuth: true}
	}
	cfg.ListenClientUrls = []url.URL{etcdTestURL(t, scheme)}
	cfg.AdvertiseClientUrls = cfg.ListenClientUrls
	cfg.InitialCluster = cfg.InitialClusterFromName(cfg.Name)
	server, err := embed.StartEtcd(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Close)
	select {
	case <-server.Server.ReadyNotify():
	case <-time.After(15 * time.Second):
		t.Fatal("etcd did not become ready")
	}
	f.endpoint = cfg.ListenClientUrls[0].String()
	if !secure {
		return f
	}
	f.publisher = f.credential(t, "publisher", nil, false)
	f.follower = f.credential(t, "follower", nil, false)
	f.admin = f.client(t, f.credential(t, "root", nil, false))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, user := range []string{"root", "publisher", "follower"} {
		if _, err := f.admin.UserAddWithOptions(ctx, user, "", &clientv3.UserAddOptions{NoPassword: true}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.admin.RoleAdd(ctx, user); err != nil {
			t.Fatal(err)
		}
		if user != "root" {
			permission := clientv3.PermissionType(clientv3.PermReadWrite)
			if user == "follower" {
				permission = clientv3.PermissionType(clientv3.PermRead)
			}
			if _, err := f.admin.RoleGrantPermission(ctx, user, "\x00", "\x00", permission); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := f.admin.UserGrantRole(ctx, user, user); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.admin.AuthEnable(ctx); err != nil {
		t.Fatal(err)
	}
	return f
}

func (obj *etcdTLSFixture) client(t *testing.T, identity etcdCredential) *clientv3.Client {
	t.Helper()
	// Fixture administration is configured independently of mgmt's loader.
	certificate, err := tls.LoadX509KeyPair(identity.cert, identity.key)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := os.ReadFile(obj.caFile)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		t.Fatal("invalid fixture CA")
	}
	client, err := clientv3.New(clientv3.Config{
		Endpoints: []string{obj.endpoint}, DialTimeout: 5 * time.Second,
		TLS: &tls.Config{RootCAs: roots, Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Errorf("etcd client cleanup: %v", err)
		}
	})
	return client
}

func etcdTestURL(t *testing.T, scheme string) url.URL {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return url.URL{Scheme: scheme, Host: addr}
}

func writeEtcdTestFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func etcdCommand(t *testing.T, binary string, args ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	// #nosec G702 -- The test caller selects the mgmt binary and its arguments.
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env = etcdTestEnvironment()
	output, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("command timed out: %v\n%s", args, output)
	}
	return string(output), err
}

func etcdTestEnvironment() []string {
	var env []string
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "MGMT_") {
			env = append(env, entry)
		}
	}
	return env
}

type etcdProcess struct {
	cmd  *exec.Cmd
	log  *os.File
	done chan error
	once sync.Once
}

func startEtcdFollower(t *testing.T, binary string, credentials []string) *etcdProcess {
	t.Helper()
	root := t.TempDir()
	args := []string{"run", "--hostname=auth-test", "--no-pgp", "--prefix=" + filepath.Join(root, "prefix")}
	args = append(args, credentials...)
	args = append(args, "empty")
	// #nosec G702 -- The test caller selects the mgmt binary and its arguments.
	p := &etcdProcess{cmd: exec.Command(binary, args...), done: make(chan error, 1)}
	var err error
	p.log, err = os.Create(filepath.Join(root, "mgmt.log"))
	if err != nil {
		t.Fatal(err)
	}
	p.cmd.Stdout, p.cmd.Stderr, p.cmd.Env = p.log, p.log, etcdTestEnvironment()
	if err := p.cmd.Start(); err != nil {
		_ = p.log.Close()
		t.Fatal(err)
	}
	go func() { p.done <- p.cmd.Wait() }()
	t.Cleanup(p.stop)
	return p
}

func (obj *etcdProcess) output() string {
	// #nosec G703 -- This log was created under t.TempDir by startEtcdFollower.
	data, _ := os.ReadFile(obj.log.Name())
	return string(data)
}

func (obj *etcdProcess) stop() {
	obj.once.Do(func() {
		// The process may already have exited when cleanup runs.
		_ = obj.cmd.Process.Signal(os.Interrupt)
		select {
		case <-obj.done:
		case <-time.After(3 * time.Second):
			_ = obj.cmd.Process.Kill()
			<-obj.done
		}
		_ = obj.log.Close()
	})
}

func waitEtcdCondition(t *testing.T, p *etcdProcess, condition func() bool) {
	t.Helper()
	deadline := time.NewTimer(15 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		if condition() {
			return
		}
		select {
		case err := <-p.done:
			p.done <- err // leave it available for cleanup
			t.Fatalf("mgmt exited before expected condition: %v\n%s", err, p.output())
		case <-deadline.C:
			t.Fatalf("condition was not reached\n%s", p.output())
		case <-tick.C:
		}
	}
}

// The SSH fixture accepts public-key authentication and direct-tcpip only. The
// permitted destination is etcd, including the alternate hostname for testing
// TLS identity verification. SSH host trust uses a separate generated key.
func startEtcdSSH(t *testing.T, endpoint string, keys ...ed25519.PrivateKey) (string, string) {
	t.Helper()
	_, hostPrivate, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	host, err := ssh.NewSignerFromKey(hostPrivate)
	if err != nil {
		t.Fatal(err)
	}
	allowed := make(map[string]bool)
	for _, key := range keys {
		public, err := ssh.NewPublicKey(key.Public())
		if err != nil {
			t.Fatal(err)
		}
		allowed[string(public.Marshal())] = true
	}
	config := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
		if !allowed[string(key.Marshal())] {
			return nil, fmt.Errorf("rejected SSH authentication")
		}
		return nil, nil
	}}
	config.AddHostKey(host)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	endpointURL, err := url.Parse(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	var mutex sync.Mutex
	stopping := false
	connections := make(map[net.Conn]bool)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			mutex.Lock()
			if stopping {
				mutex.Unlock()
				_ = conn.Close()
				return
			}
			connections[conn] = true
			mutex.Unlock()
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer conn.Close()
				defer func() { mutex.Lock(); delete(connections, conn); mutex.Unlock() }()
				_, channels, requests, err := ssh.NewServerConn(conn, config)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(requests)
				for channel := range channels {
					var dest struct {
						Host       string
						Port       uint32
						OriginHost string
						OriginPort uint32
					}
					if channel.ChannelType() != "direct-tcpip" || ssh.Unmarshal(channel.ExtraData(), &dest) != nil ||
						(dest.Host != "127.0.0.1" && dest.Host != "127.0.0.2" && dest.Host != "localhost") || strconv.Itoa(int(dest.Port)) != endpointURL.Port() {
						_ = channel.Reject(ssh.Prohibited, "destination is not permitted")
						continue
					}
					target, err := net.DialTimeout("tcp", endpointURL.Host, time.Second)
					if err != nil {
						_ = channel.Reject(ssh.ConnectionFailed, "etcd unavailable")
						continue
					}
					stream, requests, err := channel.Accept()
					if err != nil {
						_ = target.Close()
						continue
					}
					go ssh.DiscardRequests(requests)
					wg.Add(2)
					go func() {
						defer wg.Done()
						defer target.Close()
						defer stream.Close()
						_, _ = io.Copy(target, stream)
					}()
					go func() {
						defer wg.Done()
						defer target.Close()
						defer stream.Close()
						_, _ = io.Copy(stream, target)
					}()
				}
			}()
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		mutex.Lock()
		stopping = true
		for conn := range connections {
			_ = conn.Close()
		}
		mutex.Unlock()
		wg.Wait()
	})
	_, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return "ssh://tenant@localhost:" + port, base64.StdEncoding.EncodeToString(host.PublicKey().Marshal())
}
