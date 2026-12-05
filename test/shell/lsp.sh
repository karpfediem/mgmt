#!/usr/bin/env -S bash -e

. "$(dirname "$0")/../util.sh"

export MGMT_PPROF_PATH=''

help=$("$timeout" 10s "$MGMT" --help </dev/null)
grep -Eq '^[[:space:]]+lsp[[:space:]]' <<< "$help" || fail_test 'lsp is missing from the command list'

help=$("$timeout" 10s "$MGMT" lsp --help </dev/null)
grep -Eq '^Usage: mgmt lsp([[:space:]]|$)' <<< "$help" || fail_test 'lsp --help did not print subcommand usage'

output=$("$mktemp")
trap 'rm -f -- "$output"' EXIT
"$timeout" 10s "$MGMT" lsp </dev/null > "$output"
[[ ! -s "$output" ]] || fail_test 'lsp wrote to stdout without a protocol request'
