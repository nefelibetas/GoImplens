package lsp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"
)

func TestServerInitializeAndCodeLens(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"), "module example.com/lspdemo\n\ngo 1.26\n")
	srcPath := filepath.Join(root, "demo.go")
	src := `package lspdemo

type Greeter interface {
	Greet() string
}

type Person struct{}

func (Person) Greet() string { return "hi" }
`
	writeFile(t, srcPath, src)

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
	readResponse := func(id int) map[string]any {
		t.Helper()
		for {
			m := readMsg()
			if fmt.Sprint(m["id"]) == fmt.Sprint(id) && m["method"] == nil {
				return m
			}
		}
	}
	request := func(id int, method string, params any) map[string]any {
		t.Helper()
		writeMsg(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		return readResponse(id)
	}

	fileURI := PathToURI(srcPath)
	initResp := request(1, "initialize", map[string]any{
		"capabilities": map[string]any{
			"workspace": map[string]any{
				"codeLens": map[string]any{"refreshSupport": true},
			},
		},
		"rootUri": fileURI,
	})
	if initResp["error"] != nil {
		t.Fatalf("initialize error: %v", initResp["error"])
	}

	// Notification (initialized) must not produce a response; follow with a
	// request and expect that request's response directly.
	writeMsg(map[string]any{"jsonrpc": "2.0", "method": "initialized", "params": map[string]any{}})
	writeMsg(map[string]any{
		"jsonrpc": "2.0",
		"method":  "textDocument/didOpen",
		"params": map[string]any{
			"textDocument": map[string]any{"uri": fileURI, "languageId": "go", "version": 1, "text": src},
		},
	})

	// First CodeLens request waits for the initial module load, so every
	// buffer (including background tabs) gets its lenses right away.
	lensResp := request(2, "textDocument/codeLens", map[string]any{
		"textDocument": map[string]any{"uri": fileURI},
	})
	result, ok := lensResp["result"].([]any)
	if !ok {
		t.Fatalf("unexpected codeLens result: %v", lensResp)
	}
	if len(result) != 2 {
		t.Fatalf("got %d lenses, want 2 (interface + method): %v", len(result), result)
	}

	titles := map[string]string{}
	for i, raw := range result {
		user := raw.(map[string]any)
		if _, ok := user["command"]; !ok {
			// Legacy/other clients may still resolve; Zed receives resolved lenses.
		}
		lens := raw.(map[string]any)
		var res map[string]any
		if _, hasCommand := lens["command"]; hasCommand {
			res = lens
		} else {
			resp := request(10+i, "codeLens/resolve", lens)
			res = resp["result"].(map[string]any)
		}
		cmd, ok := res["command"].(map[string]any)
		if !ok {
			t.Fatalf("lens %d has no command: %v", i, res)
		}
		title := cmd["title"].(string)
		rng := res["range"].(map[string]any)["start"].(map[string]any)
		line := rng["line"].(float64)
		titles[fmt.Sprintf("%v", line)] = title
		if i == 0 && title != "1 implementation: lspdemo.Person" {
			t.Fatalf("interface lens title = %q, want \"1 implementation: lspdemo.Person\"", title)
		}
		if i == 1 && (!strings.Contains(title, "implements") || !strings.Contains(title, "lspdemo.Greeter")) {
			t.Fatalf("method lens title = %q, want implements lspdemo.Greeter", title)
		}
		if cmd["command"] != "editor.action.showReferences" {
			t.Fatalf("unexpected command: %v", cmd["command"])
		}
	}
	for _, raw := range result {
		if _, ok := raw.(map[string]any)["command"]; !ok {
			t.Fatalf("textDocument/codeLens must return fully resolved lenses, got %v", raw)
		}
	}

	caps := initResp["result"].(map[string]any)["capabilities"].(map[string]any)
	cl := caps["codeLensProvider"].(map[string]any)
	if cl["resolveProvider"] != false {
		t.Fatalf("codeLensProvider.resolveProvider = %v, want false", cl["resolveProvider"])
	}

	// Simulate pressing Enter twice above the interface declaration. The
	// cached lens positions must shift instead of staying stale.
	edited := "\n\n" + src
	writeMsg(map[string]any{
		"jsonrpc": "2.0",
		"method":  "textDocument/didChange",
		"params": map[string]any{
			"textDocument":   map[string]any{"uri": fileURI, "version": 2},
			"contentChanges": []any{map[string]any{"text": edited}},
		},
	})
	shiftedResp := request(20, "textDocument/codeLens", map[string]any{
		"textDocument": map[string]any{"uri": fileURI},
	})
	shifted, ok := shiftedResp["result"].([]any)
	if !ok || len(shifted) != 2 {
		t.Fatalf("got %d lenses after edit, want 2: %v", len(shifted), shiftedResp)
	}
	for _, raw := range shifted {
		lens := raw.(map[string]any)
		line := lens["range"].(map[string]any)["start"].(map[string]any)["line"].(float64)
		if line < 2 {
			t.Fatalf("lens did not shift after inserting lines above: line %v", line)
		}
	}
}
