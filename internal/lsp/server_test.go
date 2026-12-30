package lsp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestServerInitializeAndCodeLens(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"), "module example.com/lspdemo\n\ngo 1.26\n")
	srcPath := filepath.Join(root, "demo.go")
	writeFile(t, srcPath, `package lspdemo

type Greeter interface {
	Greet() string
}

type Person struct{}

func (Person) Greet() string { return "hi" }
`)

	srv := NewServer()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	go srv.Handle(bufio.NewReader(inR), outW)

	reader := bufio.NewReader(outR)
	writeMsg := func(v any) {
		t.Helper()
		if err := Respond(inW, v); err != nil {
			t.Fatal(err)
		}
	}
	readMsg := func() map[string]any {
		t.Helper()
		body, err := Parse(reader)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(body, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}

	fileURI := PathToURI(srcPath)
	writeMsg(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params": map[string]any{
			"capabilities": map[string]any{
				"workspace": map[string]any{
					"codeLens": map[string]any{"refreshSupport": true},
				},
			},
			"rootUri": fileURI,
		},
	})
	initResp := readMsg()
	if initResp["error"] != nil {
		t.Fatalf("initialize error: %v", initResp["error"])
	}

	// Notification (initialized) must not produce a response; follow with a
	// request and expect that request's response directly.
	writeMsg(map[string]any{"jsonrpc": "2.0", "method": "initialized", "params": map[string]any{}})
	writeMsg(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "textDocument/codeLens",
		"params": map[string]any{
			"textDocument": map[string]any{"uri": fileURI},
		},
	})
	lensResp := readMsg()
	if fmt.Sprint(lensResp["id"]) != "2" {
		t.Fatalf("expected response for request 2, got %v", lensResp)
	}
	result, ok := lensResp["result"].([]any)
	if !ok {
		t.Fatalf("unexpected codeLens result: %v", lensResp)
	}
	if len(result) != 2 {
		t.Fatalf("got %d lenses, want 2 (interface + method): %v", len(result), result)
	}

	for i, raw := range result {
		lens := raw.(map[string]any)
		lens["jsonrpc"] = "2.0"
		writeMsg(map[string]any{
			"jsonrpc": "2.0",
			"id":      10 + i,
			"method":  "codeLens/resolve",
			"params":  lens,
		})
		resp := readMsg()
		res := resp["result"].(map[string]any)
		cmd, ok := res["command"].(map[string]any)
		if !ok {
			t.Fatalf("resolved lens %d has no command: %v", i, res)
		}
		title := cmd["title"].(string)
		if i == 0 && title != "1 implementation: lspdemo.Person" {
			t.Fatalf("interface lens title = %q, want \"1 implementation: lspdemo.Person\"", title)
		}
		if i == 1 && !strings.Contains(title, "implements") || (i == 1 && !strings.Contains(title, "lspdemo.Greeter")) {
			t.Fatalf("method lens title = %q, want implements lspdemo.Greeter", title)
		}
		if cmd["command"] != "editor.action.showReferences" {
			t.Fatalf("unexpected command: %v", cmd["command"])
		}
	}

	inW.Close()
	_ = os.RemoveAll(root)
}
