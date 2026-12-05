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

package cli

import (
	"context"
	"fmt"
	"io"
	"os"

	cliUtil "github.com/purpleidea/mgmt/cli/util"
	"github.com/purpleidea/mgmt/gapi"
	"github.com/purpleidea/mgmt/util"
)

// LSPArgs is the CLI parsing structure for the mcl language server and its
// one-shot editor commands.
type LSPArgs struct {
	Debug    bool             `arg:"--debug" help:"log stdio server events (also enabled by MGMT_LSP_DEBUG=true)"`
	Complete *lspCompleteArgs `arg:"subcommand:complete" help:"complete an unsaved document read from standard input"`
	Validate *lspValidateArgs `arg:"subcommand:validate" help:"report editor diagnostics for an mcl file"`
}

type lspWorkspaceArgs struct {
	RootPath    string         `arg:"--root-path" help:"workspace root path" placeholder:"PATH"`
	ModuleRoots lspModuleRoots `arg:"--module-root" help:"additional module root (repeatable)" placeholder:"PATH"`
}

type lspCompleteArgs struct {
	lspWorkspaceArgs
	URI       string `arg:"--uri,required" help:"document URI"`
	Line      int    `arg:"--line" help:"zero-based cursor line"`
	Character int    `arg:"--character" help:"zero-based UTF-16 cursor column"`
}

type lspValidateArgs struct {
	lspWorkspaceArgs
	Format string `arg:"--format" default:"text" help:"output format: text or json"`
	File   string `arg:"positional,required" help:"file to validate"`
}

// Each occurrence must take exactly one value. A go-arg slice tagged
// "separate" also accepts a missing value, so parse this as a scalar.
type lspModuleRoots []string

func (obj *lspModuleRoots) UnmarshalText(text []byte) error {
	*obj = append(*obj, string(text))
	return nil
}

type lspUsageError string

func (err lspUsageError) Error() string { return string(err) }

func (err lspUsageError) ExitCode() int { return 2 }

// Validation diagnostics are already written to stdout in the requested
// format. The exit status must not generate a second, generic error message.
var errLSPDiagnostics = &util.ExitCodeError{Code: 1}

// go-arg treats empty values after "=" as though the equals sign were absent.
// Keep explicitly empty options from accidentally consuming the next path.
func normalizeLSPArgs(args []string) []string {
	if len(args) < 3 || args[0] != "lsp" || (args[1] != "complete" && args[1] != "validate") {
		return args
	}
	var result []string
	for i, value := range args[2:] {
		if value == "--" {
			if result == nil {
				return args
			}
			return append(result, args[i+2:]...)
		}
		switch value {
		case "--root-path=", "--module-root=", "--format=", "--uri=", "--line=", "--character=":
			if result == nil {
				result = append(result, args[:i+2]...)
			}
			result = append(result, value[:len(value)-1], "")
		default:
			if result != nil {
				result = append(result, value)
			}
		}
	}
	if result == nil {
		return args
	}
	return result
}

// Run starts the language server or handles a one-shot editor command.
func (obj *LSPArgs) Run(ctx context.Context, data *cliUtil.Data) (bool, error) {
	// Use the registered lang frontend, as in fmt, to avoid a parser import cycle.
	fn, exists := gapi.RegisteredGAPIs["lang"]
	if !exists {
		return true, fmt.Errorf("the lang frontend is not available")
	}
	g := fn()
	if cmd := obj.Complete; cmd != nil {
		if cmd.URI == "" {
			return true, lspUsageError("--uri is required")
		}
		if cmd.Line < 0 || cmd.Character < 0 {
			return true, lspUsageError("--line and --character must be non-negative")
		}
		completer, ok := g.(interface {
			CompleteLSP(context.Context, string, string, []string, int, int, io.Reader, io.Writer) error
		})
		if !ok {
			return true, fmt.Errorf("the lang frontend does not provide LSP completion")
		}
		return true, completer.CompleteLSP(ctx, cmd.URI, cmd.RootPath, cmd.ModuleRoots, cmd.Line, cmd.Character, os.Stdin, os.Stdout)
	}
	if cmd := obj.Validate; cmd != nil {
		if cmd.File == "" {
			return true, lspUsageError("exactly one file path is required")
		}
		if cmd.Format != "text" && cmd.Format != "json" {
			return true, lspUsageError(fmt.Sprintf("unsupported format %q", cmd.Format))
		}
		validator, ok := g.(interface {
			ValidateLSP(context.Context, string, string, []string, bool, io.Writer) (bool, error)
		})
		if !ok {
			return true, fmt.Errorf("the lang frontend does not provide LSP validation")
		}
		hasDiagnostics, err := validator.ValidateLSP(ctx, cmd.File, cmd.RootPath, cmd.ModuleRoots, cmd.Format == "json", os.Stdout)
		if err == nil && hasDiagnostics {
			err = errLSPDiagnostics
		}
		return true, err
	}
	server, ok := g.(interface {
		ServeLSP(context.Context, string, io.Reader, io.Writer, func(string, ...interface{})) error
	})
	if !ok {
		return true, fmt.Errorf("the lang frontend does not provide a language server")
	}
	var logf func(string, ...interface{})
	if obj.Debug || data.Flags.Debug || os.Getenv("MGMT_LSP_DEBUG") == "true" {
		logf = data.Flags.Logf
	}
	return true, server.ServeLSP(ctx, data.Version, os.Stdin, os.Stdout, logf)
}
