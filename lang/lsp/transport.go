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

package lsp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
)

const (
	maxHeaderBytes = 8 << 10
	maxBodyBytes   = 8 << 20
)

// readFrame reads one LSP message, distinguishing EOF between messages from
// truncation inside a frame. A framing error is fatal: the next header might
// otherwise be mistaken for part of the current frame (or vice versa).
func readFrame(in *bufio.Reader) ([]byte, error) {
	size, length := 0, -1
	for {
		line, err := in.ReadSlice('\n')
		switch {
		case errors.Is(err, bufio.ErrBufferFull) || size+len(line) > maxHeaderBytes:
			return nil, errors.New("LSP header too large")
		case errors.Is(err, io.EOF):
			if size == 0 && len(line) == 0 {
				return nil, io.EOF
			}
			return nil, fmt.Errorf("reading LSP header: %w", io.ErrUnexpectedEOF)
		case err != nil:
			return nil, fmt.Errorf("reading LSP header: %w", err)
		}
		size += len(line)
		if !bytes.HasSuffix(line, []byte("\r\n")) {
			return nil, errors.New("LSP header line must end in CRLF")
		}
		line = line[:len(line)-2]
		if len(line) == 0 {
			break
		}
		key, value, ok := bytes.Cut(line, []byte(":"))
		if !ok || len(key) == 0 {
			return nil, errors.New("invalid LSP header field")
		}
		if !bytes.EqualFold(key, []byte("Content-Length")) {
			continue
		}
		if length >= 0 {
			return nil, errors.New("duplicate LSP Content-Length")
		}
		n, err := strconv.ParseUint(string(bytes.Trim(value, " \t")), 10, 64)
		if err != nil {
			return nil, errors.New("invalid LSP Content-Length")
		}
		if n > maxBodyBytes {
			return nil, errors.New("LSP body too large")
		}
		length = int(n)
	}
	if length < 0 {
		return nil, errors.New("missing LSP Content-Length")
	}
	body := make([]byte, length)
	if _, err := io.ReadFull(in, body); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return nil, fmt.Errorf("reading LSP body: %w", err)
	}
	return body, nil
}

func writeFrame(out io.Writer, message any) error {
	body, err := json.Marshal(message)
	if err != nil {
		return err
	}
	header := strconv.AppendInt([]byte("Content-Length: "), int64(len(body)), 10)
	header = append(header, '\r', '\n', '\r', '\n')
	for _, part := range [][]byte{header, body} {
		n, err := out.Write(part)
		if err != nil {
			return fmt.Errorf("writing LSP frame: %w", err)
		}
		if n != len(part) {
			return fmt.Errorf("writing LSP frame: %w", io.ErrShortWrite)
		}
	}
	return nil
}
