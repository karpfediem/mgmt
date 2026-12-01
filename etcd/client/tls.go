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
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net/url"
	"os"

	"golang.org/x/crypto/ssh"
)

// NewTLSConfig loads the local etcd credentials and server trust bundle. Key
// and certificate must be supplied together; a CA bundle alone enables server
// TLS verification without a client certificate. An omitted CA uses system
// roots. With no files configured, nil preserves the existing client behavior.
//
// Configured endpoints must use HTTPS. ServerName is left unset so the etcd
// client's gRPC transport verifies the identity of each endpoint, including
// when its connection is carried over SSH. SSH credentials and host trust are
// separate.
//
// Files are read once. Replacing them takes effect when this configuration is
// reconstructed; there is no live credential or trust reload.
func NewTLSConfig(endpoints []string, keyFile, certFile, caFile string) (config *tls.Config, err error) {
	return NewTLSConfigForServer(endpoints, keyFile, certFile, caFile, "")
}

// NewTLSConfigForServer works like NewTLSConfig but verifies the supplied
// certificate name across all endpoints. This permits an SSH forwarding
// address to differ from the DNS name on the etcd server certificate.
// Supplying a name alone enables HTTPS verification using system trust.
func NewTLSConfigForServer(endpoints []string, keyFile, certFile, caFile, serverName string) (config *tls.Config, err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("etcd TLS configuration: %w", err)
		}
	}()
	if keyFile == "" && certFile == "" && caFile == "" && serverName == "" {
		return nil, nil
	}
	if (keyFile == "") != (certFile == "") {
		return nil, fmt.Errorf("--etcd-key and --etcd-cert must be supplied together")
	}
	if err := ValidateTLSEndpoints(endpoints); err != nil {
		return nil, err
	}

	config = &tls.Config{MinVersion: tls.VersionTLS12, ServerName: serverName}
	if caFile != "" {
		certs, err := loadCertificates(caFile)
		if err != nil {
			return nil, fmt.Errorf("could not load CA bundle: %w", err)
		}
		config.RootCAs = x509.NewCertPool()
		for _, cert := range certs {
			config.RootCAs.AddCert(cert)
		}
	}
	if keyFile == "" {
		return config, nil
	}
	key, err := loadPrivateKey(keyFile)
	if err != nil {
		return nil, fmt.Errorf("client private key: %w", err)
	}
	certs, err := loadCertificates(certFile)
	if err != nil {
		return nil, fmt.Errorf("client certificate: %w", err)
	}
	publicKey, ok := certs[0].PublicKey.(interface{ Equal(crypto.PublicKey) bool })
	if !ok || !publicKey.Equal(key.Public()) {
		return nil, fmt.Errorf("client certificate does not match --etcd-key")
	}
	cert := tls.Certificate{PrivateKey: key, Leaf: certs[0]}
	for _, c := range certs {
		cert.Certificate = append(cert.Certificate, c.Raw)
	}
	config.Certificates = []tls.Certificate{cert}
	return config, nil
}

// ValidateTLSEndpoints rejects endpoints for which etcd would ignore an
// explicit TLS configuration. Call this before constructing a client with TLS
// enabled, including when its tls.Config was provided directly instead of
// loaded here.
func ValidateTLSEndpoints(endpoints []string) error {
	if len(endpoints) == 0 {
		return fmt.Errorf("configured TLS requires at least one HTTPS etcd endpoint")
	}
	for _, endpoint := range endpoints {
		u, err := url.Parse(endpoint)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
			return fmt.Errorf("configured TLS requires HTTPS etcd endpoints without URL credentials")
		}
	}
	return nil
}

// loadPrivateKey accepts one unencrypted RSA, ECDSA, or Ed25519 key in PKCS#1,
// SEC1, PKCS#8, or OpenSSH PEM format. It never prompts for a passphrase.
func loadPrivateKey(path string) (crypto.Signer, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, rest, err := decodePEM(data)
	if err != nil || len(bytes.TrimSpace(rest)) != 0 {
		return nil, fmt.Errorf("expected exactly one PEM private key")
	}
	if block.Type == "ENCRYPTED PRIVATE KEY" || len(block.Headers) != 0 {
		return nil, fmt.Errorf("encrypted private keys are not supported")
	}
	switch block.Type {
	case "RSA PRIVATE KEY", "EC PRIVATE KEY", "PRIVATE KEY", "OPENSSH PRIVATE KEY":
	default:
		return nil, fmt.Errorf("unsupported private key format")
	}
	key, err := ssh.ParseRawPrivateKey(pem.EncodeToMemory(block))
	if err != nil {
		var encrypted *ssh.PassphraseMissingError
		if errors.As(err, &encrypted) {
			return nil, fmt.Errorf("encrypted private keys are not supported")
		}
		// Parser errors can include fields from the decoded private-key data.
		return nil, fmt.Errorf("malformed or unsupported private key")
	}
	// OpenSSH parsing returns a pointer for Ed25519, unlike PKCS#8 parsing.
	if k, ok := key.(*ed25519.PrivateKey); ok {
		key = *k
	}
	switch k := key.(type) {
	case *rsa.PrivateKey:
		return k, nil
	case *ecdsa.PrivateKey:
		return k, nil
	case ed25519.PrivateKey:
		if !bytes.Equal(k, ed25519.NewKeyFromSeed(k.Seed())) {
			return nil, fmt.Errorf("invalid Ed25519 private key: inconsistent public key")
		}
		return k, nil
	default:
		return nil, fmt.Errorf("unsupported private key type; use RSA, ECDSA, or Ed25519")
	}
}

// loadCertificates accepts a PEM certificate chain or trust bundle, rejecting
// malformed or unrelated contents instead of silently ignoring them.
func loadCertificates(path string) ([]*x509.Certificate, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var certs []*x509.Certificate
	for len(bytes.TrimSpace(data)) != 0 {
		block, rest, err := decodePEM(data)
		if err != nil || block.Type != "CERTIFICATE" || len(block.Headers) != 0 {
			return nil, fmt.Errorf("expected PEM certificates only")
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("malformed certificate: %w", err)
		}
		certs = append(certs, cert)
		data = rest
	}
	if len(certs) == 0 {
		return nil, fmt.Errorf("no certificates found")
	}
	return certs, nil
}

// decodePEM requires a block at the beginning of the input. pem.Decode alone
// skips leading garbage and malformed blocks, which can hide file mistakes.
func decodePEM(data []byte) (*pem.Block, []byte, error) {
	data = bytes.TrimSpace(data)
	block, rest := pem.Decode(data)
	if block == nil || !bytes.HasPrefix(data, []byte("-----BEGIN "+block.Type+"-----")) ||
		bytes.Count(data[:len(data)-len(rest)], []byte("-----BEGIN ")) != 1 {
		return nil, nil, fmt.Errorf("malformed PEM block")
	}
	return block, rest, nil
}
