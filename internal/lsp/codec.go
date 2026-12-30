package lsp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// Parse reads one JSON-RPC message following the LSP base protocol.
func Parse(r *bufio.Reader) ([]byte, error) {
	var contentLength int
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		if !strings.HasSuffix(line, "\r\n") {
			return nil, fmt.Errorf(`line ending must be \r\n`)
		}
		line = strings.TrimSuffix(line, "\r\n")
		if line == "" {
			break
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(key), "Content-Length") {
			contentLength, err = strconv.Atoi(strings.TrimSpace(value))
			if err != nil {
				return nil, fmt.Errorf("invalid Content-Length value: %w", err)
			}
		}
	}

	if contentLength <= 0 {
		return nil, fmt.Errorf("no Content-Length header found")
	}

	buf := make([]byte, contentLength)
	_, err := io.ReadFull(r, buf)
	return buf, err
}

// Respond writes one JSON-RPC message following the LSP base protocol.
// Callers must serialize writes to w.
func Respond(w io.Writer, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "Content-Length: %d\r\n\r\n", len(data)); err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}
