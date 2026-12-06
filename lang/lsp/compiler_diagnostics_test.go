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
//
// SPDX-License-Identifier: GPL-3.0-or-later

package lsp

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestServeCompilerDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name     string
		text     string
		line     int
		severity int
		messages []string
	}{
		// The conflicting annotation is diagnosed when the typed binding is used.
		{"declaration type", "$number = 42\n$value str = $number\nprint \"result\" { msg => $value, }\n", 2, 1, []string{"type error", "str", "int"}},
		{"unused declaration type", "$number = 42\n$value str = $number\n", 1, 2, []string{"declared as str"}},
		{"undefined reference", "$value = $not_defined\n", 0, 1, []string{"$not_defined", "does not exist in this scope"}},
		{"include arity", "class component($first str, $second bool) {}\ninclude component(\"one\")\n", 1, 1, []string{"component", "expected 2 args but got 1"}},
		{"include type", "class component($enabled bool) {}\n\ninclude component(\"nope\")\n", 2, 1, []string{"type error", "bool", "str"}},
		{"typed call", "func enabled($flag bool) bool { $flag }\n\nif enabled(42) {\n  print \"enabled\" {}\n}\n", 2, 1, []string{"type error", "bool", "int"}},
		{"static division by zero", "$result = 42 / 0\nif $result == 2.0 {\n  print \"result\" {}\n}\n", 0, 2, []string{"divide by zero"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWorkspaceFixture(t)
			uri := workspaceTestURI(f.main)
			send, receive := compilerDiagnosticSession(t, f.root)
			send(t, openReferenceDocument(uri, 12, tc.text))
			d := expectDiagnosticSeverity(t, receive(t), uri, "12", tc.severity, tc.messages...)
			if d.Range.Start.Line != tc.line || d.Range == (sourceRange{}) {
				t.Fatalf("diagnostic did not point to source line %d: %+v", tc.line, d)
			}
		})
	}
}

func TestServeCompilerIncludeStructFields(t *testing.T) {
	const service = `class service_file($path, $st) {
  $exec = $st->exec
  $user = ($st)->user <|> "etcd"
  $compaction = $st->compaction <|> "periodic"
  $retention = $st->retention <|> "10h"
  $quota = $st->retention <|> "8589934592"
`
	const include = `include service_file("/etc/systemd/system/etcd.service", struct{
  exec => "mgmt etcd",
  user => "etcd",
})
`
	const extra = `  usre => "etcd",
`
	const insert = "  user => \"etcd\",\n"
	for _, tc := range []struct {
		name, text string
		severity   int
		message    string
		source     string
	}{
		{"present multiline fields and optional defaults", service + `  print $path { msg => $exec + $user + $compaction + $retention + $quota, }
}
` + include, 0, "", ""},
		{"optional typo", service + "}\n" + strings.Replace(include, insert, extra, 1),
			2, "supplies 1 unused struct field for `$st`: usre", strings.TrimSpace(extra)},
		{"sorted extra fields", service + "}\n" + strings.Replace(include, insert, insert+"  zone => \"utc\",\n"+extra, 1),
			2, "supplies 2 unused struct fields for `$st`: usre, zone", "struct{"},
		{"required without default", service + "}\n" + strings.Replace(include, "  exec => \"mgmt etcd\",\n", "", 1),
			2, "is missing 1 inferred struct field for `$st`: exec", "struct{"},
		{"same field also read directly", service + "  $direct = $st->user\n}\n" + strings.Replace(include, insert, "", 1),
			2, "is missing 1 inferred struct field for `$st`: user", "struct{"},
		{"parenthesized lookup with runtime except", service + `  $wrapped = (($st)->timezone) <|> "local"
}
` + include, 2, "is missing 1 inferred struct field for `$st`: timezone", "struct{"},
		{"demanded lookup inside runtime except", service + `  $wrapped = (($st)->timezone) <|> "local"
  print $path { msg => $wrapped, }
}
` + include, 1, "field timezone was not found in struct", ""},
		{"passed through to another class", `class downstream($config) {
  $spelling = $config->usre
}
` + service + "  include downstream($st)\n}\n" + strings.Replace(include, insert, extra, 1), 0, "", ""},
		{"passed through an alias", service + "  $alias = $st\n  $spelling = $alias->usre\n}\n" +
			strings.Replace(include, insert, extra, 1), 0, "", ""},
		{"nested class capture", service + "  class downstream() {\n    $spelling = $st->usre\n  }\n}\n" +
			strings.Replace(include, insert, extra, 1), 0, "", ""},
		{"nonliteral argument", service + "}\n" +
			"$config = struct{exec => \"mgmt etcd\", usre => \"etcd\"}\n" +
			"include service_file(\"/etc/systemd/system/etcd.service\", $config)\n", 0, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWorkspaceFixture(t)
			uri := workspaceTestURI(f.main)
			send, receive := compilerDiagnosticSession(t, f.root)
			send(t, openReferenceDocument(uri, 1, tc.text))
			reply := receive(t)
			if tc.severity == 0 {
				expectCompilerDiagnosticsClear(t, reply, uri, "1")
				return
			}
			d := expectDiagnosticSeverity(t, reply, uri, "1", tc.severity, tc.message)
			if tc.source != "" {
				lines := strings.Split(tc.text, "\n")
				wantLine := 0
				for !strings.Contains(lines[wantLine], tc.source) {
					wantLine++
				}
				if d.Range.Start.Line != wantLine {
					t.Fatalf("diagnostic should start on the line with %q, got %+v", tc.source, d)
				}
				compilerDiagnosticRelatedLocation(t, d)
			}
		})
	}
}

func TestServeCompilerDiagnosticsRejectsIllegalModuleStatement(t *testing.T) {
	f := newWorkspaceFixture(t)
	// A resource is legal MCL at the program entry, but not at module scope.
	writeWorkspaceSource(t, f.dep, "$other = 1\nprint \"not exported\" {}\n")
	uri := workspaceTestURI(f.main)
	send, receive := compilerDiagnosticSession(t, f.root)
	send(t, openReferenceDocument(uri, 1, "# caller\nimport \"sub/dep.mcl\" as dep\n$value = $dep.other\n"))
	d := expectCompilerDiagnostic(t, receive(t), uri, "1", "module contains unused statements", "res(print)")
	if d.Range.Start.Line != 1 || d.Range.End.Line != 1 {
		t.Fatalf("expected the importer diagnostic at the import: %+v", d)
	}
	related := compilerDiagnosticRelatedLocation(t, d)
	if related.URI != workspaceTestURI(f.dep) || related.Range.Start.Line != 1 {
		t.Fatalf("expected related location at the illegal statement: %+v", related)
	}
}

func TestServeCompilerDiagnosticsTracksDependencyOverlays(t *testing.T) {
	f := newWorkspaceFixture(t)
	uri, depURI := workspaceTestURI(f.main), workspaceTestURI(f.dep)
	const main = "# importer\nimport \"sub/dep.mcl\" as dep\n$value = $dep.other\n"
	const broken = "$other = \"é😀\" @\n"
	const repaired = "$other = \"é😀\"\n"
	// '@' is at rune column 14, byte column 18, and UTF-16 column 15.
	want := sourceRange{Start: position{0, 15}, End: position{0, 16}}
	writeWorkspaceSource(t, f.dep, broken)
	send, receive := compilerDiagnosticSession(t, f.root)

	checkImporter := func(reply testReply) {
		t.Helper()
		d := expectCompilerDiagnostic(t, reply, uri, "7", "unrecognized")
		if d.Range.Start.Line != 1 || d.Range.End.Line != 1 {
			t.Fatalf("expected diagnostic on the import, got %+v", d.Range)
		}
		if related := compilerDiagnosticRelatedLocation(t, d); related.URI != depURI || related.Range != want {
			t.Fatalf("expected UTF-16-related location at %s %+v, got %+v", depURI, want, related)
		}
	}
	checkDependency := func(version string) {
		t.Helper()
		d := expectCompilerDiagnostic(t, receive(t), depURI, version, "unrecognized")
		if d.Range != want {
			t.Fatalf("expected dependency diagnostic at %+v, got %+v", want, d.Range)
		}
	}

	send(t, openReferenceDocument(uri, 7, main))
	checkImporter(receive(t)) // A closed file's failure is anchored in the importer.
	send(t, openReferenceDocument(depURI, 1, broken))
	checkDependency("1")

	send(t, changeReferenceDocument(depURI, 2, repaired))
	expectCompilerDiagnosticsClear(t, receive(t), depURI, "2")
	expectCompilerDiagnosticsClear(t, receive(t), uri, "7") // The saved dependency is still broken.

	send(t, changeReferenceDocument(depURI, 3, broken))
	checkDependency("3")
	checkImporter(receive(t))

	writeWorkspaceSource(t, f.dep, repaired)
	send(t, fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didClose","params":{"textDocument":{"uri":%q}}}`, depURI))
	expectCompilerDiagnosticsClear(t, receive(t), depURI, "")
	expectCompilerDiagnosticsClear(t, receive(t), uri, "7") // Closing discards the broken overlay.
}

func TestServeCompilerDiagnosticsDoesNotExecuteProgram(t *testing.T) {
	f := newWorkspaceFixture(t)
	uri := workspaceTestURI(f.main)
	target := filepath.Join(f.root, "must-not-be-created")
	text := fmt.Sprintf(`func identity($input str) str { $input }
class component($value str) {
  file %q {
    state => "exists",
    content => $value,
  }
}
include component(identity("payload"))
panic("editor analysis must not execute this statement")
`, target)
	send, receive := compilerDiagnosticSession(t, f.root)
	send(t, openReferenceDocument(uri, 1, text))
	expectCompilerDiagnosticsClear(t, receive(t), uri, "1")
	if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("editor analysis must not apply resources; stat %s: %v", target, err)
	}
}

func compilerDiagnosticSession(t *testing.T, root string) (func(*testing.T, string), func(*testing.T) testReply) {
	t.Helper()
	send, receive := serveWorkspaceTrace(t)
	send(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":"init","method":"initialize","params":{"rootUri":%q,"capabilities":{"textDocument":{"publishDiagnostics":{"relatedInformation":true}}}}}`, workspaceTestURI(root)))
	if reply := receive(t); string(reply.ID) != `"init"` || reply.Error != nil || len(reply.Result) == 0 {
		t.Fatalf("initialize: %+v", reply)
	}
	send(t, workspaceInitialized)
	return send, receive
}

func expectCompilerDiagnostic(t *testing.T, reply testReply, uri, version string, messages ...string) diagnostic {
	t.Helper()
	return expectDiagnosticSeverity(t, reply, uri, version, 1, messages...)
}

func expectDiagnosticSeverity(t *testing.T, reply testReply, uri, version string, severity int, messages ...string) diagnostic {
	t.Helper()
	diagnostics := checkDiagnostics(t, reply, uri, version)
	if len(diagnostics) != 1 || diagnostics[0].Source != "mgmt" || diagnostics[0].Severity != severity {
		t.Fatalf("expected one mgmt diagnostic of severity %d, got %+v", severity, diagnostics)
	}
	for _, message := range messages {
		if !strings.Contains(diagnostics[0].Message, message) {
			t.Fatalf("expected %q in diagnostic, got %+v", message, diagnostics[0])
		}
	}
	return diagnostics[0]
}

func expectCompilerDiagnosticsClear(t *testing.T, reply testReply, uri, version string) {
	t.Helper()
	if diagnostics := checkDiagnostics(t, reply, uri, version); len(diagnostics) != 0 {
		t.Fatalf("expected cleared diagnostics, got %+v", diagnostics)
	}
}

func compilerDiagnosticRelatedLocation(t *testing.T, d diagnostic) location {
	t.Helper()
	if len(d.RelatedInformation) != 1 {
		t.Fatalf("expected one related location: %+v", d)
	}
	return d.RelatedInformation[0].Location
}
