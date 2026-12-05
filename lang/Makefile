# Mgmt
# Copyright (C) James Shubin and the project contributors
# Written by James Shubin <james@shubin.ca> and the project contributors
#
# This program is free software: you can redistribute it and/or modify
# it under the terms of the GNU General Public License as published by
# the Free Software Foundation, either version 3 of the License, or
# (at your option) any later version.
#
# This program is distributed in the hope that it will be useful,
# but WITHOUT ANY WARRANTY; without even the implied warranty of
# MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
# GNU General Public License for more details.
#
# You should have received a copy of the GNU General Public License
# along with this program.  If not, see <https://www.gnu.org/licenses/>.
#
# Additional permission under GNU GPL version 3 section 7
#
# If you modify this program, or any covered work, by linking or combining it
# with embedded mcl code and modules (and that the embedded mcl code and
# modules which link with this program, contain a copy of their source code in
# the authoritative form) containing parts covered by the terms of any other
# license, the licensors of this program grant you additional permission to
# convey the resulting work. Furthermore, the licensors of this program grant
# the original author, James Shubin, additional permission to update this
# additional permission if he deems it necessary to achieve the goals of this
# additional permission.

SHELL = bash
.PHONY: all build clean fuzz

all: build

build: parser/lexer.nn.go parser/y.go interpolate/parse.generated.go

clean:
	@rm -f parser/lexer.nn.go parser/y.go parser/y.output interpolate/parse.generated.go lsp/documentation_catalog.json || true

parser/lexer.nn.go: parser/lexer.nex parser/lexer-state-reuse.patch parser/lexer-token-stream.patch parser/lexer-completion.awk
	@echo "Generating: lexer..."
	# Stage the output so a failed generation cannot publish an unpatched lexer.
	set -e; \
	tmpdir=$$(mktemp -d "$@.XXXXXX"); \
	trap 'rm -rf "$$tmpdir"' EXIT; \
	out="$$tmpdir/$(@F)"; \
	nex -e -o "$$out" "$<"; \
	sed -i $$'/^import (/ {N;N;N;N;/^import (\\n\t"bufio"\\n\t"io"\\n\t"strings"\\n)/d;}' "$$out"; \
	gofmt -s -w "$$out"; \
	patch -f -F 0 "$$out" < parser/lexer-state-reuse.patch; \
	patch -f -F 0 "$$out" < parser/lexer-token-stream.patch; \
	awk -f parser/lexer-completion.awk "$<" >> "$$out"; \
	../misc/header.sh "$$out"; \
	mv "$$out" "$@"

parser/y.go: parser/parser.y parser/y-completion.patch
	@echo "Generating: parser..."
	set -e; \
	tmpdir=$$(mktemp -d "$@.XXXXXX"); \
	trap 'rm -rf "$$tmpdir"' EXIT; \
	mkdir "$$tmpdir/parser"; \
	ln -s "$$PWD/$<" "$$tmpdir/$<"; \
	(cd "$$tmpdir" && goyacc -v parser/y.output -o parser/y.go "$<"); \
	out="$$tmpdir/$@"; \
	gofmt -s -w "$$out"; \
	goimports -w "$$out"; \
	patch -f -F 0 "$$out" < parser/y-completion.patch; \
	../misc/header.sh "$$out"; \
	mv "$$tmpdir/parser/y.output" parser/y.output; \
	mv "$$out" "$@"

interpolate/parse.generated.go: interpolate/parse.rl
	@echo "Generating: interpolation..."
	ragel -Z -G2 -o $@ $<
	# remove the ragel header so our header test passes
	sed -i -e 1,2d $@
	gofmt -s -w $@

fuzz:
	@$(MAKE) --quiet -C fuzz
