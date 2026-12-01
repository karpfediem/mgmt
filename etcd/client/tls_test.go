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

package client

import (
	"bytes"
	"crypto"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func testKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func testCertificate(t *testing.T, key crypto.Signer) []byte {
	t.Helper()
	cert := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "test-client"},
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func testFile(t *testing.T, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func testPKCS8(t *testing.T, key interface{}) []byte {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
}

func TestNewTLSConfigKeyFormats(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ecKey := testKey(t)
	_, edKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecDER, err := x509.MarshalECPrivateKey(ecKey)
	if err != nil {
		t.Fatal(err)
	}
	type keyCase struct {
		name string
		key  crypto.Signer
		data []byte
	}
	tests := []keyCase{
		{"PKCS1_RSA", rsaKey, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(rsaKey)})},
		{"SEC1_ECDSA", ecKey, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: ecDER})},
		{"PKCS8_RSA", rsaKey, testPKCS8(t, rsaKey)},
		{"PKCS8_ECDSA", ecKey, testPKCS8(t, ecKey)},
		{"PKCS8_Ed25519", edKey, testPKCS8(t, edKey)},
	}
	for name, key := range map[string]crypto.Signer{"RSA": rsaKey, "ECDSA": ecKey, "Ed25519": edKey} {
		block, err := ssh.MarshalPrivateKey(key, "test key")
		if err != nil {
			t.Fatal(err)
		}
		tests = append(tests, keyCase{"OpenSSH_" + name, key, pem.EncodeToMemory(block)})
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			keyFile := testFile(t, "client.key", test.data)
			certFile := testFile(t, "client.crt", testCertificate(t, test.key))
			config, err := NewTLSConfig([]string{"https://etcd.example:2379"}, keyFile, certFile, "")
			if err != nil {
				t.Fatal(err)
			}
			if config.MinVersion != tls.VersionTLS12 || config.InsecureSkipVerify || config.ServerName != "" {
				t.Fatal("unexpected server verification configuration")
			}
			if config.RootCAs != nil {
				t.Fatal("omitted CA must use system trust")
			}
			cert := config.Certificates[0]
			loadedKey := cert.PrivateKey.(crypto.Signer)
			want, err := x509.MarshalPKIXPublicKey(test.key.Public())
			if err != nil {
				t.Fatal(err)
			}
			got, err := x509.MarshalPKIXPublicKey(loadedKey.Public())
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) || !bytes.Equal(cert.Leaf.RawSubjectPublicKeyInfo, want) {
				t.Fatal("loaded key and certificate must match the selected identity")
			}
		})
	}
}

func TestNewTLSConfigValidation(t *testing.T) {
	key := testKey(t)
	keyPEM := testPKCS8(t, key)
	certPEM := testCertificate(t, key)
	keyFile := testFile(t, "client.key", keyPEM)
	certFile := testFile(t, "client.crt", certPEM)
	missingFile := filepath.Join(t.TempDir(), "missing")
	xKey, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	encrypted, err := ssh.MarshalPrivateKeyWithPassphrase(key, "test", []byte("secret"))
	if err != nil {
		t.Fatal(err)
	}
	badEdKey := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	badEdKey[len(badEdKey)-1] ^= 1
	badEdBlock, err := ssh.MarshalPrivateKey(badEdKey, "test")
	if err != nil {
		t.Fatal(err)
	}
	validEndpoint := []string{"https://etcd.example:2379"}
	tests := []struct {
		name      string
		endpoints []string
		key       string
		cert      string
		ca        string
		want      string
	}{
		{"missing_key", validEndpoint, "", certFile, "", "supplied together"},
		{"missing_cert", validEndpoint, keyFile, "", "", "supplied together"},
		{"no_endpoints", nil, keyFile, certFile, "", "HTTPS etcd endpoint"},
		{"plaintext", []string{"http://etcd.example:2379"}, keyFile, certFile, "", "HTTPS etcd endpoints"},
		{"mixed_endpoints", []string{"https://etcd.example:2379", "http://other:2379"}, keyFile, certFile, "", "HTTPS etcd endpoints"},
		{"missing_scheme", []string{"etcd.example:2379"}, keyFile, certFile, "", "HTTPS etcd endpoints"},
		{"missing_host", []string{"https:///"}, keyFile, certFile, "", "HTTPS etcd endpoints"},
		{"URL_credentials", []string{"https://user:secret@etcd.example:2379"}, keyFile, certFile, "", "without URL credentials"},
		{"unreadable_key", validEndpoint, missingFile, certFile, "", "client private key"},
		{"unreadable_cert", validEndpoint, keyFile, missingFile, "", "client certificate"},
		{"unreadable_CA", validEndpoint, keyFile, certFile, missingFile, "CA bundle"},
		{"mismatched_pair", validEndpoint, keyFile, testFile(t, "other.crt", testCertificate(t, testKey(t))), "", "does not match"},
		{"key_garbage", validEndpoint, testFile(t, "bad.key", []byte("SECRET MATERIAL")), certFile, "", "PEM private key"},
		{"malformed_PKCS8", validEndpoint, testFile(t, "bad.key", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte{1}})), certFile, "", "malformed or unsupported private key"},
		{"key_prefix", validEndpoint, testFile(t, "bad.key", append([]byte("garbage\n"), keyPEM...)), certFile, "", "PEM private key"},
		{"key_suffix", validEndpoint, testFile(t, "bad.key", append(bytes.Clone(keyPEM), []byte("garbage\n")...)), certFile, "", "PEM private key"},
		{"multiple_keys", validEndpoint, testFile(t, "bad.key", append(bytes.Clone(keyPEM), keyPEM...)), certFile, "", "PEM private key"},
		{"malformed_key_before_valid", validEndpoint, testFile(t, "bad.key", append([]byte("-----BEGIN PRIVATE KEY-----\ninvalid\n-----END PRIVATE KEY-----\n"), keyPEM...)), certFile, "", "PEM private key"},
		{"unsupported_key_type", validEndpoint, testFile(t, "unsupported.key", testPKCS8(t, xKey)), certFile, "", "unsupported private key type"},
		{"unsupported_key_format", validEndpoint, testFile(t, "unsupported.key", pem.EncodeToMemory(&pem.Block{Type: "DSA PRIVATE KEY", Bytes: []byte{1}})), certFile, "", "unsupported private key format"},
		{"encrypted_OpenSSH", validEndpoint, testFile(t, "encrypted.key", pem.EncodeToMemory(encrypted)), certFile, "", "encrypted private keys are not supported"},
		{"encrypted_PKCS8", validEndpoint, testFile(t, "encrypted.key", pem.EncodeToMemory(&pem.Block{Type: "ENCRYPTED PRIVATE KEY", Bytes: []byte{1}})), certFile, "", "encrypted private keys are not supported"},
		{"inconsistent_OpenSSH_Ed25519", validEndpoint, testFile(t, "bad-ed.key", pem.EncodeToMemory(badEdBlock)), certFile, "", "inconsistent public key"},
		{"malformed_cert", validEndpoint, keyFile, testFile(t, "bad.crt", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte{1}})), "", "malformed certificate"},
		{"empty_cert", validEndpoint, keyFile, testFile(t, "empty.crt", nil), "", "no certificates found"},
		{"cert_suffix", validEndpoint, keyFile, testFile(t, "bad.crt", append(bytes.Clone(certPEM), []byte("garbage")...)), "", "PEM certificates only"},
		{"cert_wrong_block", validEndpoint, keyFile, keyFile, "", "PEM certificates only"},
		{"malformed_CA", validEndpoint, keyFile, certFile, testFile(t, "bad.ca", append(bytes.Clone(certPEM), []byte("garbage")...)), "CA bundle"},
		{"CA_plaintext", []string{"http://etcd.example:2379"}, "", "", certFile, "HTTPS etcd endpoints"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			config, err := NewTLSConfig(test.endpoints, test.key, test.cert, test.ca)
			if err == nil || config != nil {
				t.Fatal("invalid configuration must fail without a usable TLS configuration")
			}
			if !strings.HasPrefix(err.Error(), "etcd TLS configuration: ") || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("expected layer and %q in error, got: %v", test.want, err)
			}
			if strings.Contains(err.Error(), "SECRET MATERIAL") || strings.Contains(err.Error(), "user:secret") {
				t.Fatal("error exposed credential material")
			}
		})
	}
}

func TestNewTLSConfigDefaultsAndSnapshot(t *testing.T) {
	for _, endpoints := range [][]string{nil, {"http://localhost:2379"}, {"https://etcd.example:2379"}} {
		if config, err := NewTLSConfig(endpoints, "", "", ""); config != nil || err != nil {
			t.Fatalf("absent options must preserve existing behavior: %v", err)
		}
	}
	configuredName, err := NewTLSConfigForServer([]string{"https://127.0.0.2:2379"}, "", "", "", "tenant.example.test")
	if err != nil {
		t.Fatal(err)
	}
	if configuredName == nil || configuredName.ServerName != "tenant.example.test" || configuredName.RootCAs != nil || configuredName.InsecureSkipVerify {
		t.Fatal("a server name alone must enable normal TLS verification using system trust")
	}
	key := testKey(t)
	keyFile := testFile(t, "client.key", testPKCS8(t, key))
	certPEM := testCertificate(t, key)
	certFile := testFile(t, "client.crt", append(bytes.Clone(certPEM), certPEM...))
	caFile := testFile(t, "ca.crt", certPEM)
	endpoints := []string{"https://one.example:2379", "https://two.example:2379"}
	caOnly, err := NewTLSConfig(endpoints, "", "", caFile)
	if err != nil {
		t.Fatal(err)
	}
	if caOnly.RootCAs == nil || len(caOnly.Certificates) != 0 {
		t.Fatal("a CA-only configuration must enable server trust without a client identity")
	}
	config, err := NewTLSConfig(endpoints, keyFile, certFile, caFile)
	if err != nil {
		t.Fatal(err)
	}
	if len(config.Certificates[0].Certificate) != 2 {
		t.Fatal("certificate intermediates must be retained")
	}
	for _, path := range []string{keyFile, certFile, caFile} {
		if err := os.WriteFile(path, []byte("replaced"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if config.GetClientCertificate != nil || config.GetCertificate != nil || config.VerifyPeerCertificate != nil || config.VerifyConnection != nil {
		t.Fatal("configuration must retain loaded files and use normal TLS verification")
	}
	if len(config.Certificates[0].Certificate) != 2 || !config.RootCAs.Equal(caOnly.RootCAs) {
		t.Fatal("replacing files must not change the loaded configuration")
	}
	if _, err := NewTLSConfig(endpoints, keyFile, certFile, caFile); err == nil {
		t.Fatal("reconstructing configuration must load the replaced files")
	}
}

func TestSimpleRejectsTLSWithPlaintextEndpoints(t *testing.T) {
	tests := map[string][]string{
		"plaintext": {"http://127.0.0.1:1"},
		"mixed":     {"https://127.0.0.1:1", "http://127.0.0.1:2"},
	}
	for name, endpoints := range tests {
		t.Run(name, func(t *testing.T) {
			client := NewClientFromSeeds(endpoints)
			client.TLS = &tls.Config{MinVersion: tls.VersionTLS12}
			err := client.Init()
			if err == nil {
				_ = client.Close()
				t.Fatal("the TLS configuration must not be discarded for plaintext endpoints")
			}
			if !strings.Contains(err.Error(), "etcd TLS configuration") || !strings.Contains(err.Error(), "HTTPS") {
				t.Fatalf("expected a TLS configuration error before connecting, got: %v", err)
			}
			if client.client != nil {
				t.Fatal("invalid endpoints must be rejected before constructing the etcd client")
			}
		})
	}
}
