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

// The catalog is extracted from the native compiler sources at generation time.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
)

func main() {
	output := flag.String("output", "documentation_catalog.json", "output file")
	flag.Parse()
	if err := generate(*output); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func generate(output string) error {
	root, err := filepath.Abs("../..") // run from lang/lsp
	if err != nil {
		return err
	}
	catalog, err := Build(root)
	if err != nil {
		return err
	}
	hashes := make(map[string]string)
	add := func(name string) error {
		if filepath.Ext(name) != ".go" || hashes[name] != "" {
			return nil
		}
		data, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			return err
		}
		digest := sha256.Sum256(data)
		hashes[name] = hex.EncodeToString(digest[:])
		return nil
	}
	for _, module := range catalog.Modules {
		for _, symbol := range module.Symbols {
			if err := add(symbol.SourceFile); err != nil {
				return err
			}
		}
	}
	for _, symbol := range catalog.TopLevelSymbols {
		if err := add(symbol.SourceFile); err != nil {
			return err
		}
	}
	for _, resource := range catalog.Resources {
		if err := add(resource.SourceFile); err != nil {
			return err
		}
		for _, field := range resource.Fields {
			if err := add(field.SourceFile); err != nil {
				return err
			}
		}
	}
	for _, field := range catalog.MetaFields {
		if err := add(field.SourceFile); err != nil {
			return err
		}
	}
	data, err := json.Marshal(struct {
		*Catalog
		Hashes map[string]string
	}{catalog, hashes})
	if err != nil {
		return err
	}
	return os.WriteFile(output, append(data, '\n'), 0644)
}
