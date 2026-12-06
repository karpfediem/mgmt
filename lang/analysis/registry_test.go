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


package analysis_test

import (
	"context"
	"strings"
	"testing"

	"github.com/purpleidea/mgmt/lang/analysis"
)

func TestNativeRegistryBindingProvenance(t *testing.T) {
	const text = `import "fmt" as format
import "example" as native
import "example/nested" as nested
import "os"
import "https://project.test/fmt" as project
class wrapper {
	import "https://project.test/other" as format
	print format.printf("shadow") {}
}
include wrapper
include native.test1 as copied
include copied.native.test1
$printf = func() str { "lambda" }
print [format . printf("go"), project.printf("third-party"), $printf()] {}
print [native.nativeanswer(), native.test1(), $native.test1, nested.hello(), $os.family_redhat] {}
if true {
	func len($value str) str { $value }
	print len("local") {}
}
print len("builtin") {}
panic("message")
panic(false, "debug")
`
	const root, modules = "/snapshot", "/modules"
	const externalDir, otherDir = modules + "/project.test/fmt/", modules + "/project.test/other/"
	const external, other = externalDir + "main.mcl", otherDir + "main.mcl"
	const definition = "func printf($text str) str { $text }\n"
	compiler := analysis.NewWorkspaceSnapshotWithImports(root, map[string]string{
		entry:                         text,
		external:                      definition,
		other:                         definition,
		externalDir + "metadata.yaml": "main: main.mcl\n",
		otherDir + "metadata.yaml":    "main: main.mcl\n",
	}, nil, analysis.WorkspaceImports{WorkspaceRoots: []string{root}, ModulePath: modules})
	result, err := compiler.Bindings(context.Background(), entry)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		written, registry string
		declaration       string
		embedded          bool
	}{
		{`format . printf("go")`, "fmt.printf", "", false},
		{`format.printf("shadow")`, "", other, false},
		{`project.printf("third-party")`, "", external, false},
		{`$printf()`, "", entry, false},
		{`native.nativeanswer()`, "example.nativeanswer", "", true},
		{`native.test1()`, "example.test1", "", true},
		{`$native.test1,`, "example.test1", "", true},
		{`copied.native.test1`, "example.test1", "", true},
		{`nested.hello()`, "example/nested.hello", "", false},
		{`$os.family_redhat`, "os.family_redhat", "", false},
		{`len("local")`, "", entry, false},
		{`len("builtin")`, "len", "", false},
		{`panic("message")`, "panic", "", false},
		{`panic(false, "debug")`, "panic_debug", "", false},
	} {
		at := strings.Index(text, tc.written)
		ref, ok := result.Lookup(entry, at)
		if !ok || ref.Registry != tc.registry || ref.Embedded != tc.embedded || ref.Declaration.Path != tc.declaration {
			t.Errorf("binding of %q = %+v, %t; want native %q (embedded %t), declaration file %q",
				tc.written, ref, ok, tc.registry, tc.embedded, tc.declaration)
		}
	}

	for _, tc := range []struct{ written, module string }{
		{`import "fmt"`, "fmt"},
		{`import "example"`, "example"},
		{`import "example/nested"`, "example/nested"},
		{`import "https://project.test/fmt"`, ""},
		{`import "https://project.test/other"`, ""},
	} {
		at := strings.Index(text, tc.written)
		if got, ok := result.SystemImportAt(entry, at); got != tc.module || ok != (tc.module != "") {
			t.Errorf("system provenance of %q = %q, %t; want %q", tc.written, got, ok, tc.module)
		}
	}
}
